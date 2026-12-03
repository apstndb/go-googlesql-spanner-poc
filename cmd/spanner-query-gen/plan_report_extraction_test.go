package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

func TestExtractionManifestOutputs(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: sample
catalogs:
- name: analytics
  kind: bigquery
queries:
- name: Q
  catalog: analytics
  kind: sql
  sql: SELECT 1 AS value
  result:
    struct: ValueRow
`)
	digest := planReportDigest("SELECT 1 AS value")
	manifest := fmt.Sprintf(`{"version":"v1alpha1","origins":[{"target_id":"query/Q","sql_sha256":"%s","source":"pkg/store.go","lines":{"start":3,"end":8},"fidelity":"substituted","reason":"dynamic ordering"}],"unanalysed":[{"source":"pkg/missing.go","reason":"unknown branches"}]}`, digest)
	path := filepath.Join(dir, "extraction.json")
	writeTestFile(t, path, manifest)
	for _, opts := range [][]string{{"--output", "json"}, {"--summary", "--output", "json"}, {"--output", "yaml"}, {"--output", "markdown"}} {
		args := append([]string{"plan-report", "--stable", "--config", config}, opts...)
		var bare, out bytes.Buffer
		if err := run(args, &bare, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(bare.String(), "extraction") {
			t.Fatal("absent input changed report")
		}
		if err := run(append(args, "--extraction-manifest", "extraction.json"), &out, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"pkg/store.go", "unknown branches", "query/Q", "substituted", "skipped"} {
			if !strings.Contains(out.String(), s) {
				t.Errorf("missing %q", s)
			}
		}
		if !strings.Contains(out.String(), planReportDigest(manifest)) {
			t.Fatal("missing manifest digest")
		}
		if opts[len(opts)-1] == "json" {
			var a, b map[string]json.RawMessage
			if err := json.Unmarshal(bare.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
			if len(b) != len(a)+1 || b["extraction"] == nil {
				t.Fatal("expected only extraction to be added")
			}
			for key, v := range a {
				if !bytes.Equal(v, b[key]) {
					t.Errorf("unrelated field %s changed", key)
				}
			}
		}
	}
	for _, invalid := range []string{
		strings.Replace(manifest, `"unanalysed":`, `"unanalysed":[],"unanalysed":`, 1),
		strings.Replace(manifest, `"source":`, `"Source":"elsewhere","source":`, 1),
		strings.Replace(manifest, `"start":3`, `"start":2,"start":3`, 1),
		strings.Replace(manifest, digest, strings.Repeat("a", 64), 1), strings.Replace(manifest, "query/Q", "query/Unknown", 1),
		strings.Replace(manifest, "pkg/store.go", "../store.go", 1), strings.Replace(manifest, "pkg/store.go", "pkg/store.go ", 1),
		strings.Replace(strings.Replace(manifest, "substituted", "verbatim", 1), "dynamic ordering", "  ", 1), strings.Replace(manifest, `"start":3`, `"start":9`, 1),
		strings.Replace(manifest, "substituted", "unverified", 1), strings.Replace(manifest, "dynamic ordering", "", 1), manifest + " {}",
	} {
		writeTestFile(t, path, invalid)
		var out bytes.Buffer
		if err := run([]string{"plan-report", "--config", config, "--extraction-manifest", path}, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
			t.Fatal("accepted invalid manifest or emitted partial output")
		}
	}
}

func TestExtractionEnumeratedVariantsAndUnanalysedSources(t *testing.T) {
	dir := t.TempDir()
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "List", Variants: []querygen.QueryCodegenPlanQueryVariant{
		{Label: "ascending", SQL: "SELECT 1 ORDER BY 1 ASC"}, {Label: "descending", SQL: "SELECT 1 ORDER BY 1 DESC"},
	}}}}
	queries := querygen.ExpandPlanReportQueries(plan.Queries)
	m := extractionManifest{Version: "v1alpha1"}
	for _, q := range queries {
		target, _ := initialReportQuery(q, querygen.QueryCodegenQuery{})
		m.Origins = append(m.Origins, sqlOrigin{sourceLocation: sourceLocation{Source: "app/orders.go"}, TargetID: target.TargetID, SQLSHA256: target.SQLSHA256, Fidelity: "enumerated"})
	}
	check := func(ok bool) {
		t.Helper()
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "manifest.json"), string(data))
		evidence, err := readExtractionManifest(dir, "manifest.json", querygen.QueryCodegenConfig{}, plan)
		if (err == nil) != ok {
			t.Fatalf("unexpected validation: %v", err)
		}
		if ok && len(evidence.Unanalysed) != len(m.Unanalysed) {
			t.Fatal("unanalysed entries were lost")
		}
		if ok && (evidence.ManifestSHA256 != planReportDigest(string(data)) || evidence.Attestation != "caller") {
			t.Fatal("missing caller attestation or byte digest")
		}
	}
	check(true)
	m.Origins = append(m.Origins, m.Origins[0])
	check(false)
	m.Origins = m.Origins[:2]
	m.Origins[1].SQLSHA256 = m.Origins[0].SQLSHA256
	check(false)
	m.Origins = nil
	plan.Queries = nil
	m.Unanalysed = []sourceGap{{sourceLocation: sourceLocation{Source: "app/orders.go"}, Reason: "runtime branch"}}
	m.Unanalysed = append(m.Unanalysed, m.Unanalysed[0])
	check(true)
	gaps := extractionSchema()["properties"].(map[string]any)["unanalysed"].(map[string]any)
	if gaps["uniqueItems"] == true {
		t.Fatal("schema rejects identical unanalysed entries")
	}
}

func TestExtractionFederatedInnerSQL(t *testing.T) {
	dir := t.TempDir()
	config := querygen.QueryCodegenConfig{Queries: []querygen.QueryCodegenQuery{{Name: "Lookup", Federated: querygen.QueryCodegenFederatedQuery{InnerSQL: "SELECT 1"}}}}
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "Lookup", SQL: "SELECT outer_col"}}}
	for _, sql := range []string{"SELECT 1", "SELECT outer_col"} {
		data := fmt.Sprintf(`{"version":"v1alpha1","origins":[{"target_id":"query/Lookup#inner","sql_sha256":"%s","source":"app.sql","fidelity":"verbatim"}]}`, planReportDigest(sql))
		writeTestFile(t, filepath.Join(dir, "manifest.json"), data)
		_, err := readExtractionManifest(dir, "manifest.json", config, plan)
		if (err == nil) != (sql == "SELECT 1") {
			t.Fatalf("SQL %q: %v", sql, err)
		}
	}
}
