package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestRunGenerateAndCheckWithSQLFunctions generates DTOs for a query that
// calls schema SQL UDFs, including an omitted default, a named argument, a
// UDF depending on another, and a view built on a UDF, then checks the file.
func TestRunGenerateAndCheckWithSQLFunctions(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), `CREATE SCHEMA app;
CREATE FUNCTION app.label(base INT64) RETURNS STRING AS (CAST(app.score(base) AS STRING));
CREATE FUNCTION app.score(base INT64, bonus INT64 DEFAULT 10, note STRING DEFAULT NULL) AS (base + bonus + IFNULL(LENGTH(note), 0));
CREATE TABLE Players (Id INT64 NOT NULL, Points INT64) PRIMARY KEY (Id);
CREATE VIEW PlayerScores SQL SECURITY INVOKER AS SELECT Players.Id, app.score(Players.Points) AS Score FROM Players;
`)
	configPath := filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, configPath, `
version: v1alpha
go:
  package: querydemo
  out: querydemo.sql.go
catalogs:
- {name: app, kind: spanner, ddl: schema.sql}
queries:
- name: GetPlayerScore
  catalog: app
  kind: sql
  sql: >-
    SELECT p.Id, app.score(p.Points) AS Defaulted,
      app.score(p.Points, note => 'x') AS Named,
      app.label(p.Points) AS Label, s.Score
    FROM Players AS p JOIN PlayerScores AS s ON s.Id = p.Id
    WHERE p.Id = @id
  params:
  - name: id
    type: INT64
  result:
    struct: PlayerScoreRow
`)
	var stderr bytes.Buffer
	if err := run([]string{"generate", "--config", configPath}, &bytes.Buffer{}, &stderr); err != nil {
		t.Fatalf("generate: %v, stderr = %s", err, stderr.String())
	}
	generated, err := os.ReadFile(filepath.Join(dir, "querydemo.sql.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`Defaulted\s+\S*(?:Int64|int64)`, `Named\s+\S*(?:Int64|int64)`,
		`Label\s+\S*(?:String|string)`, `Score\s+\S*(?:Int64|int64)`,
	} {
		if !regexp.MustCompile(field).Match(generated) {
			t.Errorf("generated file has no field matching %s:\n%s", field, generated)
		}
	}
	if err := run([]string{"check", "--config", configPath}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("check: %v", err)
	}
}
