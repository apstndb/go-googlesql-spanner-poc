package querygen

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestKeepGoingAlsoReportsWritesAndSharedStructConflicts(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY (Id)")
	config := QueryCodegenConfig{
		Package: "db", Client: GoStructTargetSpanner,
		Schemas: []QueryCodegenSchema{{Name: "app", Dialect: "spanner", DDL: "schema.sql"}},
		Queries: []QueryCodegenQuery{
			{Name: "Unnamed", Catalog: "app", SQL: "SELECT 1", ResultStruct: "UnnamedRow"},
			{Name: "MissingA", Catalog: "app", SQL: "SELECT MissingColA FROM T", ResultStruct: "BadA"},
			{Name: "MissingB", Catalog: "app", SQL: "SELECT MissingColB FROM T", ResultStruct: "BadB"},
			{Name: "First", Catalog: "app", SQL: "SELECT Id FROM T", ResultStruct: "Shared"},
			{Name: "Second", Catalog: "app", SQL: "SELECT CAST(Id AS STRING) AS Id FROM T", ResultStruct: "Shared"},
			{Name: "Third", Catalog: "app", SQL: "SELECT Id FROM T", ResultStruct: "AnotherRow"},
			{Name: "Fourth", Catalog: "app", SQL: "SELECT CAST(Id AS STRING) AS Id FROM T", ResultStruct: "AnotherRow"},
		},
		Writes: []QueryCodegenWrite{{Name: "BadWrite", Catalog: "app", Table: "Missing", Operation: "delete", InputStruct: "BadInput", Methods: []string{"dml"}}},
	}
	_, err := GenerateQueryCodeKeepGoing(config, dir)
	if err == nil {
		t.Fatal("invalid targets must fail generation")
	}
	after := -1
	for _, want := range []string{"query Unnamed", "MissingColA", "MissingColB", "Shared", "AnotherRow", "BadWrite"} {
		pos := strings.Index(err.Error(), want)
		if pos <= after {
			t.Fatalf("missing or out-of-order %q in %v", want, err)
		}
		after = pos
	}
	_, planErr := BuildQueryCodegenPlanKeepGoing(config, dir)
	joined, ok := planErr.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("want separate planning errors, got %v", planErr)
	}
	failures := joined.Unwrap()
	wantTargets := []string{"MissingColA", "MissingColB", "Shared", "AnotherRow", "BadWrite"}
	if len(failures) != len(wantTargets) {
		t.Fatalf("want planning errors only: %v", failures)
	}
	for i, target := range wantTargets {
		if !strings.Contains(failures[i].Error(), target) {
			t.Fatalf("planning error %d: got %v, want %s", i, failures[i], target)
		}
	}
}

func TestKeepGoingRejectsTargetWithoutClaimingSharedDTO(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY(Id); CREATE TABLE U (Id STRING(MAX) NOT NULL) PRIMARY KEY(Id)")
	cfg := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner, Schemas: []QueryCodegenSchema{{Name: "app", Dialect: "spanner", DDL: "schema.sql"}}}
	cfg.Queries = []QueryCodegenQuery{
		{Name: "First", Catalog: "app", SQL: "SELECT Id FROM T", ResultStruct: "Bar"},
		{Name: "Bar", Catalog: "app", SQL: "SELECT Id FROM T", ResultStruct: "B"},
		{Name: "Other", Catalog: "app", SQL: "SELECT Id FROM U", ResultStruct: "B"},
	}
	for _, scope := range []string{"query", "write"} {
		if scope == "write" {
			cfg.Queries = []QueryCodegenQuery{{Name: "WoneDML", Catalog: "app", SQL: "SELECT Id FROM T", ResultStruct: "A"}}
			cfg.Writes = []QueryCodegenWrite{
				{Name: "Wone", Catalog: "app", Table: "T", Operation: "delete", InputStruct: "NewIn", Methods: []string{"dml"}},
				{Name: "W2", Catalog: "app", Table: "U", Operation: "delete", InputStruct: "NewIn", Methods: []string{"dml"}},
			}
		}
		code, generationErr := GenerateQueryCodeKeepGoing(cfg, dir)
		plan, planningErr := BuildQueryCodegenPlanKeepGoing(cfg, dir)
		if code != "" || plan != nil {
			t.Fatalf("%s: rejected target produced code or a complete plan", scope)
		}
		for _, err := range []error{generationErr, planningErr} {
			if err == nil || !strings.Contains(err.Error(), "emitted by both") || strings.Contains(err.Error(), "conflicting types") {
				t.Fatalf("%s: %v", scope, err)
			}
		}
	}
}
func TestKeepGoingReportsBrokenDDLOnceAndChecksHealthyCatalog(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "bad.sql"), "BROKEN DDL")
	cfg := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner, Schemas: []QueryCodegenSchema{{Name: "bad", Dialect: "spanner", DDL: "bad.sql"}, {Name: "app", Dialect: "spanner"}},
		Queries: []QueryCodegenQuery{{Name: "BadA", Catalog: "bad", SQL: "SELECT 1 AS x"}, {Name: "Healthy", Catalog: "app", SQL: "SELECT 1"}, {Name: "BadB", Catalog: "bad", SQL: "SELECT 2 AS x"}}}
	code, err := GenerateQueryCodeKeepGoing(cfg, dir)
	if code != "" || err == nil || strings.Count(err.Error(), "catalog bad:") != 1 || !strings.Contains(err.Error(), "query Healthy:") {
		t.Fatalf("%q, %v", code, err)
	}
}
