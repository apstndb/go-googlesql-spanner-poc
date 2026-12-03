package main

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

func annotateScanRelationships(sql string, plan *spannerpb.QueryPlan, paths []planReportAccessPath) {
	if len(paths) < 2 {
		return
	}
	direct, repeated := scanRelationshipOccurrences(sql)
	lineage := newScanLineage(plan, paths)
	for i := range paths {
		path := &paths[i]
		if path.ScanTargetKind != "table" {
			continue
		}
		base := strings.ToLower(path.BaseTable)
		if repeated[base] {
			path.RelationshipHint = "self_join_input"
		}
		if lineage == nil {
			continue
		}
		source, ok := lineage.primaryKeySource(path)
		if !ok {
			continue
		}
		path.PhysicalSourceIndexScan = &source
		if direct[base] == 1 && !repeated[base] {
			path.RelationshipHint = "index_back_join_candidate"
			path.SourceIndexScan = &source
		}
	}
}

// Identify repeated table leaves in the same SELECT block. If the same name
// also occurs in another block, the SQL alone cannot assign the scans to blocks.
func scanRelationshipOccurrences(sql string) (direct map[string]int, repeated map[string]bool) {
	statements, err := memefish.ParseStatements("", sql)
	if err != nil || len(statements) != 1 {
		return nil, nil
	}
	stmt, ok := statements[0].(*ast.QueryStatement)
	if !ok {
		return nil, nil
	}

	counts := map[string]int{}
	shadowed := map[string]bool{}
	selects := map[*ast.Select]map[string]int{}
	ast.Inspect(stmt, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.With:
			for _, cte := range n.CTEs {
				shadowed[strings.ToLower(cte.Name.Name)] = true
			}
		case *ast.TableName:
			counts[strings.ToLower(n.Table.Name)]++
		case *ast.PathTableExpr:
			if len(n.Path.Idents) == 2 {
				name := n.Path.Idents[0].Name + "." + n.Path.Idents[1].Name
				counts[strings.ToLower(name)]++
			}
		case *ast.Select:
			if n.From == nil {
				break
			}
			tables, err := comparisonTables(n.From.Source)
			if err != nil {
				break
			}
			block := map[string]int{}
			for _, table := range tables {
				block[strings.ToLower(table.name)]++
			}
			selects[n] = block
		}
		return true
	})
	repeated = map[string]bool{}
	for _, block := range selects {
		for name, count := range block {
			if count > 1 && count == counts[name] && !shadowed[name] {
				repeated[name] = true
			}
		}
	}
	query := stmt.Query
	for {
		switch q := query.(type) {
		case *ast.Query:
			if q.With != nil || len(q.PipeOperators) != 0 {
				return nil, repeated
			}
			query = q.Query
		case *ast.SubQuery:
			query = q.Query
		case *ast.Select:
			direct = selects[q]
			for name, count := range direct {
				if count != counts[name] || shadowed[name] {
					delete(direct, name)
				}
			}
			return direct, repeated
		default:
			return nil, repeated
		}
	}
}

type scanLineage struct {
	nodes   map[int32]*spannerpb.PlanNode
	parents map[int32][]*spannerpb.PlanNode
	scans   map[int32]*planReportAccessPath
	// producers maps a slot name to every relational node that declares it
	// through a child link variable.
	producers map[string][]int32
}

func newScanLineage(plan *spannerpb.QueryPlan, paths []planReportAccessPath) *scanLineage {
	l := &scanLineage{
		nodes:     make(map[int32]*spannerpb.PlanNode, len(plan.GetPlanNodes())),
		parents:   make(map[int32][]*spannerpb.PlanNode),
		scans:     make(map[int32]*planReportAccessPath, len(paths)),
		producers: make(map[string][]int32),
	}
	for _, node := range plan.GetPlanNodes() {
		if node == nil || node.GetIndex() < 0 || l.nodes[node.GetIndex()] != nil {
			return nil
		}
		l.nodes[node.GetIndex()] = node
	}
	for _, node := range plan.GetPlanNodes() {
		if node.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		for _, link := range node.GetChildLinks() {
			if link.GetVariable() != "" {
				l.producers[link.GetVariable()] = append(l.producers[link.GetVariable()], node.GetIndex())
			}
			if child := l.nodes[link.GetChildIndex()]; child.GetKind() == spannerpb.PlanNode_RELATIONAL {
				l.parents[child.GetIndex()] = append(l.parents[child.GetIndex()], node)
			}
		}
	}
	for i := range paths {
		l.scans[paths[i].ScanIndex] = &paths[i]
	}
	return l
}

