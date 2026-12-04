package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const exampleProfile = `{
 "version":"v1alpha1","case_id":"lookup","mode":"PROFILE","complete":true,
 "sql":"SELECT V FROM T WHERE Id=@id","bindings":{"id":{"type":{"code":"INT64"},"value":"17"}},
 "result_set":{"metadata":{"rowType":{"fields":[{"name":"V","type":{"code":"STRING"}}]}},
 "rows":[["private-a"],["private-a"],["private-b"]],
 "stats":{"queryPlan":{"planNodes":[{"index":1,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_target":"T"},
 "executionStats":{"scanned_rows":{"total":"4"}}}]},
 "queryStats":{"rows_returned":"3","rows_scanned":"4","query_text":"SELECT V FROM T WHERE Id=@id"}}}
}`

func TestProfileCompareOffline(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	writeTestFile(t, a, exampleProfile)
	query := "SELECT V FROM T WHERE Id=@id"
	candidate := strings.ReplaceAll(exampleProfile, query, "SELECT V FROM T@{FORCE_INDEX=Idx} WHERE Id=@id")
	candidate = strings.Replace(candidate, `["private-a"],["private-a"],["private-b"]`, `["private-b"],["private-a"],["private-a"]`, 1)
	candidate = strings.Replace(candidate, `"scanned_rows":{"total":"4"}`, `"Seek Count":{"total":"0"}`, 1)
	writeTestFile(t, b, candidate)
	var out bytes.Buffer
	args := []string{"profile-compare", "--baseline", a, "--candidate", b}
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var result profileComparison
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.StatementKind != "query" || result.Equivalence != "result_rows" || result.OrderedEqual == nil || *result.OrderedEqual ||
		result.ResultMultisetEqual == nil || !*result.ResultMultisetEqual || result.ColumnNamesEqual == nil || !*result.ColumnNamesEqual ||
		result.AffectedRows != nil || len(result.Warnings) != 0 || result.ResultRows != 3 || result.DistinctRows != 2 || result.Baseline.SQLSHA256 == result.Candidate.SQLSHA256 || result.FixtureComparison != "unattested" {
		t.Fatalf("wrong comparison: %s", out.Bytes())
	}
	if result.Baseline.Scans[0].SeekCount != nil || result.Candidate.Scans[0].SeekCount.GetStringValue() != "0" || result.Candidate.Scans[0].ScannedRows != nil || result.Candidate.ElapsedTime != nil {
		t.Fatal("lost absent/zero distinction")
	}
	for _, secret := range []string{"private-a", "private-b", "SELECT V", `"17"`} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("output included %q", secret)
		}
	}
	for _, tc := range []struct{ label, from, to, why string }{
		{"case", `"lookup"`, `"other"`, "different case_id"},
		{"mode", `"PROFILE"`, `"PLAN"`, "PROFILE capture"},
		{"incomplete", `"complete":true`, `"complete":false`, "complete PROFILE"},
		{"extra", `"complete":true`, `"complete":true,"extra":1`, "unknown field"},
		{"duplicate", `"complete":true`, `"complete":false,"complete":true`, "duplicate field"},
		{"duplicate binding", `"id":{"type"`, `"id":{},"id":{"type"`, "duplicate field"},
		{"digest", `"bindings":`, `"fixture_sha256":"bad","bindings":`, "fixture_sha256"},
		{"binding", `"17"`, `"18"`, "different typed bindings"},
		{"binding type", `"INT64"`, `"STRING"`, "different typed bindings"},
		{"no value", `,"value":"17"`, "", "invalid typed binding"},
		{"unbound", `"bindings":{"id":{"type":{"code":"INT64"},"value":"17"}}`, `"bindings":{}`, "parameters and supplied bindings"},
		{"enum spelling", `"type":{"code":"INT64"},"value":"17"`, `"type":{"code":"ENUM","protoTypeFqn":"app.Status"},"value":"Ready"`, "invalid typed binding"},
		{"column type", `"code":"STRING"`, `"code":"JSON"`, "different result row types"},
		{"column count", `"fields":[{"name":"V","type":{"code":"STRING"}}]`, `"fields":[{"name":"V","type":{"code":"STRING"}},{"name":"W","type":{"code":"STRING"}}]`, "row does not match"},
		{"row arity", `["private-a"]`, `[]`, "row does not match"},
		{"duplicates", `["private-a"]`, `["private-b"]`, "different result row multisets"},
		{"truncated", `"rows_returned":"3"`, `"rows_returned":"4"`, "rows_returned"},
		{"sql receipt", `"query_text":"SELECT V`, `"query_text":"SELECT Q`, "query_text"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			input := strings.Replace(exampleProfile, tc.from, tc.to, 1)
			if input == exampleProfile {
				t.Fatal("fixture substitution failed")
			}
			writeTestFile(t, b, input)
			var rejected bytes.Buffer
			err := run(args, &rejected, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.why) || rejected.Len() != 0 {
				t.Fatalf("want %s, got %v", tc.why, err)
			}
		})
	}
}

