package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/api/iterator"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type profileWorkload struct {
	Version string                `json:"version"`
	Pairs   []profileWorkloadPair `json:"pairs"`
}

type profileWorkloadPair struct {
	CaseID    string `json:"case_id"`
	Baseline  string `json:"baseline_sql"`
	Candidate string `json:"candidate_sql"`
	// The optional execution texts are sent to Spanner in place of the
	// identifying SQL, for example with added hints. Spanner's query_text
	// must attest each one.
	BaselineExecution  string          `json:"baseline_execution_sql,omitempty"`
	CandidateExecution string          `json:"candidate_execution_sql,omitempty"`
	Bindings           profileBindings `json:"bindings"`
}

// profileSchedule repeats each pair's capture. Warmup rounds are compared
// but not reported. Measured round k runs the baseline first when k is odd
// and the candidate first when k is even.
type profileSchedule struct {
	Warmup int    `json:"warmup"`
	Repeat int    `json:"repeat"`
	Order  string `json:"order"`
}

const profileAlternatingOrder = "alternating_baseline_first"

// profileSample is one measured round of a pair, in execution order.
// OrderedEqual is omitted for DML without THEN RETURN, which returns no rows.
type profileSample struct {
	Round        int            `json:"round"`
	First        string         `json:"first"`
	OrderedEqual *bool          `json:"ordered_equal,omitempty"`
	Baseline     profileMetrics `json:"baseline"`
	Candidate    profileMetrics `json:"candidate"`
}

type preparedProfilePair struct {
	profileWorkloadPair
	params map[string]any
	// values and types hold the same bindings for the low-level write path.
	values map[string]*structpb.Value
	types  map[string]*spannerpb.Type
	// dml is UPDATE or DELETE for a write pair and empty for a read pair.
	dml string
}

func captureAndCompareProfiles(database, path string, schedule *profileSchedule) (profileBatchComparison, error) {
	if strings.TrimSpace(database) == "" {
		return profileBatchComparison{}, errors.New("--capture requires --database")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return profileBatchComparison{}, err
	}
	pairs, err := readProfileWorkload(data, false)
	if err != nil {
		return profileBatchComparison{}, err
	}
	ctx := context.Background()
	client, err := spanner.NewClient(ctx, database)
	if err != nil {
		return profileBatchComparison{}, err
	}
	defer client.Close()
	target := profileCaptureTarget{client: client}
	return executeProfileWorkload(ctx, [2]profileCaptureTarget{target, target}, pairs, schedule)
}

// readProfileWorkload accepts UPDATE and DELETE pairs only when writes is
// set, which the seeded --fixture mode does.
func readProfileWorkload(data []byte, writes bool) ([]preparedProfilePair, error) {
	var workload profileWorkload
	if err := decodeProfilePairManifest(data, &workload); err != nil {
		return nil, fmt.Errorf("invalid PROFILE workload: %w", err)
	}
	if workload.Version != "v1alpha1" || len(workload.Pairs) == 0 {
		return nil, errors.New("PROFILE workload requires version v1alpha1 and at least one pair")
	}
	pairs := make([]preparedProfilePair, 0, len(workload.Pairs))
	for i, pair := range workload.Pairs {
		prepared, err := prepareProfilePair(pair, writes)
		if err != nil {
			return nil, fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
		}
		pairs = append(pairs, prepared)
	}
	return pairs, nil
}

