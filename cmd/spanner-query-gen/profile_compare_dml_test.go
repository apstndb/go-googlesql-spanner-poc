package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The testdata/profile_compare fixtures are PROFILE captures from Spanner
// Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, over mapLookupDDL with three Logs rows, two of them with
// Note "n". TestIntegrationProfileCompareOnOmni writes them; each DML ran in a
// read-write transaction that was rolled back.
func profileFixture(name string) string {
	return filepath.Join("testdata", "profile_compare", "omni_"+name+"_r4lts3.json")
}

// editProfileFixture writes a modified copy of a fixture to dir.
func editProfileFixture(t *testing.T, dir, name string, edit func(capture map[string]any, stats map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile(profileFixture(name))
	if err != nil {
		t.Fatal(err)
	}
	var capture map[string]any
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatal(err)
	}
	stats := capture["result_set"].(map[string]any)["stats"].(map[string]any)
	edit(capture, stats)
	out, err := json.Marshal(capture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+"-edited.json")
	writeTestFile(t, path, string(out))
	return path
}

func runProfileCompareJSON(t *testing.T, baseline, candidate string) (profileComparison, error) {
	t.Helper()
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--baseline", baseline, "--candidate", candidate}, &out, &bytes.Buffer{}); err != nil {
		if out.Len() != 0 {
			t.Errorf("rejected comparison wrote output: %s", out.Bytes())
		}
		return profileComparison{}, err
	}
	var report profileComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	return report, nil
}

func TestProfileCompareOmniCaptures(t *testing.T) {
	report, err := runProfileCompareJSON(t, profileFixture("select_base"), profileFixture("select_renamed"))
	if err != nil {
		t.Fatal(err)
	}
	if report.StatementKind != "query" || report.Equivalence != "result_rows" || report.ColumnNamesEqual == nil || *report.ColumnNamesEqual ||
		report.ResultMultisetEqual == nil || !*report.ResultMultisetEqual || report.ResultRows != 2 || report.AffectedRows != nil || len(report.Warnings) != 0 {
		t.Errorf("renamed columns: %+v", report)
	}

	for _, tc := range []struct {
		baseline, candidate string
		affected            int64
	}{
		{"update_base", "update_index", 2},
		// A zero count is an exact measurement, not a missing one.
		{"update_zero_base", "update_zero_index", 0},
	} {
		report, err := runProfileCompareJSON(t, profileFixture(tc.baseline), profileFixture(tc.candidate))
		if err != nil {
			t.Fatalf("%s: %v", tc.candidate, err)
		}
		if report.StatementKind != "dml" || report.Equivalence != "affected_row_count_only" || report.DMLStatement != "UPDATE" ||
			report.AffectedRows == nil || *report.AffectedRows != tc.affected || report.ResultRows != 0 ||
			report.ResultMultisetEqual != nil || report.OrderedEqual != nil || report.ColumnNamesEqual != nil ||
			len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "not compared") {
			t.Errorf("%s: %+v", tc.candidate, report)
		}
		if len(report.Baseline.Scans) == 0 || report.Baseline.RowsScanned == nil {
			t.Errorf("%s: missing DML read metrics: %+v", tc.candidate, report.Baseline)
		}
	}

	for _, tc := range []struct{ baseline, candidate, why string }{
		{"select_base", "update_base", "mixed read and write profiles"},
		{"update_base", "delete_base", "different DML statements (baseline UPDATE, candidate DELETE)"},
		{"update_base", "update_zero_base", "different case_id"},
		{"update_base", "update_return", "returning DML (THEN RETURN) is not supported"},
	} {
		if _, err := runProfileCompareJSON(t, profileFixture(tc.baseline), profileFixture(tc.candidate)); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s vs %s: want %q, got %v", tc.baseline, tc.candidate, tc.why, err)
		}
	}
}

func TestProfileCompareDMLCounts(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		label, name string
		edit        func(capture, stats map[string]any)
		why         string
	}{
		{"different count", "update_index", func(_, stats map[string]any) { stats["rowCountExact"] = "3" }, "different affected row counts (baseline 2, candidate 3)"},
		{"lower bound", "update_index", func(_, stats map[string]any) {
			delete(stats, "rowCountExact")
			stats["rowCountLowerBound"] = "2"
		}, "lower-bound row count"},
		{"missing count", "update_index", func(_, stats map[string]any) { delete(stats, "rowCountExact") }, "missing its exact affected row count"},
		{"negative count", "update_index", func(_, stats map[string]any) { stats["rowCountExact"] = "-1" }, "negative affected row count"},
		{"count on query", "select_renamed", func(_, stats map[string]any) { stats["rowCountExact"] = "2" }, "exact row count on a query capture"},
		// The statement hint is skipped; the verb still decides the kind.
		{"hinted query with count", "select_renamed", func(capture, stats map[string]any) {
			sql := "@{OPTIMIZER_VERSION=9} " + capture["sql"].(string)
			capture["sql"] = sql
			stats["queryStats"].(map[string]any)["query_text"] = sql
			stats["rowCountExact"] = "2"
		}, "exact row count on a query capture"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			baseline := profileFixture("update_base")
			if strings.HasPrefix(tc.name, "select") {
				baseline = profileFixture("select_base")
			}
			candidate := editProfileFixture(t, dir, tc.name, tc.edit)
			if _, err := runProfileCompareJSON(t, baseline, candidate); err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("want %q, got %v", tc.why, err)
			}
		})
	}

	// A hinted DML is still classified by its verb.
	hinted := editProfileFixture(t, dir, "update_index", func(capture, stats map[string]any) {
		sql := "@{OPTIMIZER_VERSION=9} " + capture["sql"].(string)
		capture["sql"] = sql
		stats["queryStats"].(map[string]any)["query_text"] = sql
	})
	if report, err := runProfileCompareJSON(t, profileFixture("update_base"), hinted); err != nil || report.DMLStatement != "UPDATE" {
		t.Fatalf("hinted DML: %+v, %v", report, err)
	}
}

