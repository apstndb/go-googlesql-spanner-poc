//go:build integration && omni

package main

import (
	"testing"

	"github.com/apstndb/spanalyzer/plancontract"
)

func TestIntegrationSearchAndJoinLinksOnOmni(t *testing.T) {
	ddl := `CREATE TABLE Accounts (AccountId INT64 NOT NULL, SortTag INT64, Category INT64) PRIMARY KEY(AccountId);
 CREATE TABLE Activity (AccountId INT64 NOT NULL, Kind INT64 NOT NULL, EventId INT64 NOT NULL, Body STRING(MAX), Tokens TOKENLIST AS (TOKENIZE_FULLTEXT(Body)) HIDDEN) PRIMARY KEY(AccountId,Kind,EventId);
 CREATE SEARCH INDEX ActivityText ON Activity(Tokens);`
	ddls, err := parseBuiltInDDLs("activity.sql", ddl)
	if err != nil {
		t.Fatal(err)
	}
	clients := openOmniClients(t, ddls)
	for _, test := range []struct{ label, sql string }{
		{"search", "SELECT EventId FROM Activity WHERE SEARCH(Tokens, 'pending')"},
		{"outer", "SELECT a.AccountId, e.EventId FROM Accounts@{FORCE_INDEX=_BASE_TABLE} a LEFT JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE} Activity@{FORCE_INDEX=_BASE_TABLE} e ON a.AccountId=e.AccountId WHERE a.Category=@category ORDER BY a.SortTag LIMIT 10"},
		{"merge", "SELECT a.Kind,a.EventId,b.EventId FROM Activity a JOIN@{JOIN_METHOD=MERGE_JOIN} Activity b ON a.AccountId=b.AccountId"},
	} {
		t.Run(test.label, func(t *testing.T) {
			q := queryCase{SQL: test.sql}
			if test.label == "outer" {
				q.Params = map[string]interface{}{"category": int64(1)}
			}
			plan, err := analyzeVersionedSearchGraphPlan(t, clients.Client, q, 9)
			if err != nil {
				t.Fatal(err)
			}
			switch test.label {
			case "search":
				for _, p := range plancontract.NormalizeAccessPaths(plan, nil) {
					if p.ScanTarget == "ActivityText" && p.HasSearchCondition && len(p.SearchConditions) > 0 {
						return
					}
				}
			case "outer":
				if countPlanNodesWithMetadata(plan, "Distributed Outer Apply", map[string]string{"order_preserving": "true"}) > 0 {
					return
				}
			case "merge":
				for _, n := range plan.GetPlanNodes() {
					if n.GetDisplayName() != "Merge Join" {
						continue
					}
					left := 0
					for _, link := range n.GetChildLinks() {
						if link.GetType() == "Left" && link.GetVariable() != "" {
							left++
						}
					}
					if left >= 2 {
						return
					}
				}
			}
			t.Fatalf("missing %s plan evidence: %v", test.label, plan)
		})
	}
}
