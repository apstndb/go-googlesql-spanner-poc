package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanemuboost"
)

func TestProfileSchemaMatrixPreflightsAllCandidates(t *testing.T) {
	dir, config := profileConfigFixture(t)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","seed":["INSERT INTO Samples (Id,Seq,Payload) VALUES (1,2,'p')"],"seed_check":{"sql":"SELECT Id FROM Samples"}}`)
	cases := filepath.Join(dir, "cases.json")
	writeTestFile(t, cases, `{"version":"v1alpha1","cases":[{"case_id":"sample","target":"query/Payload","values":{"seq":"2"}}]}`)
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		t.Fatal("runtime opened before validating the last candidate")
		return nil, nil
	}
	_, err := captureSchemaProfileComparisons(t.Context(), profileSchemaPairOptions{
		FixturePath: fixture, BaselineDDL: filepath.Join(dir, "base.sql"),
		Config: &profileConfigInput{ConfigPath: config, Catalog: "app", CasesPath: cases},
	}, []string{filepath.Join(dir, "indexed.sql"), filepath.Join(dir, "missing.sql")}, deps)
	if err == nil || !strings.Contains(err.Error(), "candidate 2: --candidate-ddl") {
		t.Fatalf("error = %v", err)
	}
}

func TestProfileSchemaMatrixFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--candidate-ddl", ""}, "candidate DDL path is empty"},
		{[]string{"--candidate-ddl", "one.sql", "--candidate-ddl", "two.sql"}, "--baseline-ddl and --candidate-ddl are required together"},
	} {
		var out bytes.Buffer
		err := runProfileCompare(tc.args, &out, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%v: got err %v and output %q", tc.args, err, out.String())
		}
	}
}
