package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
	"github.com/cloudspannerecosystem/memefish"
	"google.golang.org/api/iterator"
)

// profileSchemaPairMode labels reports from --baseline-ddl/--candidate-ddl.
const profileSchemaPairMode = "schema_pair"

// profileSchemaReceipt identifies one side's schema in a schema-pair report.
type profileSchemaReceipt struct {
	DDLSHA256     string `json:"ddl_sha256"`
	DDLStatements int    `json:"ddl_statements"`
	// FixtureSHA256 identifies this side's effective fixture, the shared seed
	// fixture combined with this DDL; it is the fixture_sha256 recorded on this
	// side's captures, so comparisons report fixture_comparison "different".
	FixtureSHA256 string `json:"fixture_sha256"`
}

type profileSchemaPairReceipt struct {
	Baseline  profileSchemaReceipt `json:"baseline"`
	Candidate profileSchemaReceipt `json:"candidate"`
}

// profileCommitStats reports one committed execution of a DML case per
// schema, each in a freshly seeded database. MutationCount is the
// transaction's CommitStats.mutation_count: base-table and secondary-index
// mutation units together, not time or bytes. It is null when the commit
// returned no CommitStats, and then the difference is null too.
type profileCommitStats struct {
	ExecutedSQLSHA256      string             `json:"executed_sql_sha256"`
	AffectedRows           int64              `json:"affected_rows"`
	Baseline               profileCommitProbe `json:"baseline"`
	Candidate              profileCommitProbe `json:"candidate"`
	CandidateMinusBaseline *int64             `json:"candidate_minus_baseline"`
}

type profileCommitProbe struct {
	MutationCount *int64 `json:"mutation_count"`
}

type profileSchemaPairOptions struct {
	FixturePath, WorkloadPath string
	BaselineDDL, CandidateDDL string
	Schedule                  *profileSchedule
	MeasureCommitStats        bool
}

type profileSchemaDDL struct {
	statements []string
	digest     string
}

// readProfileSchemaDDL reads a DDL file the way plan-compare does: relative
// paths resolve against the working directory.
func readProfileSchemaDDL(flag, path string) (profileSchemaDDL, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	ddls, err := memefish.ParseDDLs(abs, string(data))
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	if len(ddls) == 0 {
		return profileSchemaDDL{}, fmt.Errorf("%s: no DDL statements", flag)
	}
	out := profileSchemaDDL{digest: planReportDigest(string(data))}
	for _, ddl := range ddls {
		out.statements = append(out.statements, ddl.SQL())
	}
	return out, nil
}

// profileExecutedSQL is the text a side sends to Spanner.
func profileExecutedSQL(sql, execution string) string {
	if execution != "" {
		return execution
	}
	return sql
}