func TestProfileCompareNestedNullsAndEmptyResults(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	base := strings.Replace(exampleProfile, `"type":{"code":"STRING"}`, `"type":{"code":"ARRAY","arrayElementType":{"code":"FLOAT64"}}`, 1)

	for _, tc := range []struct {
		label, left, right string
		equal              bool
	}{
		{"special floats and nulls", `[["NaN",null,"Infinity"]],[[null]],[null]`, `[null],[[null]],[["NaN",null,"Infinity"]]`, true},
		{"null is not empty", `[null],[[null]],[[]]`, `[[]],[[null]],[[]]`, false},
		{"empty", "", "", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			for path, rows := range map[string]string{a: tc.left, b: tc.right} {
				data := strings.Replace(base, `["private-a"],["private-a"],["private-b"]`, rows, 1)
				if rows == "" {
					data = strings.Replace(data, `"rows_returned":"3"`, `"rows_returned":"0"`, 1)
				}
				writeTestFile(t, path, data)
			}
			err := run([]string{"profile-compare", "--baseline", a, "--candidate", b}, &bytes.Buffer{}, &bytes.Buffer{})
			if (err == nil) != tc.equal {
				t.Fatalf("equal=%t, err=%v", tc.equal, err)
			}
		})
	}
}

func TestProfileRejectsPlanOnly(t *testing.T) {
	data := strings.Replace(exampleProfile, `"executionStats":{"scanned_rows":{"total":"4"}}`, `"executionStats":{}`, 1)
	data = strings.Replace(data, `"queryStats":{"rows_returned":"3","rows_scanned":"4","query_text":"SELECT V FROM T WHERE Id=@id"}`, `"queryStats":{"optimizer_version":"9"}`, 1)
	data = strings.Replace(data, `"optimizer_version":"9"`, `"optimizer_version":"9","cpu_time":null`, 1)
	data = strings.Replace(data, `"executionStats":{}`, `"executionStats":{"rows":{"total":{}}}`, 1)
	file := filepath.Join(t.TempDir(), "plan")
	writeTestFile(t, file, data)
	if _, err := loadProfile(file); err == nil || !strings.Contains(err.Error(), "missing PROFILE execution statistics") {
		t.Fatalf("plan-only: %v", err)
	}
}

func TestProfileFixtureIdentityAndNumericCount(t *testing.T) {
	dir := t.TempDir()
	digest := strings.Repeat("1", 64)
	withFixture := func(name, id string) string {
		data := strings.Replace(exampleProfile, `"rows_returned":"3"`, `"rows_returned":3`, 1)
		if id != "" {
			data = strings.Replace(data, `"complete":true`, `"complete":true,"fixture_sha256":"`+id+`"`, 1)
		}
		path := filepath.Join(dir, name)
		writeTestFile(t, path, data)
		return path
	}
	base := withFixture("baseline", digest)
	for _, tc := range []struct{ id, want string }{
		{digest, "same_digest"}, {strings.Repeat("2", 64), "different"}, {"", "unattested"},
	} {
		candidate := withFixture("candidate", tc.id)
		var out bytes.Buffer
		if err := run([]string{"profile-compare", "--baseline", base, "--candidate", candidate}, &out, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		var report profileComparison
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.FixtureComparison != tc.want || report.ResultRows != 3 {
			t.Fatalf("fixture comparison %q, rows %d: %v", report.FixtureComparison, report.ResultRows, err)
		}
	}
}