func (l *scanLineage) primaryKeySource(path *planReportAccessPath) (int32, bool) {
	if path.BaseTable == "" || !path.ConditionsComplete || !path.HasSeekCondition || len(path.KeyColumns) == 0 ||
		path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != int64(len(path.KeyColumns)) {
		return 0, false
	}
	target := l.nodes[path.ScanIndex]
	input := l.applyInput(target, false)
	if input == nil {
		return 0, false
	}
	// The supported routes follow one input chain. Keep the scan identity as
	// part of the proof if future routes can choose between producers.
	var source int32
	seenKeys := map[int64]bool{}
	for _, predicate := range path.SeekKeyPredicates {
		if predicate.Kind != plancontract.SeekKeyPredicateEquality || predicate.KeyPosition == nil {
			continue
		}
		pos := *predicate.KeyPosition
		if pos < 0 || pos >= int64(len(path.KeyColumns)) {
			return 0, false
		}
		column := path.KeyColumns[pos]
		operand := l.seekOperand(target, l.nodes[predicate.Index], column)
		got, key := l.traceOutput(input, operand)
		if got == nil || got.ScanTargetKind != "secondary_index" || !strings.EqualFold(got.BaseTable, path.BaseTable) ||
			!strings.EqualFold(key, column) || (len(seenKeys) != 0 && source != got.ScanIndex) {
			return 0, false
		}
		source = got.ScanIndex
		seenKeys[pos] = true
	}
	return source, len(seenKeys) == len(path.KeyColumns)
}

// The normalized equality points at the exact binary Function. Only its
// direct, scan-unbound Reference argument can carry a pass-through PK slot.
func (l *scanLineage) seekOperand(scan, predicate *spannerpb.PlanNode, column string) string {
	links := predicate.GetChildLinks()
	if len(links) != 2 {
		return ""
	}
	for i, link := range links {
		local := scalarSlotReference(l.nodes[link.GetChildIndex()])
		if local == "" {
			continue
		}
		binding, unique := outputSlot(scan, local)
		if !unique || binding == nil || binding.GetType() != "" || !strings.EqualFold(column, scalarColumn(l.nodes[binding.GetChildIndex()])) {
			continue
		}
		operand := scalarSlotReference(l.nodes[links[1-i].GetChildIndex()])
		other, unique := outputSlot(scan, operand)
		if unique && other == nil {
			return operand
		}
	}
	return ""
}

// applyInput finds the nearest eligible Apply whose Map branch contains use.
// For a batch scan, the enclosing Distributed Cross Apply owns the batch;
// the local Cross Apply inside its Map consumes the batch rows.
func (l *scanLineage) applyInput(use *spannerpb.PlanNode, distributedOnly bool) *spannerpb.PlanNode {
	seen := map[int32]bool{}
	for use != nil && !seen[use.GetIndex()] {
		seen[use.GetIndex()] = true
		parents := l.parents[use.GetIndex()]
		if len(parents) != 1 {
			break
		}
		parent := parents[0]
		switch parent.GetDisplayName() {
		case "Cross Apply", "Distributed Cross Apply":
			in, mapped := l.relationalInputs(parent)
			if in == nil || mapped == nil {
				return nil
			}
			if mapped == use && (!distributedOnly || parent.GetDisplayName() == "Distributed Cross Apply") {
				return in
			}
		default:
			if !lineagePassThrough(parent) {
				return nil
			}
			in, mapped := l.relationalInputs(parent)
			if in != use || mapped != nil {
				return nil
			}
		}
		use = parent
	}
	return nil
}

