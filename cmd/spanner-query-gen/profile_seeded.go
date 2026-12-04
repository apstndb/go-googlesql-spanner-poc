package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanemuboost"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/api/iterator"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// profileSeedFixture is the --fixture input: the schema and the committed rows
// every seeded capture starts from.
type profileSeedFixture struct {
	Version string   `json:"version"`
	DDL     []string `json:"ddl"`
	// Seed statements run in one read-write transaction after the DDL.
	Seed []string `json:"seed"`
	// SeedCheck is an optional read-only query run before and after the
	// workload; its rows must not change.
	SeedCheck *profileSeedCheck `json:"seed_check,omitempty"`
}

type profileSeedCheck struct {
	SQL string `json:"sql"`
	// ExpectedRows, when present, is the row multiset the check must return
	// before the workload, each row a JSON array in the Spanner REST value
	// encoding (for example INT64 as a string).
	ExpectedRows *[]json.RawMessage `json:"expected_rows,omitempty"`
}

// profileFixtureReceipt records the fixture a seeded report ran against.
type profileFixtureReceipt struct {
	SHA256         string                   `json:"sha256"`
	DDLStatements  int                      `json:"ddl_statements"`
	SeedStatements int                      `json:"seed_statements"`
	SeedCheck      *profileSeedCheckReceipt `json:"seed_check"`
}

type profileSeedCheckReceipt struct {
	SQLSHA256 string `json:"sql_sha256"`
	Rows      int    `json:"rows"`
	// RowsSHA256 digests the sorted row multiset in its protobuf encoding.
	RowsSHA256 string `json:"rows_sha256"`
	// ExpectedRowsMatched is set when the fixture supplied expected_rows.
	ExpectedRowsMatched *bool `json:"expected_rows_matched,omitempty"`
	// UnchangedAfterWorkload is true in every report: a changed seed fails
	// the command.
	UnchangedAfterWorkload bool `json:"unchanged_after_workload"`
}

type preparedProfileFixture struct {
	profileSeedFixture
	digest   string
	expected []string
}

func readProfileFixture(path string) (preparedProfileFixture, error) {
	var out preparedProfileFixture
	data, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	fields, err := profileObjectFields(data)
	if err != nil {
		return out, fmt.Errorf("invalid PROFILE fixture: %w", err)
	}
	if raw, ok := fields["seed_check"]; ok && string(raw) != "null" {
		if _, err := profileObjectFields(raw); err != nil {
			return out, fmt.Errorf("invalid PROFILE fixture seed_check: %w", err)
		}
	}
	if err := decodeProfilePairManifest(data, &out.profileSeedFixture); err != nil {
		return out, fmt.Errorf("invalid PROFILE fixture: %w", err)
	}
	if out.Version != "v1alpha1" || len(out.DDL) == 0 {
		return out, errors.New("PROFILE fixture requires version v1alpha1 and at least one ddl statement")
	}
	if _, ok := fields["seed"]; !ok || out.Seed == nil {
		return out, errors.New("PROFILE fixture requires an explicit seed list (it may be empty)")
	}
	for i, ddl := range out.DDL {
		if _, err := memefish.ParseDDL("", ddl); err != nil {
			return out, fmt.Errorf("PROFILE fixture ddl %d: %w", i+1, err)
		}
	}
	for i, dml := range out.Seed {
		if _, err := memefish.ParseDML("", dml); err != nil {
			return out, fmt.Errorf("PROFILE fixture seed %d: %w", i+1, err)
		}
		if err := checkProfileSQLBindings(dml, nil); err != nil {
			return out, fmt.Errorf("PROFILE fixture seed %d: %w", i+1, err)
		}
	}
	if check := out.SeedCheck; check != nil {
		stmt, err := memefish.ParseStatement("", check.SQL)
		if err != nil {
			return out, fmt.Errorf("PROFILE fixture seed_check: %w", err)
		}
		if _, ok := stmt.(*ast.QueryStatement); !ok {
			return out, errors.New("PROFILE fixture seed_check must be a query")
		}
		if err := checkProfileSQLBindings(check.SQL, nil); err != nil {
			return out, fmt.Errorf("PROFILE fixture seed_check: %w", err)
		}
		if check.ExpectedRows != nil {
			rows := make([]*structpb.ListValue, 0, len(*check.ExpectedRows))
			for i, raw := range *check.ExpectedRows {
				row := new(structpb.ListValue)
				if err := protojson.Unmarshal(raw, row); err != nil {
					return out, fmt.Errorf("PROFILE fixture seed_check expected row %d must be a JSON array: %w", i+1, err)
				}
				rows = append(rows, row)
			}
			if out.expected, err = profileRowKeys(rows); err != nil {
				return out, err
			}
			slices.Sort(out.expected)
		}
	}
	out.digest = planReportDigest(string(data))
	return out, nil
}