func prepareProfilePair(pair profileWorkloadPair, writes bool) (preparedProfilePair, error) {
	out := preparedProfilePair{profileWorkloadPair: pair, params: map[string]any{}, values: map[string]*structpb.Value{}, types: map[string]*spannerpb.Type{}}
	if strings.TrimSpace(pair.CaseID) == "" || pair.Bindings == nil {
		return out, errors.New("expected case_id and explicit bindings")
	}
	binds := map[string]profileBind{}
	for name, binding := range pair.Bindings {
		key := strings.ToLower(name)
		if _, dup := binds[key]; dup {
			return out, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		value := new(structpb.Value)
		if protojson.Unmarshal(binding.Type, typ) != nil || !validProfileType(typ) ||
			protojson.Unmarshal(binding.Value, value) != nil || !validProfileValue(value, typ) {
			return out, fmt.Errorf("invalid typed binding %q", name)
		}
		binds[key] = profileBind{typ: typ}
		out.params[name] = spanner.GenericColumnValue{Type: typ, Value: value}
		out.values[name], out.types[name] = value, typ
	}
	texts := []string{pair.Baseline, pair.Candidate}
	for _, execution := range []struct{ name, sql string }{
		{"baseline_execution_sql", pair.BaselineExecution}, {"candidate_execution_sql", pair.CandidateExecution},
	} {
		if execution.sql == "" {
			continue
		}
		if strings.TrimSpace(execution.sql) == "" {
			return out, fmt.Errorf("empty %s", execution.name)
		}
		texts = append(texts, execution.sql)
	}
	for i, sql := range texts {
		statements, err := memefish.ParseStatements("", sql)
		if err != nil || len(statements) != 1 {
			return out, errors.New("each capture requires one parseable GoogleSQL statement")
		}
		verb := ""
		switch statements[0].(type) {
		case *ast.QueryStatement:
		case *ast.Update:
			verb = "UPDATE"
		case *ast.Delete:
			verb = "DELETE"
		}
		switch {
		case verb == "" && !isProfileQuery(statements[0]):
			if writes {
				return out, errors.New("seeded profile capture accepts queries, UPDATE and DELETE")
			}
			return out, errors.New("profile capture accepts read-only queries")
		case verb != "" && !writes:
			return out, errors.New("profile capture accepts read-only queries; UPDATE and DELETE require --fixture")
		case i == 0:
			out.dml = verb
		case verb != out.dml:
			return out, fmt.Errorf("pair mixes %s and %s statements", profileStatementLabel(out.dml), profileStatementLabel(verb))
		}
		if err := checkProfileSQLBindings(sql, binds); err != nil {
			return out, err
		}
	}
	return out, nil
}

func isProfileQuery(stmt ast.Statement) bool {
	_, ok := stmt.(*ast.QueryStatement)
	return ok
}

// profileCaptureTarget is the database one side of every pair runs against.
// writer is nil when the target is read-only. A non-empty fixtureDigest is
// recorded on every capture from the target. queryOptions, when set, is sent
// with every read capture (the writer carries its own copy), and optimizer
// collects each capture's reported optimizer version.
type profileCaptureTarget struct {
	client        *spanner.Client
	writer        *profileWriter
	fixtureDigest string
	queryOptions  *spannerpb.ExecuteSqlRequest_QueryOptions
	optimizer     *profileOptimizerObserver
}

// executeProfileWorkload captures baselines on targets[0] and candidates on
// targets[1]. Read pairs use one read-only snapshot per database, shared when
// both sides use the same client. Write pairs run each side of each round in
// its own rolled-back transaction.
func executeProfileWorkload(ctx context.Context, targets [2]profileCaptureTarget, pairs []preparedProfilePair, schedule *profileSchedule) (profileBatchComparison, error) {
	var txs [2]*spanner.ReadOnlyTransaction
	txs[0] = targets[0].client.ReadOnlyTransaction()
	defer txs[0].Close()
	shared := targets[0].client == targets[1].client
	if shared {
		txs[1] = txs[0]
	} else {
		txs[1] = targets[1].client.ReadOnlyTransaction()
		defer txs[1].Close()
	}
	report := profileBatchComparison{
		Version: "v1alpha1", Schedule: schedule, Comparisons: make([]profileComparison, 0, len(pairs)),
	}
	reads := false
	for i, pair := range pairs {
		capture := func(side int, sql, execution string) (*loadedProfile, error) {
			target := targets[side]
			var profile *loadedProfile
			var err error
			if pair.dml != "" {
				if target.writer == nil {
					return nil, errors.New("write capture requires --fixture")
				}
				profile, err = target.writer.capture(ctx, pair, sql, execution, target.fixtureDigest)
			} else {
				profile, err = captureReadProfile(ctx, txs[side], pair, sql, execution, target.queryOptions)
				if err == nil {
					profile.capture.FixtureSHA256 = target.fixtureDigest
				}
			}
			if err != nil {
				return nil, err
			}
			if err := target.optimizer.observe(profile); err != nil {
				return nil, err
			}
			return profile, nil
		}
		reads = reads || pair.dml == ""
		comparison, err := captureProfilePair(capture, fmt.Sprintf("PROFILE workload pair %d", i+1), pair, schedule)
		if err != nil {
			return profileBatchComparison{}, err
		}
		report.Comparisons = append(report.Comparisons, comparison)
	}
	if !reads {
		return report, nil
	}
	var timestamps [2]*time.Time
	for side, tx := range txs {
		if timestamp, err := tx.Timestamp(); err == nil {
			timestamps[side] = &timestamp
		}
	}
	if shared {
		report.ReadTimestamp = timestamps[0]
	} else {
		report.ReadTimestamps = &profileSideTimestamps{Baseline: timestamps[0], Candidate: timestamps[1]}
	}
	return report, nil
}

// captureProfilePair runs one pair's schedule. Without a schedule it captures
// the baseline and then the candidate once, as before. Every round, warmups
// included, must compare equal within the pair, and every measured round must
// return the same typed row multiset and affected-row count as the first
// measured round.
// capture receives the side, 0 for baseline and 1 for candidate, so that
// identical SQL on both sides still runs against each side's own target.
func captureProfilePair(capture func(side int, sql, execution string) (*loadedProfile, error), label string, pair preparedProfilePair, schedule *profileSchedule) (profileComparison, error) {
	// round prefixes its errors with name, e.g. "PROFILE workload pair 1 round 2".
	round := func(name string, candidateFirst bool) (profileComparison, *loadedProfile, error) {
		sides := []struct {
			index                int
			name, sql, execution string
			out                  **loadedProfile
		}{{0, "baseline", pair.Baseline, pair.BaselineExecution, nil}, {1, "candidate", pair.Candidate, pair.CandidateExecution, nil}}
		var baseline, candidate *loadedProfile
		sides[0].out, sides[1].out = &baseline, &candidate
		if candidateFirst {
			sides[0], sides[1] = sides[1], sides[0]
		}
		for _, side := range sides {
			profile, err := capture(side.index, side.sql, side.execution)
			if err != nil {
				return profileComparison{}, nil, fmt.Errorf("%s %s: %w", name, side.name, err)
			}
			*side.out = profile
		}
		comparison, err := compareProfiles(baseline, candidate)
		if err != nil {
			return profileComparison{}, nil, fmt.Errorf("%s: %w", name, err)
		}
		return comparison, baseline, nil
	}
	if schedule == nil {
		comparison, _, err := round(label, false)
		return comparison, err
	}
	for w := range schedule.Warmup {
		if _, _, err := round(fmt.Sprintf("%s warmup %d", label, w+1), false); err != nil {
			return profileComparison{}, err
		}
	}
	var first profileComparison
	var reference *loadedProfile
	for i := range schedule.Repeat {
		k := i + 1
		candidateFirst := k%2 == 0
		comparison, baseline, err := round(fmt.Sprintf("%s round %d", label, k), candidateFirst)
		if err != nil {
			return profileComparison{}, err
		}
		if reference == nil {
			first, reference = comparison, baseline
			first.Samples = make([]profileSample, 0, min(schedule.Repeat, 64))
		} else if err := sameProfileRows(reference, baseline); err != nil {
			return profileComparison{}, fmt.Errorf("%s round %d: %w", label, k, err)
		} else if (first.AffectedRows == nil) != (comparison.AffectedRows == nil) ||
			first.AffectedRows != nil && *first.AffectedRows != *comparison.AffectedRows {
			return profileComparison{}, fmt.Errorf("%s round %d: affected row count %s differs from the first measured round (%s)",
				label, k, profileCountLabel(comparison.AffectedRows), profileCountLabel(first.AffectedRows))
		}
		order := "baseline"
		if candidateFirst {
			order = "candidate"
		}
		first.Samples = append(first.Samples, profileSample{
			Round: k, First: order, OrderedEqual: comparison.OrderedEqual,
			Baseline: comparison.Baseline, Candidate: comparison.Candidate,
		})
	}
	first.SampleSummary = summarizeProfileSamples(first.Samples)
	return first, nil
}

func profileCountLabel(n *int64) string {
	if n == nil {
		return "absent"
	}
	return fmt.Sprint(*n)
}

// sameProfileRows compares a measured round's typed rows with the first
// measured round. Volatile expressions can differ within one snapshot.
func sameProfileRows(reference, got *loadedProfile) error {
	left, right := reference.result.GetMetadata().GetRowType().GetFields(), got.result.GetMetadata().GetRowType().GetFields()
	if len(left) != len(right) {
		return errors.New("result row type differs from the first measured round")
	}
	for i := range left {
		if !proto.Equal(left[i].GetType(), right[i].GetType()) {
			return errors.New("result row type differs from the first measured round")
		}
	}
	a, err := profileRowKeys(reference.result.Rows)
	if err != nil {
		return err
	}
	b, err := profileRowKeys(got.result.Rows)
	if err != nil {
		return err
	}
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return fmt.Errorf("result row multiset differs from the first measured round (%d rows, now %d)", len(a), len(b))
	}
	return nil
}

