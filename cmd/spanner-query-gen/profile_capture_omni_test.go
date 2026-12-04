//go:build integration && omni

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
)

func TestIntegrationProfileCaptureMatrixOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	const ddl = `CREATE TABLE SampleItems (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);
CREATE INDEX BySeq ON SampleItems(Seq);`
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "profile-workload.sql", ddl)),
	)
	rows := make([]*spanner.Mutation, 1000)
	for i := range rows {
		id := int64(i + 1)
		rows[i] = spanner.Insert("SampleItems", []string{"Id", "Seq", "Payload"}, []any{id, id, fmt.Sprintf("payload-%d", id)})
	}
	if _, err := clients.Client.Apply(t.Context(), rows); err != nil {
		t.Fatal(err)
	}

	manifest := filepath.Join(t.TempDir(), "workload.json")
	writeTestFile(t, manifest, `{"version":"v1alpha1","pairs":[
		{
			"case_id":"narrow",
			"baseline_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
			"candidate_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
			"bindings":{"bound":{"type":{"code":"INT64"},"value":"990"}}
		},
		{
			"case_id":"wide",
			"baseline_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
			"candidate_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
			"bindings":{"bound":{"type":{"code":"INT64"},"value":"100"}}
		}
	]} `)
	db := "projects/" + clients.ProjectID + "/instances/" + clients.InstanceID + "/databases/" + clients.DatabaseID
	t.Setenv("SPANNER_EMULATOR_HOST", clients.URI())
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--capture", manifest, "--database", db}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Comparisons) != 2 {
		t.Fatalf("comparisons = %d", len(report.Comparisons))
	}
	for i, want := range []int{10, 900} {
		pair := report.Comparisons[i]
		if pair.ResultRows != want || pair.OrderedEqual == nil || !*pair.OrderedEqual ||
			pair.Baseline.RowsScanned == nil || pair.Candidate.RowsScanned == nil {
			t.Errorf("%s: %+v", pair.CaseID, pair)
		}
		t.Logf("%s: %d rows, baseline read %v, candidate read %v", pair.CaseID, pair.ResultRows, pair.Baseline.RowsScanned, pair.Candidate.RowsScanned)
	}
}
