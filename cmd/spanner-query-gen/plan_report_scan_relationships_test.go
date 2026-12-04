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

func loadPlanReportPrimaryKeyFixture(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	// Spanner Omni 2026.r6, optimizer 9, using scanRelationshipDDL and the
	// Direct query in TestIntegrationPlanReportScanRelationshipsOnOmni.
	data, err := os.ReadFile("testdata/scan_relationships/omni_index_back_join_r6.json")
	if err != nil {
		t.Fatal(err)
	}
	baseline := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal(data, baseline); err != nil {
		t.Fatal(err)
	}
	return baseline
}

func planReportPrimaryKeyFixturePath(t *testing.T, plan *spannerpb.QueryPlan, targets []plancontract.ScanTarget) planReportAccessPath {
	t.Helper()
	paths := planReportAccessPaths(plan, targets)
	annotateScanRelationships("SELECT Payload FROM Records@{FORCE_INDEX=RecordsByTag} WHERE Tag=@tag", plan, paths, targets)
	i := slices.IndexFunc(paths, func(p planReportAccessPath) bool { return p.ScanIndex == 31 })
	if i < 0 {
		t.Fatal("base scan missing")
	}
	return paths[i]
}

func TestPlanReportPrimaryKeySource(t *testing.T) {
	baseline := loadPlanReportPrimaryKeyFixture(t)
	targets := append(slices.Clone(scanRelationshipTargets), plancontract.ScanTarget{
		Name: "OwnersByTag", Kind: "secondary_index", BaseTable: "Owners", KeyColumns: []string{"Tag"},
	})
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
		{"batch without distributed owner", func(nodes []*spannerpb.PlanNode) {
			nodes[1].DisplayName = "Cross Apply"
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
		{"opaque relational wrapper", func(nodes []*spannerpb.PlanNode) {
			nodes[3].DisplayName = "Aggregate"
		}, false},
		{"dangling output", func(nodes []*spannerpb.PlanNode) {
			nodes[2].ChildLinks[1].ChildIndex = 999
		}, false},
		{"same columns from unrelated scan", func(nodes []*spannerpb.PlanNode) {
			nodes[6].Metadata.Fields["scan_target"] = structpb.NewStringValue("Owners")
			nodes[6].Metadata.Fields["scan_type"] = structpb.NewStringValue("TableScan")
		}, false},
		{"same columns from unrelated index", func(nodes []*spannerpb.PlanNode) {
			nodes[6].Metadata.Fields["scan_target"] = structpb.NewStringValue("OwnersByTag")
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
			p := planReportPrimaryKeyFixturePath(t, plan, targets)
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

func TestPlanReportPrimaryKeySourceRejectsMixedInput(t *testing.T) {
	plan := loadPlanReportPrimaryKeyFixture(t)
	nodes := plan.PlanNodes
	// Model separate index occurrences that supply one key column each.
	// The outer Create Batch still has outputs for both, but the two inputs
	// under it do not form a single pass-through producer chain.
	secondIndex := proto.CloneOf(nodes[6])
	secondIndex.Index = int32(len(nodes))
	secondIndex.ChildLinks = slices.Delete(secondIndex.ChildLinks, 2, 3)
	nodes[6].ChildLinks = slices.Delete(nodes[6].ChildLinks, 1, 2)
	plan.PlanNodes = append(nodes, secondIndex)
	nodes[3].DisplayName = "Cross Apply"
	nodes[3].ChildLinks = append(nodes[3].ChildLinks,
		&spannerpb.PlanNode_ChildLink{ChildIndex: secondIndex.Index, Type: "Map"},
		&spannerpb.PlanNode_ChildLink{ChildIndex: 19, Type: "Map", Variable: "Records_key_Tenant"},
	)
	path := planReportPrimaryKeyFixturePath(t, plan, scanRelationshipTargets)
	if path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != 2 {
		t.Fatalf("fixture must retain both key equalities: %+v", path)
	}
	if path.PhysicalSourceIndexScan != nil || path.SourceIndexScan != nil || path.RelationshipHint != "" {
		t.Fatalf("mixed sources published for scan %d", path.ScanIndex)
	}
}

func TestPlanReportPrimaryKeySourceRequiresCompleteEqualitySeek(t *testing.T) {
	baseline := loadPlanReportPrimaryKeyFixture(t)
	for _, tc := range []struct {
		name       string
		edit       func(*spannerpb.QueryPlan)
		wantPrefix int64 // -1 represents an unclassified prefix.
	}{
		{"partial key", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[31].ChildLinks[3].ChildIndex = 36
		}, 1},
		{"range only", func(plan *spannerpb.QueryPlan) {
			nodes := plan.PlanNodes
			nodes[31].ChildLinks[3].ChildIndex = 36
			nodes[36].ShortRepresentation.Description = "($Records_key_Tenant' > $batched_Records_key_Tenant')"
		}, 0},
		{"unclassified additional conjunct", func(plan *spannerpb.QueryPlan) {
			nodes := plan.PlanNodes
			guard := proto.CloneOf(nodes[38])
			guard.Index = int32(len(nodes))
			guard.ShortRepresentation.Description = "$unresolved_guard"
			plan.PlanNodes = append(nodes, guard)
			nodes[31].ChildLinks = append(nodes[31].ChildLinks,
				&spannerpb.PlanNode_ChildLink{ChildIndex: guard.Index, Type: "Seek Condition"})
		}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := proto.CloneOf(baseline)
			tc.edit(plan)
			path := planReportPrimaryKeyFixturePath(t, plan, scanRelationshipTargets)
			gotPrefix := int64(-1)
			if path.LeadingEqualityPrefix != nil {
				gotPrefix = *path.LeadingEqualityPrefix
			}
			if gotPrefix != tc.wantPrefix {
				t.Fatalf("fixture prefix = %d, want %d", gotPrefix, tc.wantPrefix)
			}
			if path.PhysicalSourceIndexScan != nil || path.SourceIndexScan != nil || path.RelationshipHint != "" {
				t.Fatalf("unproven relationship published for scan %d", path.ScanIndex)
			}
		})
	}
}

func TestPlanReportSelfJoinScope(t *testing.T) {
	const self = "SELECT a.Id FROM Records a JOIN Records b ON a.Id=b.Id"
	visible := map[string]bool{"records": true, "owners": true}
	for _, tc := range []struct {
		sql              string
		single, repeated bool
	}{
		{"SELECT Id FROM Records ORDER BY Id LIMIT 10", true, false},
		{"SELECT r.Id FROM Records r JOIN Owners o ON r.Id=o.Id", true, false},
		{self, false, true},
		// One reference in any block is the only owner of its scans.
		{"SELECT Id FROM (SELECT Id FROM Records WHERE Id>0) d", true, false},
		{"SELECT Id FROM Owners WHERE Id IN (SELECT Id FROM Records)", true, false},
		{"SELECT (SELECT MAX(Id) FROM Records) AS m", true, false},
		{"SELECT Id FROM Owners o WHERE EXISTS (SELECT 1 FROM Records r WHERE r.Id=o.Id)", true, false},
		{"SELECT Id FROM (" + self + ") d", false, true},
		{"WITH d AS (" + self + ") SELECT Id FROM d", false, true},
		// Two references in different blocks: a semi-join looks like a back join.
		{"SELECT Id FROM Records WHERE Id = (SELECT MAX(Id) FROM Records)", false, false},
		{"SELECT Id FROM Records WHERE Id IN (SELECT Id FROM Records)", false, false},
		{"SELECT Id FROM Records UNION ALL SELECT Id FROM Records", false, false},
		{self + " UNION ALL SELECT Id FROM Records", false, false},
		// A CTE can be referenced more than once.
		{"WITH d AS (SELECT Id FROM Records) SELECT Id FROM d", false, false},
		{"WITH Records AS (SELECT Id FROM Owners) " + self, false, false},
		{"FROM Records |> WHERE Id > 0", false, false},
		// A view, an unscanned table, a TVF or a graph can hide references.
		{"SELECT r.Id FROM Records r JOIN RecordsView v ON r.Id=v.Id", false, false},
		{"SELECT a.Id FROM Records a JOIN Records b ON a.Id=b.Id JOIN RecordsView v ON a.Id=v.Id", false, false},
		{"SELECT Id FROM Records CROSS JOIN ML.PREDICT(MODEL M, (SELECT 1 AS x))", false, false},
		{"SELECT Id FROM Records, GRAPH_TABLE(G MATCH (n) RETURN n.Id AS gid)", false, false},
		{"UPDATE Owners SET Tenant=(SELECT MAX(Id) FROM (" + self + ")) WHERE TRUE", false, false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			counts, repeated := scanRelationshipOccurrences(tc.sql, visible)
			if (counts["records"] == 1) != tc.single || repeated["records"] != tc.repeated {
				t.Fatalf("occurrences = %v, %v, want single = %v and repeated = %v", counts, repeated, tc.single, tc.repeated)
			}
		})
	}
}