// profileSeededDeps lets tests replace the runtime and the fixture database.
type profileSeededDeps struct {
	Runtime planReportRuntimeDeps
	Open    func(context.Context, spanemuboost.RuntimeHandle, preparedProfileFixture) (*spanemuboost.Clients, error)
}

func defaultProfileSeededDeps() profileSeededDeps {
	deps := profileSeededDeps{Runtime: defaultPlanReportRuntimeDeps(), Open: openProfileFixtureClients}
	// Seeded captures always cold-start the pinned image, even when an
	// attached endpoint is configured.
	deps.Runtime.InspectOmniEndpoint = nil
	deps.Runtime.NewAttachedRuntime = nil
	return deps
}

// openProfileFixtureClients creates a random database with the fixture DDL
// and seed. spanemuboost applies the seed in one transaction and drops the
// database it created when that fails; ForceSchemaTeardown drops it on Close.
func openProfileFixtureClients(ctx context.Context, runtime spanemuboost.RuntimeHandle, fixture preparedProfileFixture) (*spanemuboost.Clients, error) {
	return spanemuboost.OpenClients(ctx, runtime,
		spanemuboost.EnableDatabaseAutoConfigOnly(),
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.WithSetupDDLs(fixture.DDL),
		spanemuboost.WithSetupRawDMLs(fixture.Seed),
		spanemuboost.ForceSchemaTeardown(),
	)
}

// captureSeededProfiles runs a workload against a fixture database on an
// owned Omni runtime. It returns a report only when every capture, the seed
// check and every cleanup succeeded.
func captureSeededProfiles(ctx context.Context, fixturePath, workloadPath string, schedule *profileSchedule, deps profileSeededDeps) (report profileBatchComparison, err error) {
	// The Spanner client libraries redirect to this host when it is set,
	// which could send the captures somewhere other than the owned runtime.
	if host := os.Getenv("SPANNER_EMULATOR_HOST"); host != "" {
		return report, fmt.Errorf("--fixture cold-starts its own Omni runtime; unset SPANNER_EMULATOR_HOST (%q)", host)
	}
	fixture, err := readProfileFixture(fixturePath)
	if err != nil {
		return report, err
	}
	data, err := os.ReadFile(workloadPath)
	if err != nil {
		return report, err
	}
	pairs, err := readProfileWorkload(data, true)
	if err != nil {
		return report, err
	}
	selected, err := selectPlanReportRuntime(planReportOptions{Backend: "omni"}, "", deps.Runtime)
	if err != nil {
		return report, err
	}
	defer func() {
		if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Omni runtime: %w", closeErr))
		}
		if err != nil {
			report = profileBatchComparison{}
		}
	}()
	clients, err := deps.Open(ctx, selected.Runtime, fixture)
	if err != nil {
		return report, fmt.Errorf("create fixture database: %w", err)
	}
	defer func() {
		if closeErr := clients.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("drop fixture database: %w", closeErr))
		}
	}()
	api, err := spannerapi.NewClient(ctx, clients.ClientOptions()...)
	if err != nil {
		return report, err
	}
	defer func() {
		if closeErr := api.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close PROFILE RPC client: %w", closeErr))
		}
	}()
	// Omni accepts only multiplexed sessions.
	session, err := api.CreateSession(ctx, &spannerpb.CreateSessionRequest{Database: clients.DatabasePath(), Session: &spannerpb.Session{Multiplexed: true}})
	if err != nil {
		return report, fmt.Errorf("create session: %w", err)
	}
	before, err := runProfileSeedCheck(ctx, clients.Client, fixture)
	if err != nil {
		return report, fmt.Errorf("seed check before the workload: %w", err)
	}
	report, err = executeProfileWorkload(ctx, clients.Client, &profileWriter{api: api, session: session.GetName()}, pairs, schedule, fixture.digest)
	// The seed is verified after a failed workload too.
	// It runs on a fresh bounded context: the run context may be cancelled,
	// and a failed rollback may leave locks that would block it. Cleanup
	// below proceeds whatever it returns.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileRollbackTimeout)
	after, checkErr := runProfileSeedCheck(checkCtx, clients.Client, fixture)
	cancel()
	switch {
	case checkErr != nil:
		err = errors.Join(err, fmt.Errorf("seed check after the workload: %w", checkErr))
	case before != nil && (after.Rows != before.Rows || after.RowsSHA256 != before.RowsSHA256):
		err = errors.Join(err, fmt.Errorf("seed check rows changed during the workload (%d rows, now %d)", before.Rows, after.Rows))
	}
	if err != nil {
		return report, err
	}
	if before != nil {
		before.UnchangedAfterWorkload = true
	}
	identity := selected.Identity
	report.Runtime = &identity
	report.Fixture = &profileFixtureReceipt{
		SHA256: fixture.digest, DDLStatements: len(fixture.DDL), SeedStatements: len(fixture.Seed), SeedCheck: before,
	}
	return report, nil
}

