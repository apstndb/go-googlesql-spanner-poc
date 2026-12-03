package main

import (
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
)

func TestIndexComparisonOccurrenceScopes(t *testing.T) {
	targets := []plancontract.ScanTarget{{Name: "Tracks", BaseTable: "Tracks", Kind: "table"}, {Name: "TracksByRank", BaseTable: "Tracks", Kind: "secondary_index"}}
	for _, tc := range []struct {
		name, sql, selector string
		ordinal             int
		targetText          string
	}{
		{"cte reference", "WITH Tracks AS (SELECT Id FROM Tracks AS stored) SELECT Id FROM Tracks", "", 0, "Tracks AS stored"},
		{"cte shadows other physical table", "WITH a AS (SELECT Id FROM Tracks), b AS (SELECT Id FROM a) SELECT Id FROM b", "", 0, "FROM Tracks"},
		{"scalar correlation", "SELECT (SELECT i.Id FROM Tracks AS i WHERE i.Id=o.Id) AS n FROM Tracks AS o", "i", 0, "Tracks AS i"},
		{"derived", "SELECT d.Id FROM (SELECT Id FROM Tracks AS t) AS d", "", 0, "Tracks AS t"},
		{"set ordinal", "SELECT Id FROM Tracks AS t UNION ALL SELECT Id FROM Tracks AS t", "t", 2, "UNION ALL SELECT Id FROM Tracks AS t"},
		{"ordered limited", "SELECT Id FROM Tracks ORDER BY Id LIMIT 1", "", 0, "FROM Tracks"},
		{"delete target", "DELETE FROM Tracks AS t WHERE t.Id=1", "", 0, "Tracks AS t"},
		{"update with nested read", "UPDATE Tracks AS t SET Rank = (SELECT MAX(Rank) FROM Tracks AS u) WHERE t.Id=1", "u", 0, "Tracks AS u"},
		{"update target", "UPDATE Tracks AS t SET Rank = 2 WHERE t.Id=1", "t", 0, "Tracks AS t"},
		{"correlated path", "SELECT t.Id FROM Tracks AS t, t.children AS child", "", 0, "Tracks AS t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			variants, err := indexPlanVariants(tc.sql, tc.selector, tc.ordinal, targets)
			if err != nil || len(variants) != 3 {
				t.Fatalf("variants %v, %v", variants, err)
			}
			baseline := variants[0].sql
			if !strings.Contains(baseline, tc.targetText) {
				t.Fatalf("target %q absent from baseline %s", tc.targetText, baseline)
			}
			want := strings.Replace(baseline, tc.targetText, strings.Replace(tc.targetText, "Tracks", "Tracks @{FORCE_INDEX=TracksByRank}", 1), 1)
			parsed, err := memefish.ParseStatement("", want)
			if err != nil {
				t.Fatal(err)
			}
			if variants[2].sql != parsed.SQL() {
				t.Fatalf("got %s, want %s", variants[2].sql, want)
			}
		})
	}
	for _, tc := range []struct {
		sql, selector string
		occurrence    int
	}{
		{"SELECT Id FROM Tracks UNION ALL SELECT Id FROM Tracks", "Tracks", 0},
		{"SELECT Id FROM Tracks", "Tracks", 2},
		{"WITH Tracks AS (SELECT 1 AS Id) SELECT Id FROM Tracks", "Tracks", 0},
		{"INSERT INTO Tracks (Id) VALUES (1)", "", 0},
	} {
		if _, err := indexPlanVariants(tc.sql, tc.selector, tc.occurrence, targets); err == nil {
			t.Errorf("unexpected success for %q", tc.sql)
		}
	}
}

func TestComparisonSchemaQualifiedAndImplicitPath(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{"SELECT 1 FROM Tracks AS music ORDER BY (SELECT COUNT(*) FROM music.Kids)", []string{"Tracks"}},
		{"SELECT 1 FROM music.Tracks AS music", []string{"music.Tracks"}},
		{"SELECT 1 FROM Tracks AS music JOIN music.Kids AS k ON TRUE", []string{"Tracks"}},
		{"SELECT (SELECT COUNT(*) FROM music.Kids) FROM Tracks AS music", []string{"Tracks"}},
		{"SELECT 1 FROM Tracks a WHERE EXISTS (WITH a AS (SELECT 1 AS n) SELECT n FROM a)", []string{"Tracks"}},
	} {
		s, err := memefish.ParseStatement("", tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		tables, err := comparisonOccurrences(s)
		if err != nil {
			t.Fatal(err)
		}
		if len(tables) != len(tc.want) {
			t.Fatalf("%s: tables %+v", tc.sql, tables)
		}
		for i, name := range tc.want {
			if tables[i].name != name {
				t.Errorf("%s: got %s, want %s", tc.sql, tables[i].name, name)
			}
		}
	}
}
