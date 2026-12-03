package main

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
)

func TestIndexCompareTargetsOneJoinAlias(t *testing.T) {
	targets := []plancontract.ScanTarget{{Name: "T", Kind: "table", BaseTable: "T"}, {Name: "Idx", Kind: "secondary_index", BaseTable: "T"}}
	sql := "SELECT a.Id FROM T@{FORCE_INDEX=Idx,SCAN_METHOD=BATCH} AS a JOIN T@{FORCE_INDEX=_BASE_TABLE} AS b ON a.Id=b.Id"
	variants, err := indexPlanVariants(sql, "a", 0, targets)
	if err != nil || len(variants) != 3 {
		t.Fatalf("variants = %v, %v", variants, err)
	}
	for _, v := range variants {
		if !strings.Contains(v.sql, "SCAN_METHOD=BATCH") || !strings.Contains(v.sql, "T @{FORCE_INDEX=_BASE_TABLE} AS b") {
			t.Errorf("unrelated hint changed: %s", v.sql)
		}
	}
	if strings.Contains(variants[0].sql, "Idx") || !strings.Contains(variants[2].sql, "FORCE_INDEX=Idx") {
		t.Fatalf("variants = %v", variants)
	}
	for _, ambiguous := range []string{"", "T"} {
		if _, err := indexPlanVariants(sql, ambiguous, 0, targets); err == nil {
			t.Fatalf("accepted ambiguous selector %q", ambiguous)
		}
	}
}

func TestScanRelationshipRequiresUniqueSameTableSource(t *testing.T) {
	prefix := int64(1)
	indexes := []planReportAccessPath{
		{AccessPath: plancontract.AccessPath{ScanIndex: 4, BaseTable: "T", ScanTargetKind: "secondary_index"}},
		{AccessPath: plancontract.AccessPath{ScanIndex: 9, LeadingEqualityPrefix: &prefix, BaseTable: "T", ScanTargetKind: "table", ConditionsComplete: true, HasSeekCondition: true, SeekColumns: []string{"Id"}, KeyColumns: []string{"Id"}},
			SeekConditions: []planReportScanCondition{{ReferenceCandidates: []planReportReferenceCandidate{{Operator: "Scan", OperatorIndex: 4}}}}},
	}
	for _, name := range []string{"Scan", "Table Scan", "Index Scan"} {
		indexes[1].SeekConditions[0].ReferenceCandidates[0].Operator = name
		annotateScanRelationships("SELECT * FROM T", nil, indexes)
		if p := indexes[1]; p.RelationshipHint != "index_back_join_candidate" || p.SourceIndexScan == nil || *p.SourceIndexScan != 4 {
			t.Fatalf("%s back join: %+v", name, p)
		}
		indexes[1].SourceIndexScan = nil
		indexes[1].RelationshipHint = ""
	}
	candidate := &indexes[1].SeekConditions[0].ReferenceCandidates[0]
	candidate.Operator, candidate.OperatorIndex = "Create Batch", 2
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 2, DisplayName: "Create Batch", ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 4}}},
		{Index: 4, DisplayName: "Index Scan", Kind: spannerpb.PlanNode_RELATIONAL},
	}}
	annotateScanRelationships("SELECT * FROM T", plan, indexes)
	if p := indexes[1]; p.SourceIndexScan == nil || *p.SourceIndexScan != 4 {
		t.Fatalf("batch scan leaf: %+v", p)
	}
	indexes[1].SourceIndexScan = nil
	indexes[1].RelationshipHint = ""
	candidate.Operator, candidate.OperatorIndex = "Scan", 4
	prefix = 0
	annotateScanRelationships("SELECT * FROM T", nil, indexes)
	if indexes[1].RelationshipHint != "" {
		t.Fatalf("range-only key marked as a back join: %+v", indexes[1])
	}
	prefix = 1
	annotateScanRelationships("SELECT a.Id FROM T a JOIN T b ON a.Id=b.Id", nil, indexes)
	if p := indexes[1]; p.RelationshipHint != "self_join_input" || p.SourceIndexScan != nil {
		t.Fatalf("self join: %+v", p)
	}
	indexes[1].RelationshipHint = ""
	indexes[1].KeyColumns = []string{"Id", "Shard"}
	annotateScanRelationships("SELECT * FROM T", nil, indexes)
	if indexes[1].RelationshipHint != "" {
		t.Fatal("classified partial primary key")
	}
}

func TestIndexKeyRowsRetainSeekResidualAndUnknown(t *testing.T) {
	pos := int64(0)
	p := planReportAccessPath{AccessPath: plancontract.AccessPath{
		ScanIndex: 4, ScanTarget: "Idx", KeyColumns: []string{"A", "B"},
		SeekKeyPredicates: []plancontract.SeekKeyPredicate{
			{KeyPosition: &pos, Kind: "equality", Expression: "IS_NOT_DISTINCT_FROM($A, @a)"},
			{Kind: "unknown", Expression: "ISNOTNULL($outer)"},
		},
	}, ResidualConditions: []planReportScanCondition{
		{ScanCondition: plancontract.ScanCondition{Expression: "($A = @a)", Columns: []string{"A"}}},
		{ScanCondition: plancontract.ScanCondition{Expression: "($C > 0)", Columns: []string{"C"}}},
	}}
	var b strings.Builder
	writeIndexKeyRows(&b, "variant", p)
	for _, want := range []string{
		"| 4 | Idx | unknown | 0 A | equality IS_NOT_DISTINCT_FROM($A, @a) | ($A = @a) |",
		"| 4 | Idx | unknown | 1 B | - | - |",
		"| 4 | Idx | unknown | Unassigned to a declared key | unknown ISNOTNULL($outer) | ($C > 0) |",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in %s", want, b.String())
		}
	}
}
