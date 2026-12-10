package spanalyzer

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// sqlFunctionDDL declares the caller before its callee, so the GoogleSQL
// catalog must order registration by dependency, not by DDL order.
const sqlFunctionDDL = `
CREATE SCHEMA app;
CREATE FUNCTION app.nested(n INT64) AS ((SELECT app.leaf(n)));
CREATE FUNCTION app.leaf(x INT64 DEFAULT 4, label STRING(MAX) DEFAULT NULL) AS (x + IFNULL(LENGTH(label), 0));
CREATE FUNCTION app.exact(x INT64) RETURNS STRING SQL SECURITY INVOKER AS (CAST(x AS STRING));
CREATE FUNCTION app.shaped(x INT64) AS (STRUCT(x AS id, [x] AS nums));
CREATE FUNCTION app.zero() AS (1.5);
CREATE FUNCTION app.plain(s STRING) AS (UPPER(s));
CREATE TABLE Items (Id INT64 NOT NULL) PRIMARY KEY (Id);
CREATE VIEW ItemScores SQL SECURITY INVOKER AS SELECT Items.Id, app.leaf(Items.Id) AS Score FROM Items;
`

func TestBuildSchemaCatalogSQLFunction(t *testing.T) {
	catalog, err := BuildSchemaCatalog("schema.sql", sqlFunctionDDL)
	if err != nil {
		t.Fatalf("BuildSchemaCatalog() error = %v", err)
	}
	leaf := catalog.Functions["app.leaf"]
	if leaf == nil || leaf.ReturnType != nil || leaf.Definition != "x + IFNULL(LENGTH(label), 0)" || len(leaf.Parameters) != 2 {
		t.Fatalf("app.leaf = %#v", leaf)
	}
	if p := leaf.Parameters[0]; p.Name != "x" || p.Type.Code != spannerpb.TypeCode_INT64 || p.Default != "4" {
		t.Errorf("x = %#v", p)
	}
	if p := leaf.Parameters[1]; p.Name != "label" || p.Type.Code != spannerpb.TypeCode_STRING || p.Default != "NULL" {
		t.Errorf("label = %#v", p)
	}
	if exact := catalog.Functions["app.exact"]; exact == nil || exact.ReturnType == nil || exact.ReturnType.Code != spannerpb.TypeCode_STRING {
		t.Errorf("app.exact = %#v", exact)
	}

	// The final catalog reflects CREATE OR REPLACE and DROP.
	replaced, err := BuildSchemaCatalog("schema.sql", `CREATE SCHEMA s;
CREATE FUNCTION s.f() AS (1);
CREATE OR REPLACE FUNCTION s.f() RETURNS STRING AS ('a');
CREATE FUNCTION s.g() AS (2);
DROP FUNCTION s.g;`)
	if err != nil {
		t.Fatalf("BuildSchemaCatalog(replace) error = %v", err)
	}
	if f := replaced.Functions["s.f"]; f == nil || f.Definition != `"a"` && f.Definition != "'a'" || f.ReturnType == nil || len(replaced.Functions) != 1 {
		t.Fatalf("functions after replace and drop = %#v", replaced.Functions)
	}

	for _, tc := range []struct{ name, ddl, want string }{
		{"duplicate", "CREATE SCHEMA s; CREATE FUNCTION s.f() AS (1); CREATE FUNCTION s.f() AS (2)", "function s.f already exists"},
		{"default schema", "CREATE FUNCTION f(x INT64) RETURNS INT64 AS (x + 1)", "SQL function f must be created in a named schema"},
		{"definer", "CREATE SCHEMA s; CREATE FUNCTION s.f() SQL SECURITY DEFINER AS (1)", "only SQL SECURITY INVOKER"},
		{"other language", "CREATE FUNCTION f(x INT64) RETURNS INT64 LANGUAGE js AS (x)", `unsupported language "JS"`},
		{"remote default", `CREATE FUNCTION r(x INT64 DEFAULT 1) RETURNS INT64 NOT DETERMINISTIC LANGUAGE REMOTE OPTIONS (endpoint = "https://x")`, "unsupported default expression"},
		{"remote without return", `CREATE FUNCTION r(x INT64) NOT DETERMINISTIC LANGUAGE REMOTE OPTIONS (endpoint = "https://x")`, "has no return type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildSchemaCatalog("schema.sql", tc.ddl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAnalyzerRowTypeForSQLFunction(t *testing.T) {
	analyzer, err := NewAnalyzerFromDDL("schema.sql", sqlFunctionDDL)
	if err != nil {
		t.Fatalf("NewAnalyzerFromDDL() error = %v", err)
	}
	for _, tc := range []struct {
		sql  string
		want spannerpb.TypeCode
	}{
		{"SELECT app.leaf() AS v", spannerpb.TypeCode_INT64},                     // every default omitted
		{"SELECT app.leaf(label => 'a') AS v", spannerpb.TypeCode_INT64},         // named argument, x defaulted
		{"SELECT app.leaf(2, NULL) AS v", spannerpb.TypeCode_INT64},              // explicit NULL
		{"SELECT APP.LEAF(x => 1, label => 'b') AS v", spannerpb.TypeCode_INT64}, // case-insensitive names
		{"SELECT app.nested(5) AS v", spannerpb.TypeCode_INT64},                  // depends on app.leaf
		{"SELECT app.exact(5) AS v", spannerpb.TypeCode_STRING},                  // explicit RETURNS
		{"SELECT app.zero() AS v", spannerpb.TypeCode_FLOAT64},                   // no parameters, inferred
		{"SELECT app.plain('x') AS v", spannerpb.TypeCode_STRING},                // one-argument call
		{"SELECT Score AS v FROM ItemScores", spannerpb.TypeCode_INT64},          // view calling a SQL UDF
	} {
		rowType, err := analyzer.RowTypeForStatement(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		assertField(t, rowType.Fields[0], "v", tc.want)
	}

	// Inferred STRUCT and ARRAY results convert to Spanner row metadata.
	rowType, err := analyzer.RowTypeForStatement("SELECT app.shaped(5) AS v")
	if err != nil {
		t.Fatal(err)
	}
	shaped := rowType.Fields[0].GetType()
	fields := shaped.GetStructType().GetFields()
	if shaped.GetCode() != spannerpb.TypeCode_STRUCT || len(fields) != 2 || fields[0].GetName() != "id" || fields[0].GetType().GetCode() != spannerpb.TypeCode_INT64 ||
		fields[1].GetName() != "nums" || fields[1].GetType().GetArrayElementType().GetCode() != spannerpb.TypeCode_INT64 {
		t.Errorf("app.shaped type = %v", shaped)
	}

	for _, tc := range []struct{ sql, want string }{
		{"SELECT app.exact() AS v", "No matching signature"},
		{"SELECT app.leaf(1, 2) AS v", "No matching signature"},
		{"SELECT app.leaf(other => 2) AS v", "Named argument `other` does not exist"},
	} {
		if _, err := analyzer.RowTypeForStatement(tc.sql); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.sql, err, tc.want)
		}
	}
}

func TestAnalyzerSQLFunctionDiagnostics(t *testing.T) {
	for _, tc := range []struct{ name, ddl, want string }{
		{"unknown function", "CREATE SCHEMA s; CREATE FUNCTION s.f(x INT64) AS (s.absent(x))", "function s.f: Function not found: s.absent"},
		{"self reference", "CREATE SCHEMA s; CREATE FUNCTION s.f(x INT64) AS (s.f(x))", "SQL function dependency cycle: s.f -> s.f"},
		{"cycle", "CREATE SCHEMA s; CREATE FUNCTION s.b() AS (s.a()); CREATE FUNCTION s.a() AS (s.b())", "SQL function dependency cycle: s.a -> s.b -> s.a"},
		// The replaced definition must not resolve against the old one.
		{"replaced into self reference", "CREATE SCHEMA s; CREATE FUNCTION s.f() AS (1); CREATE OR REPLACE FUNCTION s.f() AS (s.f() + 1)", "SQL function dependency cycle: s.f -> s.f"},
		{"dropped dependency", "CREATE SCHEMA s; CREATE FUNCTION s.g() AS (1); CREATE FUNCTION s.f() AS (s.g()); DROP FUNCTION s.g", "function s.f: Function not found: s.g"},
		{"wrong result", "CREATE SCHEMA s; CREATE FUNCTION s.f(x INT64) RETURNS INT64 AS (TO_JSON_STRING(x))", "incompatible type STRING"},
		{"non-literal default", "CREATE SCHEMA s; CREATE FUNCTION s.f(x INT64 DEFAULT (1 + 2)) AS (x)", "default value must be a literal"},
		{"table body", "CREATE SCHEMA s; CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY (Id); CREATE FUNCTION s.f() AS ((SELECT COUNT(*) FROM T))", "function s.f: SQL function body reads a table or view"},
		{"case-only duplicate", "CREATE SCHEMA s; CREATE FUNCTION s.App_F() AS (1); CREATE FUNCTION s.app_f() AS (2)", "SQL functions s.App_F and s.app_f differ only in case"},
		{"information schema body", "CREATE SCHEMA s; CREATE FUNCTION s.f() AS ((SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES))", "reads a table or view"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewAnalyzerFromDDL("schema.sql", tc.ddl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// A scalar subquery that reads no table is allowed.
	if _, err := NewAnalyzerFromDDL("schema.sql", "CREATE SCHEMA s; CREATE FUNCTION s.f() AS ((SELECT MAX(v) FROM UNNEST([1, 2]) AS v))"); err != nil {
		t.Fatalf("table-free subquery: %v", err)
	}
}

// TestSQLFunctionManualCatalog covers library callers that build Function
// values directly: a Function without Definition keeps registering as a
// remote signature, and a SQL UDF is ordered by its current body.
func TestSQLFunctionManualCatalog(t *testing.T) {
	catalog, err := BuildSchemaCatalog("schema.sql", "CREATE SCHEMA app")
	if err != nil {
		t.Fatal(err)
	}
	int64Type := &TypeSpec{Code: spannerpb.TypeCode_INT64}
	catalog.Functions["app.manual_remote"] = &Function{
		Name: ObjectName{Parts: []string{"app", "manual_remote"}}, ReturnType: int64Type,
		Parameters: []*FunctionParameter{{Name: "x", Type: int64Type}},
	}
	// Map iteration and name order would both visit "app.a_caller" first.
	catalog.Functions["app.a_caller"] = &Function{
		Name: ObjectName{Parts: []string{"app", "a_caller"}}, Definition: "app.z_callee() * 2",
	}
	catalog.Functions["app.z_callee"] = &Function{
		Name: ObjectName{Parts: []string{"app", "z_callee"}}, Definition: "app.manual_remote(1)",
	}
	googleSQLCatalog, err := BuildGoogleSQLCatalogFromSpannerCatalog(catalog)
	if err != nil {
		t.Fatalf("BuildGoogleSQLCatalogFromSpannerCatalog() error = %v", err)
	}
	analyzer, err := NewAnalyzerFromGoogleSQLCatalog(googleSQLCatalog)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"SELECT app.manual_remote(1) AS v", "SELECT app.a_caller() AS v"} {
		rowType, err := analyzer.RowTypeForStatement(sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		assertField(t, rowType.Fields[0], "v", spannerpb.TypeCode_INT64)
	}
}
