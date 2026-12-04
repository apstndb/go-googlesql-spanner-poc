package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileCompareBatch(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "batch.json")
	absolute := func(name string) string {
		t.Helper()
		full, err := filepath.Abs(profileFixture(name))
		if err != nil {
			t.Fatal(err)
		}
		return full
	}
	rel, err := filepath.Rel(dir, absolute("update_zero_base"))
	if err != nil {
		t.Fatal(err)
	}
	pairs := [...]profilePairFiles{
		{absolute("update_base"), absolute("update_index")},
		{rel, absolute("update_zero_index")},
	}
	write := func() {
		t.Helper()
		data, err := json.Marshal(profileBatchManifest{Version: "v1alpha1", Pairs: pairs[:]})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, manifest, string(data))
	}
	write()
	var out bytes.Buffer
	args := []string{"profile-compare", "--batch", manifest}
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Version != "v1alpha1" || len(report.Comparisons) != 2 {
		t.Fatalf("invalid batch report: %+v", report)
	}
	for i, count := range []int64{2, 0} {
		got := report.Comparisons[i].AffectedRows
		if got == nil || *got != count {
			t.Fatalf("pair %d affected_rows = %v", i+1, got)
		}
	}
	pairs[1].Candidate = absolute("update_index")
	write()
	out.Reset()
	if err := run(args, &out, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "PROFILE pair 2") || out.Len() != 0 {
		t.Fatalf("expected failed pair and no partial output, got %v, %s", err, out.String())
	}

	writeTestFile(t, manifest, `{"version":"v1alpha1","pairs":[{"baseline":"first.json","Baseline":"second.json","candidate":"third.json"}]}`)
	if err := run(args, &out, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "pair 1: duplicate field") || out.Len() != 0 {
		t.Fatalf("expected duplicate path error and no report, got %v, %s", err, out.String())
	}
}

func TestProfileReadWorkloadValidation(t *testing.T) {
	const base = `{"version":"v1alpha1","pairs":[{
		"case_id":"wide",
		"baseline_sql":"SELECT @id AS id",
		"candidate_sql":"SELECT @id AS renamed",
		"bindings":{"id":{"type":{"code":"INT64"},"value":"1"}}
	}]}`
	for _, tt := range []struct{ name, manifest, want string }{
		{"valid", base, ""},
		{"reject write", strings.Replace(base, "SELECT @id AS renamed", "DELETE FROM T WHERE Id=@id", 1), "read-only queries"},
		{"reject wrong bindings", strings.Replace(base, "SELECT @id AS renamed", "SELECT @other AS id", 1), "binding"},
		{"reject multi-statement", strings.Replace(base, "SELECT @id AS renamed", "SELECT @id; SELECT @id", 1), "one parseable"},
		{"reject duplicate binding", strings.Replace(base, `"id":{"type"`, `"id":{},"id":{"type"`, 1), "pair 1: duplicate field"},
		{"reject duplicate manifest field", strings.Replace(base, `"pairs":`, `"PAIRS":[],"pairs":`, 1), "duplicate field"},
		{"reject malformed typed value", strings.Replace(base, `"value":"1"`, `"value":"x"`, 1), "invalid typed binding"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readProfileWorkload([]byte(tt.manifest))
			if tt.want == "" {
				if err != nil || len(got) != 1 || len(got[0].params) != 1 {
					t.Fatalf("valid pair: %v, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}

func TestProfileCompareCaptureFlags(t *testing.T) {
	for _, tt := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--capture", "workload.json"}, "--capture requires --database"},
		{[]string{"--capture", "workload.json", "--batch", "batch.json"}, "--capture cannot be combined"},
		{[]string{"--batch", "batch.json", "--baseline", "summary.json"}, "--batch cannot be combined"},
		{[]string{"--database", "projects/p/instances/i/databases/d"}, "--database requires --capture"},
	} {
		if err := run(append([]string{"profile-compare"}, tt.flags...), &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("%v: want %q, got %v", tt.flags, tt.want, err)
		}
	}
}