// captureSchemaPairProfiles runs one workload with baselines on a database
// built from the baseline DDL and candidates on one built from the candidate
// DDL, both seeded from the same fixture in one owned Omni runtime. It
// returns a report only when every capture, both seed checks, every commit
// probe and every cleanup succeeded.
func captureSchemaPairProfiles(ctx context.Context, opts profileSchemaPairOptions, deps profileSeededDeps) (report profileBatchComparison, err error) {
	if err := checkNoEmulatorHost(); err != nil {
		return report, err
	}
	fixture, err := readProfileFixture(opts.FixturePath, true)
	if err != nil {
		return report, err
	}
	var ddls [2]profileSchemaDDL
	for side, input := range []struct{ flag, path string }{{"--baseline-ddl", opts.BaselineDDL}, {"--candidate-ddl", opts.CandidateDDL}} {
		if ddls[side], err = readProfileSchemaDDL(input.flag, input.path); err != nil {
			return report, err
		}
	}
	data, err := os.ReadFile(opts.WorkloadPath)
	if err != nil {
		return report, err
	}
	pairs, err := readProfileWorkload(data, true)
	if err != nil {
		return report, err
	}
	if opts.MeasureCommitStats {
		writes := 0
		for i, pair := range pairs {
			if pair.dml == "" {
				continue
			}
			writes++
			if profileExecutedSQL(pair.Baseline, pair.BaselineExecution) != profileExecutedSQL(pair.Candidate, pair.CandidateExecution) {
				return report, fmt.Errorf("PROFILE workload pair %d: --measure-commit-stats requires the same executed DML on both sides", i+1)
			}
		}
		if writes == 0 {
			return report, errors.New("--measure-commit-stats requires at least one UPDATE or DELETE pair")
		}
	}
	var receipts profileSchemaPairReceipt
	sideReceipts := [2]*profileSchemaReceipt{&receipts.Baseline, &receipts.Candidate}
	for side, ddl := range ddls {
		*sideReceipts[side] = profileSchemaReceipt{
			DDLSHA256: ddl.digest, DDLStatements: len(ddl.statements),
			FixtureSHA256: planReportDigest(fixture.digest + "\x00" + ddl.digest),
		}
	}

	selected, err := startOwnedProfileRuntime(deps)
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
	var dbs [2]*profileSeededDB
	defer func() {
		for _, db := range dbs {
			if db != nil {
				err = errors.Join(err, db.close())
			}
		}
	}()
	names := [2]string{"baseline", "candidate"}
	var seeds [2]*profileSeedCheckReceipt
	for side := range dbs {
		if dbs[side], err = openProfileSeededDB(ctx, deps, selected.Runtime, ddls[side].statements, fixture.Seed); err != nil {
			return report, fmt.Errorf("%s: %w", names[side], err)
		}
		if seeds[side], err = runProfileSeedCheck(ctx, dbs[side].clients.Client, fixture); err != nil {
			return report, fmt.Errorf("%s seed check before the workload: %w", names[side], err)
		}
	}
	if seeds[0].Rows != seeds[1].Rows || seeds[0].RowsSHA256 != seeds[1].RowsSHA256 {
		return report, fmt.Errorf("seed check differs across schemas (baseline %d rows %s, candidate %d rows %s)",
			seeds[0].Rows, seeds[0].RowsSHA256, seeds[1].Rows, seeds[1].RowsSHA256)
	}
	var targets [2]profileCaptureTarget
	for side, db := range dbs {
		targets[side] = profileCaptureTarget{client: db.clients.Client, writer: db.writer, fixtureDigest: sideReceipts[side].FixtureSHA256}
	}
	report, err = executeProfileWorkload(ctx, targets, pairs, opts.Schedule)
	// Both seeds are verified after a failed workload too.
	for side, db := range dbs {
		if checkErr := verifyProfileSeedAfter(ctx, db.clients.Client, fixture, seeds[side]); checkErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", names[side], checkErr))
		}
	}
	if err != nil {
		return report, err
	}
	// Release the PROFILE databases before the commit probes create more.
	for side, db := range dbs {
		closeErr := db.close()
		dbs[side] = nil
		if closeErr != nil {
			return report, fmt.Errorf("%s: %w", names[side], closeErr)
		}
	}
	if opts.MeasureCommitStats {
		for i, pair := range pairs {
			if pair.dml == "" {
				continue
			}
			comparison := &report.Comparisons[i]
			executed := profileExecutedSQL(pair.Baseline, pair.BaselineExecution)
			stats := &profileCommitStats{ExecutedSQLSHA256: planReportDigest(executed), AffectedRows: *comparison.AffectedRows}
			probes := [2]*profileCommitProbe{&stats.Baseline, &stats.Candidate}
			for side := range probes {
				count, err := runProfileCommitProbe(ctx, deps, selected.Runtime, ddls[side].statements, fixture, pair, executed, stats.AffectedRows, seeds[0])
				if err != nil {
					return report, fmt.Errorf("PROFILE workload pair %d commit probe on %s: %w", i+1, names[side], err)
				}
				probes[side].MutationCount = count
			}
			stats.CandidateMinusBaseline = profileCommitDelta(stats.Baseline.MutationCount, stats.Candidate.MutationCount)
			comparison.CommitStats = stats
		}
	}
	seed := seeds[0]
	equal := true
	seed.EqualAcrossSchemas = &equal
	seed.UnchangedAfterWorkload = true
	identity := selected.Identity
	report.Mode = profileSchemaPairMode
	report.Runtime = &identity
	report.Schemas = &receipts
	report.Fixture = &profileFixtureReceipt{SHA256: fixture.digest, SeedStatements: len(fixture.Seed), SeedCheck: seed}
	return report, nil
}