// traceOutput follows one selected output through known pass-through links.
// BatchScan's scalar column is a slot name within its own Apply's Create Batch.
func (l *scanLineage) traceOutput(node *spannerpb.PlanNode, slot string) (*planReportAccessPath, string) {
	type output struct {
		index int32
		slot  string
	}
	seen := map[output]bool{}
	for node != nil && slot != "" {
		key := output{node.GetIndex(), slot}
		if seen[key] {
			break
		}
		seen[key] = true
		link, unique := outputSlot(node, slot)
		if !unique {
			break
		}
		if scan := l.scans[node.GetIndex()]; scan != nil {
			if link == nil || link.GetType() != "" {
				break
			}
			column := scalarColumn(l.nodes[link.GetChildIndex()])
			if column == "" || scan.ScanTargetKind != "batch" {
				return scan, column
			}
			batch, ok := strings.CutPrefix(scan.ScanTarget, "$")
			if !ok || batch == "" {
				break
			}
			node = l.applyInput(node, true)
			if node.GetDisplayName() != "Create Batch" {
				break
			}
			slot = batch + ".Batch." + column
			continue
		}
		input, mapped := l.relationalInputs(node)
		switch node.GetDisplayName() {
		case "Cross Apply", "Distributed Cross Apply":
			// An inner apply emits its input row extended by its Map row.
			// A slot it does not declare passes through unchanged; a Batch or
			// Map output renames one bare slot. Either way the slot is followed
			// into the one side that contains its only producer.
			if input == nil || mapped == nil {
				return nil, ""
			}
			if link != nil {
				if link.GetType() != "Batch" && link.GetType() != "Map" {
					return nil, ""
				}
				slot = scalarSlotReference(l.nodes[link.GetChildIndex()])
			}
			node = l.producerSide(slot, node, input, mapped)
			continue
		case "Create Batch", "DataBlockToRow", "DataBlockToRowAdapter":
			// Both batch conversions declare the slots they publish.
			if link == nil || link.GetType() != "" || mapped != nil {
				return nil, ""
			}
		default:
			if !lineagePassThrough(node) || mapped != nil || (link != nil && link.GetType() != "") {
				return nil, ""
			}
		}
		if link != nil {
			slot = scalarSlotReference(l.nodes[link.GetChildIndex()])
		}
		node = input
	}
	return nil, ""
}

// producerSide returns input or mapped when the only producer of slot lies
// in exactly that subtree, following unique relational parents upward. A
// branch root shared with another parent, or linked twice by the apply, would
// make the producer reachable from both sides, so it fails closed.
func (l *scanLineage) producerSide(slot string, apply, input, mapped *spannerpb.PlanNode) *spannerpb.PlanNode {
	producers := l.producers[slot]
	if len(producers) != 1 {
		return nil
	}
	seen := map[int32]bool{}
	for node := l.nodes[producers[0]]; node != nil && !seen[node.GetIndex()]; {
		seen[node.GetIndex()] = true
		parents := l.parents[node.GetIndex()]
		if len(parents) != 1 {
			return nil
		}
		if node == input || node == mapped {
			if input == mapped || parents[0] != apply {
				return nil
			}
			return node
		}
		node = parents[0]
	}
	return nil
}

// The relevant wrappers preserve their single input's row columns. Avoid
// crossing e.g. a set, aggregate or an unrecognized multi-input operator.
func lineagePassThrough(node *spannerpb.PlanNode) bool {
	switch node.GetDisplayName() {
	case "DataBlockToRow", "DataBlockToRowAdapter", "Distributed Union", "Filter", "Filter Scan",
		"KeyRangeAccumulator", "Limit", "RowToDataBlock", "Serialize Result", "Sort":
		return true
	default:
		return false
	}
}

// The observed Apply layout has one untyped Input and one Map relation.
// Other links may carry scalars, but malformed or extra relations are opaque.
func (l *scanLineage) relationalInputs(node *spannerpb.PlanNode) (input, mapped *spannerpb.PlanNode) {
	for _, link := range node.GetChildLinks() {
		child := l.nodes[link.GetChildIndex()]
		switch child.GetKind() {
		case spannerpb.PlanNode_SCALAR:
		case spannerpb.PlanNode_RELATIONAL:
			switch {
			case link.GetVariable() != "":
				return nil, nil
			case link.GetType() == "" && input == nil:
				input = child
			case link.GetType() == "Map" && mapped == nil:
				mapped = child
			default:
				return nil, nil
			}
		default:
			return nil, nil
		}
	}
	return input, mapped
}

func outputSlot(node *spannerpb.PlanNode, slot string) (*spannerpb.PlanNode_ChildLink, bool) {
	var output *spannerpb.PlanNode_ChildLink
	if slot != "" {
		for _, link := range node.GetChildLinks() {
			if link.GetVariable() != slot {
				continue
			}
			if output != nil {
				return nil, false
			}
			output = link
		}
	}
	return output, true
}

func scalarSlotReference(node *spannerpb.PlanNode) string {
	slot, ok := strings.CutPrefix(scalarColumn(node), "$")
	if !ok {
		return ""
	}
	return slot
}

func scalarColumn(node *spannerpb.PlanNode) string {
	if node.GetKind() != spannerpb.PlanNode_SCALAR || node.GetDisplayName() != "Reference" ||
		len(node.GetChildLinks()) != 0 || len(node.GetShortRepresentation().GetSubqueries()) != 0 {
		return ""
	}
	return node.GetShortRepresentation().GetDescription()
}