func TestProfileCompareExecutionSQL(t *testing.T) {
	dir := t.TempDir()
	const identity = "SELECT Shard AS S, Id AS I FROM Logs WHERE Note=@note"
	// The candidate's identifying SQL omits the hint that was executed.
	withExecution := func(edit func(capture, stats map[string]any)) func(capture, stats map[string]any) {
		return func(capture, stats map[string]any) {
			capture["execution_sql"] = capture["sql"]
			capture["sql"] = identity
			if edit != nil {
				edit(capture, stats)
			}
		}
	}
	candidate := editProfileFixture(t, dir, "select_renamed", withExecution(nil))
	report, err := runProfileCompareJSON(t, profileFixture("select_base"), candidate)
	if err != nil {
		t.Fatal(err)
	}
	executed := "SELECT Shard AS S, Id AS I FROM Logs@{FORCE_INDEX=LogsByNote} WHERE Note=@note"
	if report.Candidate.SQLSHA256 != planReportDigest(identity) || report.Candidate.ExecutionSQLSHA256 != planReportDigest(executed) ||
		report.Baseline.ExecutionSQLSHA256 != "" {
		t.Errorf("execution digests: %+v / %+v", report.Baseline, report.Candidate)
	}

	for _, tc := range []struct {
		label string
		edit  func(capture, stats map[string]any)
		why   string
	}{
		{"no receipt", func(_, stats map[string]any) {
			delete(stats["queryStats"].(map[string]any), "query_text")
		}, "execution_sql requires the captured query_text"},
		{"receipt matches identity only", func(_, stats map[string]any) {
			stats["queryStats"].(map[string]any)["query_text"] = identity
		}, "query_text disagrees"},
		{"identity parameters differ", func(capture, _ map[string]any) {
			capture["sql"] = "SELECT Shard AS S, Id AS I FROM Logs WHERE Note=@other"
		}, "sql and execution_sql"},
		{"blank", func(capture, _ map[string]any) { capture["execution_sql"] = " " }, "empty execution_sql"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			path := editProfileFixture(t, dir, "select_renamed", withExecution(tc.edit))
			if _, err := runProfileCompareJSON(t, profileFixture("select_base"), path); err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("want %q, got %v", tc.why, err)
			}
		})
	}

	// The identifying SQL must name the executed operation. Each identity
	// uses the same @note binding as the executed statement.
	for _, tc := range []struct{ label, fixture, identity, why string }{
		{"query identity for UPDATE", "update_index", "SELECT Shard FROM Logs WHERE Note=@note", "different statements (query, UPDATE)"},
		{"DELETE identity for UPDATE", "update_index", "DELETE FROM Logs WHERE Note=@note", "different statements (DELETE, UPDATE)"},
		{"UPDATE identity for query", "select_renamed", "UPDATE Logs SET Tag='x' WHERE Note=@note", "different statements (UPDATE, query)"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			path := editProfileFixture(t, dir, tc.fixture, func(capture, _ map[string]any) {
				capture["execution_sql"] = capture["sql"]
				capture["sql"] = tc.identity
			})
			baseline := profileFixture("update_base")
			if tc.fixture == "select_renamed" {
				baseline = profileFixture("select_base")
			}
			if _, err := runProfileCompareJSON(t, baseline, path); err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("want %q, got %v", tc.why, err)
			}
		})
	}
	// A hint change in a DML statement is accepted.
	hinted := editProfileFixture(t, dir, "update_index", func(capture, _ map[string]any) {
		capture["execution_sql"] = capture["sql"]
		capture["sql"] = "UPDATE Logs SET Tag='x' WHERE Note=@note"
	})
	if report, err := runProfileCompareJSON(t, profileFixture("update_base"), hinted); err != nil || report.Candidate.ExecutionSQLSHA256 == "" || report.DMLStatement != "UPDATE" {
		t.Fatalf("hinted DML execution_sql: %+v, %v", report, err)
	}
}
