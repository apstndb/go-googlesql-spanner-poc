package main

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// Restrict inference to direct table occurrences in a single SELECT scope.
// A logical self join can itself contain a physical index back join.
func annotateScanRelationships(sql string, plan *spannerpb.QueryPlan, paths []planReportAccessPath) {
	if len(paths) < 2 {
		return
	}
	statements, err := memefish.ParseStatements("", sql)
	if err != nil || len(statements) != 1 {
		return
	}
	var from *ast.From
	count := 0
	ast.Inspect(statements[0], func(n ast.Node) bool {
		if _, ok := n.(*ast.With); ok {
			count += 2
			return false
		}
		if f, ok := n.(*ast.From); ok {
			from = f
			count++
		}
		return count < 2
	})
	if count != 1 {
		return
	}
	tables, err := comparisonTables(from.Source)
	if err != nil {
		return
	}
	occurrences := map[string]int{}
	for _, t := range tables {
		occurrences[strings.ToLower(t.name)]++
	}
	nodes := map[int32]*spannerpb.PlanNode{}
	for _, n := range plan.GetPlanNodes() {
		nodes[n.GetIndex()] = n
	}
	scanIDs := make(map[int32]bool, len(paths))
	for _, path := range paths {
		scanIDs[path.ScanIndex] = true
	}
	for i := range paths {
		p := &paths[i]
		if p.ScanTargetKind != "table" {
			continue
		}
		switch occurrences[strings.ToLower(p.BaseTable)] {
		case 0:
			continue
		case 1:
		default:
			p.RelationshipHint = "self_join_input"
			continue
		}
		if !p.HasSeekCondition || len(p.KeyColumns) == 0 || !p.ConditionsComplete {
			continue
		}
		if p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != int64(len(p.KeyColumns)) {
			continue
		}
		sources := map[int32]bool{}
		for _, cond := range p.SeekConditions {
			for _, ref := range cond.ReferenceCandidates {
				if scanIDs[ref.OperatorIndex] {
					sources[ref.OperatorIndex] = true
					continue
				}
				switch ref.Operator {
				case "Create Batch":
					for id := range relationalScanLeaves(ref.OperatorIndex, nodes, scanIDs) {
						sources[id] = true
					}
				case "DataBlockToRow":
					// A batch scan's target names the batch whose output slots
					// Create Batch defines, e.g. $v2 and v2.Batch.Id.
					for leaf := range relationalScanLeaves(ref.OperatorIndex, nodes, scanIDs) {
						for _, batch := range paths {
							if batch.ScanIndex != leaf || batch.ScanTargetKind != "batch" || !strings.HasPrefix(batch.ScanTarget, "$") {
								continue
							}
							prefix := strings.TrimPrefix(batch.ScanTarget, "$") + ".Batch."
							for _, producer := range nodes {
								if producer.GetDisplayName() != "Create Batch" {
									continue
								}
								for _, link := range producer.GetChildLinks() {
									if strings.HasPrefix(link.GetVariable(), prefix) {
										for id := range relationalScanLeaves(producer.GetIndex(), nodes, scanIDs) {
											sources[id] = true
										}
										break
									}
								}
							}
						}
					}
				}
			}
		}
		if len(sources) != 1 {
			continue
		}
		for _, src := range paths {
			if sources[src.ScanIndex] && src.ScanTargetKind == "secondary_index" && strings.EqualFold(src.BaseTable, p.BaseTable) {
				id := src.ScanIndex
				p.SourceIndexScan = &id
				p.RelationshipHint = "index_back_join_candidate"
			}
		}
	}
}

func relationalScanLeaves(root int32, nodes map[int32]*spannerpb.PlanNode, scanIDs map[int32]bool) map[int32]bool {
	leaves, seen := map[int32]bool{}, map[int32]bool{}
	pending := []int32{root}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		node := nodes[id]
		if scanIDs[id] {
			leaves[id] = true
			continue
		}
		for _, link := range node.GetChildLinks() {
			if scanIDs[link.GetChildIndex()] || nodes[link.GetChildIndex()].GetKind() == spannerpb.PlanNode_RELATIONAL {
				pending = append(pending, link.GetChildIndex())
			}
		}
	}
	return leaves
}