// runProfileSeedCheck returns nil without a seed_check.
func runProfileSeedCheck(ctx context.Context, client *spanner.Client, fixture preparedProfileFixture) (*profileSeedCheckReceipt, error) {
	if fixture.SeedCheck == nil {
		return nil, nil
	}
	iter := client.Single().Query(ctx, spanner.Statement{SQL: fixture.SeedCheck.SQL})
	defer iter.Stop()
	var rows []*structpb.ListValue
	for {
		row, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		values := make([]*structpb.Value, row.Size())
		for i := range values {
			values[i] = row.ColumnValue(i)
		}
		rows = append(rows, &structpb.ListValue{Values: values})
	}
	keys, err := profileRowKeys(rows)
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, key := range keys {
		_ = binary.Write(h, binary.BigEndian, uint64(len(key))) // hash.Hash writes never fail
		h.Write([]byte(key))
	}
	receipt := &profileSeedCheckReceipt{SQLSHA256: planReportDigest(fixture.SeedCheck.SQL), Rows: len(keys), RowsSHA256: hex.EncodeToString(h.Sum(nil))}
	if fixture.SeedCheck.ExpectedRows != nil {
		matched := slices.Equal(keys, fixture.expected)
		if !matched {
			return nil, fmt.Errorf("seed_check returned %d rows that differ from expected_rows (%d rows)", len(keys), len(fixture.expected))
		}
		receipt.ExpectedRowsMatched = &matched
	}
	return receipt, nil
}

// profileWriteAPI is the subset of the Spanner apiv1 client used for DML
// PROFILE captures.
type profileWriteAPI interface {
	BeginTransaction(context.Context, *spannerpb.BeginTransactionRequest, ...gax.CallOption) (*spannerpb.Transaction, error)
	ExecuteSql(context.Context, *spannerpb.ExecuteSqlRequest, ...gax.CallOption) (*spannerpb.ResultSet, error)
	Rollback(context.Context, *spannerpb.RollbackRequest, ...gax.CallOption) error
}

type profileWriter struct {
	api     profileWriteAPI
	session string
}

// profileRollbackTimeout bounds a rollback and the after-workload seed
// check, which run on fresh contexts so that they also run after the
// capture context is cancelled.
const profileRollbackTimeout = 30 * time.Second

// capture runs one DML side in its own read-write transaction and rolls it
// back, so every side starts from the committed seed. The unary ExecuteSql
// call returns the whole result in one response, so a returning DML whose
// rows exceed the runtime's response size limit fails with that error.
func (w *profileWriter) capture(ctx context.Context, pair preparedProfilePair, sql, execution, fixtureDigest string) (_ *loadedProfile, err error) {
	tx, err := w.api.BeginTransaction(ctx, &spannerpb.BeginTransactionRequest{Session: w.session, Options: &spannerpb.TransactionOptions{
		Mode: &spannerpb.TransactionOptions_ReadWrite_{ReadWrite: &spannerpb.TransactionOptions_ReadWrite{}}}})
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileRollbackTimeout)
		defer cancel()
		if rollbackErr := w.api.Rollback(rollbackCtx, &spannerpb.RollbackRequest{Session: w.session, TransactionId: tx.GetId()}); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback: %w", rollbackErr))
		}
	}()
	executed := sql
	if execution != "" {
		executed = execution
	}
	req := &spannerpb.ExecuteSqlRequest{
		Session: w.session, Sql: executed, QueryMode: spannerpb.ExecuteSqlRequest_PROFILE, Seqno: 1,
		Transaction: &spannerpb.TransactionSelector{Selector: &spannerpb.TransactionSelector_Id{Id: tx.GetId()}},
		Params:      &structpb.Struct{Fields: pair.values},
		ParamTypes:  pair.types,
	}
	result, err := w.api.ExecuteSql(ctx, req)
	if err != nil {
		return nil, err
	}
	return validateProfile(&loadedProfile{
		capture: profileCapture{
			Version: "v1alpha1", CaseID: pair.CaseID, SQL: sql, ExecutionSQL: execution, Mode: "PROFILE",
			Complete: true, FixtureSHA256: fixtureDigest, Bindings: pair.Bindings,
		},
		result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: result.GetMetadata().GetRowType()},
			Rows:     result.GetRows(),
			Stats:    result.GetStats(),
		},
	})
}

func profileFixtureFlagError(fixture, database, capture string) error {
	switch {
	case fixture != "" && capture == "":
		return errors.New("--fixture requires --capture")
	case fixture != "" && strings.TrimSpace(database) != "":
		return errors.New("--fixture and --database are mutually exclusive")
	}
	return nil
}