// runProfileCommitProbe commits sql once in a fresh database seeded like the
// PROFILE databases and returns its CommitStats.mutation_count, or nil when
// the commit returned none. The DML must affect the same rows count PROFILE
// observed; otherwise the transaction is rolled back and the probe fails.
func runProfileCommitProbe(ctx context.Context, deps profileSeededDeps, runtime spanemuboost.RuntimeHandle, ddl []string, fixture preparedProfileFixture, pair preparedProfilePair, sql string, affected int64, seed *profileSeedCheckReceipt) (_ *int64, err error) {
	returning, err := profileThenReturn(sql)
	if err != nil {
		return nil, err
	}
	clients, err := deps.Open(ctx, runtime, ddl, fixture.Seed)
	if err != nil {
		return nil, fmt.Errorf("create probe database: %w", err)
	}
	defer func() {
		if closeErr := clients.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("drop probe database: %w", closeErr))
		}
	}()
	got, err := runProfileSeedCheck(ctx, clients.Client, fixture)
	if err != nil {
		return nil, fmt.Errorf("probe seed check: %w", err)
	}
	if got.Rows != seed.Rows || got.RowsSHA256 != seed.RowsSHA256 {
		return nil, fmt.Errorf("probe seed check differs from the PROFILE seed (%d rows, PROFILE %d)", got.Rows, seed.Rows)
	}
	response, err := clients.Client.ReadWriteTransactionWithOptions(ctx, func(ctx context.Context, txn *spanner.ReadWriteTransaction) error {
		stmt := spanner.Statement{SQL: sql, Params: pair.params}
		var count int64
		if returning {
			iter := txn.Query(ctx, stmt)
			defer iter.Stop()
			for {
				_, err := iter.Next()
				if errors.Is(err, iterator.Done) {
					break
				}
				if err != nil {
					return err
				}
			}
			count = iter.RowCount
		} else {
			var err error
			if count, err = txn.Update(ctx, stmt); err != nil {
				return err
			}
		}
		if count != affected {
			return fmt.Errorf("commit probe affected %d rows, but PROFILE affected %d", count, affected)
		}
		return nil
	}, spanner.TransactionOptions{CommitOptions: spanner.CommitOptions{ReturnCommitStats: true}})
	if err != nil {
		return nil, err
	}
	if response.CommitStats == nil {
		return nil, nil
	}
	count := response.CommitStats.GetMutationCount()
	return &count, nil
}

// profileSchemaPairFlagError runs after profileFixtureFlagError, so a set
// --fixture already implies --capture.
func profileSchemaPairFlagError(fixture, baselineDDL, candidateDDL string, measureCommitStats bool) error {
	pair := baselineDDL != "" || candidateDDL != ""
	switch {
	case pair && (baselineDDL == "" || candidateDDL == ""):
		return errors.New("--baseline-ddl and --candidate-ddl are required together")
	case pair && fixture == "":
		return errors.New("--baseline-ddl and --candidate-ddl require --capture and --fixture")
	case measureCommitStats && !pair:
		return errors.New("--measure-commit-stats requires --baseline-ddl and --candidate-ddl")
	}
	return nil
}

// profileCommitDelta is nil unless both counts are available: a missing
// CommitStats is unknown, not zero.
func profileCommitDelta(baseline, candidate *int64) *int64 {
	if baseline == nil || candidate == nil {
		return nil
	}
	delta := *candidate - *baseline
	return &delta
}