// captureReadProfile executes execution when set, and sql otherwise. The
// capture keeps sql as its identity; validateProfile then requires Spanner's
// query_text to equal the executed text. Non-nil options are sent with the
// request and take precedence over the client's configured options.
func captureReadProfile(ctx context.Context, tx *spanner.ReadOnlyTransaction, pair preparedProfilePair, sql, execution string, options *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
	executed := sql
	if execution != "" {
		executed = execution
	}
	mode := spannerpb.ExecuteSqlRequest_PROFILE
	iter := tx.QueryWithOptions(ctx, spanner.Statement{SQL: executed, Params: pair.params}, spanner.QueryOptions{Mode: &mode, Options: options})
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
	stats, err := structpb.NewStruct(iter.QueryStats)
	if err != nil {
		return nil, fmt.Errorf("encode PROFILE statistics: %w", err)
	}
	return validateProfile(&loadedProfile{
		capture: profileCapture{
			Version: "v1alpha1", CaseID: pair.CaseID, SQL: sql, ExecutionSQL: execution, Mode: "PROFILE",
			Complete: true, Bindings: pair.Bindings,
		},
		result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: iter.Metadata.GetRowType()},
			Rows:     rows,
			Stats:    &spannerpb.ResultSetStats{QueryPlan: iter.QueryPlan, QueryStats: stats},
		},
	})
}
