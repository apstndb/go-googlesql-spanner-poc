//go:build integration && omni

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// TestIntegrationProfileSeededCaptureOnOmni runs seeded captures with the
// production fixture database path. The cold-start constructor is replaced
// by an attachment to the test endpoint so that the database list can show
// every fixture database is dropped after success, a comparison mismatch and
// a failed seed.
func TestIntegrationProfileSeededCaptureOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	databases := func() []string {
		var names []string
		it := seed.DatabaseClient.ListDatabases(t.Context(), &databasepb.ListDatabasesRequest{Parent: seed.InstancePath()})
		for {
			db, err := it.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, db.GetName())
		}
		slices.Sort(names)
		return names
	}
	before := databases()
	deps := defaultProfileSeededDeps()
	starts := 0
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		starts++
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name string, value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		writeTestFile(t, path, string(data))
		return path
	}
	ddl := []string{
		"CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id)",
		"CREATE INDEX SamplesBySeq ON Samples(Seq)",
	}
	fixture := write("fixture.json", map[string]any{
		"version": "v1alpha1", "ddl": ddl,
		"seed":       []string{"INSERT INTO Samples (Id, Seq, Payload) SELECT n, n, CONCAT('payload-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n"},
		"seed_check": map[string]any{"sql": "SELECT COUNT(*), SUM(Seq), COUNTIF(Payload = CONCAT('payload-', CAST(Id AS STRING))) FROM Samples", "expected_rows": [][]string{{"1000", "500500", "1000"}}},
	})
	pair := func(caseID, base, index, bound string) map[string]any {
		return map[string]any{
			"case_id": caseID, "baseline_sql": base, "candidate_sql": index,
			"bindings": map[string]any{"bound": map[string]any{"type": map[string]string{"code": "INT64"}, "value": bound}},
		}
	}
	forced := func(sql string) (string, string) {
		return strings.ReplaceAll(sql, "Samples ", "Samples@{FORCE_INDEX=_BASE_TABLE} "), strings.ReplaceAll(sql, "Samples ", "Samples@{FORCE_INDEX=SamplesBySeq} ")
	}
	readBase, readIndex := forced("@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM Samples WHERE Seq > @bound ORDER BY Seq")
	updateBase, updateIndex := forced("@{OPTIMIZER_VERSION=9} UPDATE Samples SET Payload='changed' WHERE Seq > @bound")
	deleteBase, deleteIndex := forced("@{OPTIMIZER_VERSION=9} DELETE FROM Samples WHERE Seq > @bound THEN RETURN Id, Payload")
	workload := write("workload.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-selective", readBase, readIndex, "990"),
		pair("update-count", updateBase, updateIndex, "997"),
		pair("delete-returning", deleteBase, deleteIndex, "998"),
		pair("delete-returning-none", deleteBase, deleteIndex, "1000"),
	}})
	schedule := &profileSchedule{Warmup: 1, Repeat: 3, Order: profileAlternatingOrder}

	report, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: fixture, WorkloadPath: workload, Schedule: schedule}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_SEEDED_EVIDENCE"); dir != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "profile-seeded-report.json"), string(data))
	}
	check := report.Fixture.SeedCheck
	if report.Runtime == nil || report.Runtime.Source != planReportIdentitySourceRuntimeTargets || report.Fixture.DDLStatements != 2 || report.Fixture.SeedStatements != 1 ||
		check == nil || check.Rows != 1 || check.ExpectedRowsMatched == nil || !*check.ExpectedRowsMatched || !check.UnchangedAfterWorkload || report.ReadTimestamp == nil {
		t.Fatalf("receipts %+v %+v %+v", report.Runtime, report.Fixture, check)
	}
	want := []struct {
		kind, equivalence string
		rows              int
		affected          int64
	}{
		{"query", "result_rows", 10, -1},
		{"dml", "affected_row_count_only", 0, 3},
		{"dml", "returned_rows_and_affected_row_count", 2, 2},
		{"dml", "returned_rows_and_affected_row_count", 0, 0},
	}
	for i, comparison := range report.Comparisons {
		w := want[i]
		if comparison.StatementKind != w.kind || comparison.Equivalence != w.equivalence || comparison.ResultRows != w.rows ||
			(w.affected >= 0) != (comparison.AffectedRows != nil) || comparison.AffectedRows != nil && *comparison.AffectedRows != w.affected ||
			comparison.FixtureComparison != "same_digest" || len(comparison.Samples) != 3 || comparison.SampleSummary == nil {
			t.Errorf("%s: %+v", comparison.CaseID, comparison)
		}
		for _, sample := range comparison.Samples {
			if (sample.OrderedEqual == nil) != (w.equivalence == "affected_row_count_only") || sample.Baseline.ElapsedTime == nil {
				t.Errorf("%s sample %d: %+v", comparison.CaseID, sample.Round, sample)
			}
		}
		t.Logf("%s %s: rows %d affected %v baseline scanned %v candidate scanned %v", comparison.CaseID, comparison.Equivalence, comparison.ResultRows,
			profileCountLabel(comparison.AffectedRows), comparison.SampleSummary.Baseline.RowsScanned, comparison.SampleSummary.Candidate.RowsScanned)
	}

	// The candidate deletes one more row: no report, the seed is intact and
	// the fixture database is dropped.
	mismatch := write("mismatch.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("delete-returning", deleteBase, strings.Replace(deleteIndex, "Seq > @bound", "Seq >= @bound", 1), "998"),
	}})
	if report, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: fixture, WorkloadPath: mismatch, Schedule: schedule}, deps); err == nil || !strings.Contains(err.Error(), "different affected row counts (baseline 2, candidate 3)") || report.Comparisons != nil {
		t.Fatalf("mismatch: %v, %+v", err, report)
	}

	// A failing seed leaves no database behind.
	badSeed := write("bad-seed.json", map[string]any{"version": "v1alpha1", "ddl": ddl, "seed": []string{
		"INSERT INTO Samples (Id, Seq, Payload) VALUES (1, 1, 'a')", "INSERT INTO Samples (Id, Seq, Payload) VALUES (1, 2, 'b')",
	}})
	if _, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: badSeed, WorkloadPath: workload, Schedule: schedule}, deps); err == nil || !strings.Contains(err.Error(), "create fixture database") {
		t.Fatalf("bad seed: %v", err)
	}

	if starts != 3 {
		t.Fatalf("runtime starts = %d", starts)
	}
	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
