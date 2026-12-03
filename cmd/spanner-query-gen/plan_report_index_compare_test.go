package main

import (
	"strings"
	"testing"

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
