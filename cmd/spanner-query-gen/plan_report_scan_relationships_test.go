package main

import (
	"os"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

var scanRelationshipTargets = []plancontract.ScanTarget{
	{Name: "Records", Kind: "table", BaseTable: "Records", KeyColumns: []string{"Tenant", "Id"}},
	{Name: "RecordsByTag", Kind: "secondary_index", BaseTable: "Records", KeyColumns: []string{"Tag"}},
	{Name: "Owners", Kind: "table", BaseTable: "Owners", KeyColumns: []string{"Tenant", "Id"}},
}

func TestPlanReportPrimaryKeySource(t *testing.T) {
	// Spanner Omni 2026.r6, optimizer 9, using scanRelationshipDDL and the
	// Direct query in TestIntegrationPlanReportScanRelationshipsOnOmni.
	data, err := os.ReadFile("testdata/plan_fixtures/omni_index_back_join_r6.json")
	if err != nil {
		t.Fatal(err)
	}
	baseline := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal(data, baseline); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func([]*spannerpb.PlanNode)
		want bool
	}{
		{"composite batch", nil, true},
		{"explicit scan names", func(nodes []*spannerpb.PlanNode) {
			nodes[6].DisplayName = "Index Scan"
			nodes[31].DisplayName = "Table Scan"
		}, true},
		{"missing slot", func(nodes []*spannerpb.PlanNode) {
			nodes[2].ChildLinks = slices.Delete(nodes[2].ChildLinks, 1, 2)
		}, false},
		{"duplicate slot", func(nodes []*spannerpb.PlanNode) {
			links := nodes[2].ChildLinks
			nodes[2].ChildLinks = append(links, links[1])
		}, false},
		{"different batch", func(nodes []*spannerpb.PlanNode) {
			nodes[24].Metadata.Fields["scan_target"] = structpb.NewStringValue("$v99")
		}, false},
		{"unpublished adapter slot", func(nodes []*spannerpb.PlanNode) {
			nodes[41].ShortRepresentation.Description = "$batched_Records_key_Id"
			nodes[39].ShortRepresentation.Description = "($Records_key_Id' = $batched_Records_key_Id)"
			nodes[35].ShortRepresentation.Description = "(($Records_key_Tenant' = $batched_Records_key_Tenant') AND ($Records_key_Id' = $batched_Records_key_Id))"
			nodes[42].ShortRepresentation.Description = nodes[35].ShortRepresentation.Description
		}, false},
		{"slot renamed to other key", func(nodes []*spannerpb.PlanNode) {
			nodes[25].ShortRepresentation.Description = "Records_key_Tenant"
		}, false},
		{"opaque producer", func(nodes []*spannerpb.PlanNode) {
			nodes[18].DisplayName = "Function"
		}, false},
		{"dangling output", func(nodes []*spannerpb.PlanNode) {
			nodes[2].ChildLinks[1].ChildIndex = 999
		}, false},
		{"same columns from unrelated scan", func(nodes []*spannerpb.PlanNode) {
			nodes[6].Metadata.Fields["scan_target"] = structpb.NewStringValue("Owners")
			nodes[6].Metadata.Fields["scan_type"] = structpb.NewStringValue("TableScan")
		}, false},
		{"constant key component", func(nodes []*spannerpb.PlanNode) {
			nodes[41].DisplayName = "Constant"
			nodes[41].ShortRepresentation.Description = "1"
			nodes[39].ShortRepresentation.Description = "($Records_key_Id' = 1)"
			nodes[35].ShortRepresentation.Description = "(($Records_key_Tenant' = $batched_Records_key_Tenant') AND ($Records_key_Id' = 1))"
			nodes[42].ShortRepresentation.Description = nodes[35].ShortRepresentation.Description
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := proto.CloneOf(baseline)
			if tc.edit != nil {
				tc.edit(plan.PlanNodes)
			}
			paths := planReportAccessPaths(plan, scanRelationshipTargets)
			annotateScanRelationships("SELECT Payload FROM Records@{FORCE_INDEX=RecordsByTag} WHERE Tag=@tag", plan, paths)
			i := slices.IndexFunc(paths, func(p planReportAccessPath) bool { return p.ScanIndex == 31 })
			if i < 0 {
				t.Fatal("base scan missing")
			}
			p := paths[i]
			if p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != 2 {
				t.Fatalf("fixture must retain its complete primary-key equality seek: %+v", p)
			}
			if !tc.want {
				if p.PhysicalSourceIndexScan != nil || p.SourceIndexScan != nil || p.RelationshipHint != "" {
					t.Fatalf("unproven relationship published for scan %d", p.ScanIndex)
				}
				return
			}
			if p.RelationshipHint != "index_back_join_candidate" || p.PhysicalSourceIndexScan == nil || *p.PhysicalSourceIndexScan != 6 ||
				p.SourceIndexScan == nil || *p.SourceIndexScan != 6 {
				t.Fatalf("scan relationship = %+v", p)
			}
		})
	}
}

func TestPlanReportSelfJoinScope(t *testing.T) {
	const self = "SELECT a.Id FROM Records a JOIN Records b ON a.Id=b.Id"
	for _, tc := range []struct {
		sql      string
		direct   int
		repeated bool
	}{
		{"SELECT Id FROM Records ORDER BY Id LIMIT 10", 1, false},
		{"SELECT r.Id FROM Records r JOIN Owners o ON r.Id=o.Id", 1, false},
		{self, 2, true},
		{"SELECT Id FROM (" + self + ") d", 0, true},
		{"WITH d AS (" + self + ") SELECT Id FROM d", 0, true},
		{"SELECT Id FROM Records UNION ALL SELECT Id FROM Records", 0, false},
		{self + " UNION ALL SELECT Id FROM Records", 0, false},
		{"WITH Records AS (SELECT Id FROM Owners) " + self, 0, false},
		{"UPDATE Owners SET Tenant=(SELECT MAX(Id) FROM (" + self + ")) WHERE TRUE", 0, false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			direct, repeated := scanRelationshipOccurrences(tc.sql)
			if direct["records"] != tc.direct || repeated["records"] != tc.repeated {
				t.Fatalf("occurrences = %v, %v, want direct = %d and repeated = %v", direct, repeated, tc.direct, tc.repeated)
			}
		})
	}
}
