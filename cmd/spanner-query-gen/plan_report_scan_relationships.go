package main

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// annotateScanRelationships adds logical hints and physical lineage to the
// access paths. declared holds the scan targets of the target's own catalog:
// its DDL tables resolve table references even when the optimizer removed
// their scans, for example by join elimination over a foreign key.
func annotateScanRelationships(sql string, plan *spannerpb.QueryPlan, paths []planReportAccessPath, declared []plancontract.ScanTarget) {
	if len(paths) == 0 {
		return
	}
	visible := map[string]bool{}
	for _, path := range paths {
		if path.BaseTable != "" {
			visible[strings.ToLower(path.BaseTable)] = true
		}
	}
	for _, target := range declared {
		name := strings.ToLower(target.Name)
		// Builtin system tables are views over metadata, not DDL tables.
		if target.Kind != "table" || name == "" ||
			strings.HasPrefix(name, "information_schema.") || strings.HasPrefix(name, "spanner_sys.") {
			continue
		}
		visible[name] = true
	}
	counts, repeated := scanRelationshipOccurrences(sql, visible)
	lineage := newScanLineage(plan, paths)
	for i := range paths {
		path := &paths[i]
		if path.ScanTargetKind != "table" {
			continue
		}
		base := strings.ToLower(path.BaseTable)
		count := counts[base]
		if count > 0 {
			path.LogicalTableReferenceCount = &count
		}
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
		if count == 1 {
			path.RelationshipHint = "index_back_join_candidate"
			path.SourceIndexScan = &source
		}
	}
}

// scanRelationshipOccurrences counts logical table references in a query.
// counts holds statement-wide references when the SQL exposes its table
// occurrences. One reference lets us attribute a proven physical lookup to
// that reference. With several, the same PLAN shape can feed a lookup from
// another reference's index scan. repeated identifies tables whose references
// all sit in one SELECT block's FROM clause.
//
// A visible table has a base-table scan in the PLAN or is a DDL table of the
// target's catalog. Views, synonyms, TVFs, GRAPH_TABLE and other sources that
// can hide references suppress counts and logical hints. A two-part path is a
// schema-qualified table only when its first part names no range variable or
// alias in the statement; otherwise it can be a correlated array path such as
// s.Arr that happens to spell a declared table.
// WITH and pipe syntax can also hide references through reuse, so report no
// statement-wide count for those forms.
func scanRelationshipOccurrences(sql string, visible map[string]bool) (counts map[string]int, repeated map[string]bool) {
	statements, err := memefish.ParseStatements("", sql)
	if err != nil || len(statements) != 1 {
		return nil, nil
	}
	stmt, ok := statements[0].(*ast.QueryStatement)
	if !ok {
		return nil, nil
	}

	counts = map[string]int{}
	shadowed := map[string]bool{}
	selects := map[*ast.Select]map[string]int{}
	opaque, nested := false, false
	reference := func(name string) { counts[strings.ToLower(name)]++ }
	// Range variables: table names, implicit path tail names, CTE names and
	// FROM aliases anywhere in the statement. Scopes are not resolved, so a
	// qualifier that names one in any scope fails closed, even when the name is
	// not visible at the path. Select-list aliases cannot qualify a FROM path.
	ranges := map[string]bool{}
	selectAliases := map[*ast.AsAlias]bool{}
	var qualifiers []string
	ast.Inspect(stmt, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.With:
			nested = true
			for _, cte := range n.CTEs {
				shadowed[strings.ToLower(cte.Name.Name)] = true
				ranges[strings.ToLower(cte.Name.Name)] = true
			}
		case *ast.Query:
			if len(n.PipeOperators) != 0 {
				nested = true
			}
		case *ast.TVFCallExpr, *ast.GraphTableExpr:
			opaque = true
		case *ast.Alias:
			selectAliases[n.As] = true
		case *ast.AsAlias:
			if !selectAliases[n] {
				ranges[strings.ToLower(n.Alias.Name)] = true
			}
		case *ast.TableName:
			reference(n.Table.Name)
			ranges[strings.ToLower(n.Table.Name)] = true
		case *ast.PathTableExpr:
			ids := n.Path.Idents
			// Without AS, a path's last part is its implicit range variable
			// (FROM app.Records, Records.Arr). WITH OFFSET applies only to
			// arrays, and its default name is offset.
			if n.As == nil {
				ranges[strings.ToLower(ids[len(ids)-1].Name)] = true
			}
			if n.WithOffset != nil {
				opaque = true
				if n.WithOffset.As == nil {
					ranges["offset"] = true
				}
			}
			if len(ids) == 2 {
				reference(ids[0].Name + "." + ids[1].Name)
				qualifiers = append(qualifiers, strings.ToLower(ids[0].Name))
			} else {
				opaque = true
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
	for name := range counts {
		if !visible[name] && !shadowed[name] {
			opaque = true
		}
	}
	for _, qualifier := range qualifiers {
		if ranges[qualifier] {
			opaque = true
		}
	}
	if opaque {
		return nil, nil
	}
	repeated = map[string]bool{}
	for _, block := range selects {
		for name, count := range block {
			if count > 1 && count == counts[name] && !shadowed[name] {
				repeated[name] = true
			}
		}
	}
	if nested {
		return nil, repeated
	}
	return counts, repeated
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
	traced := false
	seenKeys := map[int64]bool{}
	type invariantKey struct {
		column, operator string
		value            *spannerpb.PlanNode
	}
	var invariants []invariantKey
	for _, predicate := range path.SeekKeyPredicates {
		if predicate.Kind != plancontract.SeekKeyPredicateEquality || predicate.KeyPosition == nil {
			continue
		}
		pos := *predicate.KeyPosition
		if pos < 0 || pos >= int64(len(path.KeyColumns)) {
			return 0, false
		}
		column := path.KeyColumns[pos]
		seenKeys[pos] = true
		// A key bound to a parameter or literal does not come from the apply
		// input. It is accepted below only if the source index scan binds the
		// same key column to the same value.
		if value := l.seekInvariant(target, l.nodes[predicate.Index], column); value != nil {
			invariants = append(invariants, invariantKey{column, predicate.Operator, value})
			continue
		}
		operand := l.seekOperand(target, l.nodes[predicate.Index], column)
		got, key := l.traceOutput(input, operand)
		if got == nil || got.ScanTargetKind != "secondary_index" || !strings.EqualFold(got.BaseTable, path.BaseTable) ||
			!strings.EqualFold(key, column) || (traced && source != got.ScanIndex) {
			return 0, false
		}
		source = got.ScanIndex
		traced = true
	}
	if !traced || len(seenKeys) != len(path.KeyColumns) {
		return 0, false
	}
	for _, key := range invariants {
		if !l.indexBindsInvariant(l.scans[source], key.column, key.operator, key.value) {
			return 0, false
		}
	}
	return source, true
}

// indexBindsInvariant reports whether the source index scan has a complete
// equality seek on column with the same operator and the same parameter or
// literal. Every row the index returns then carries that value, so the
// lookup's invariant binding equals the index row's own key component.
func (l *scanLineage) indexBindsInvariant(index *planReportAccessPath, column, operator string, value *spannerpb.PlanNode) bool {
	if index == nil || !index.ConditionsComplete || !index.HasSeekCondition {
		return false
	}
	scan := l.nodes[index.ScanIndex]
	for _, predicate := range index.SeekKeyPredicates {
		if predicate.Kind != plancontract.SeekKeyPredicateEquality || predicate.KeyPosition == nil ||
			!strings.EqualFold(predicate.Column, column) || predicate.Operator != operator {
			continue
		}
		if sameInvariant(l.seekInvariant(scan, l.nodes[predicate.Index], column), value) {
			return true
		}
	}
	return false
}

// seekInvariant returns the parameter or literal operand of a binary
// equality whose other operand is the scan's own column. Expressions,
// references and typed NULL literals are not invariants here.
//
// Omni plan nodes carry no SQL type for either operand: a Parameter has only
// {name, type: "scalar"} metadata and a Constant has none. Both equalities
// compare the same key column with the same operator, so equal operands also
// have equal types. A NULL parameter value yields the same plan; with the same
// operator on both sides it selects the same rows in the index and the lookup.
func (l *scanLineage) seekInvariant(scan, predicate *spannerpb.PlanNode, column string) *spannerpb.PlanNode {
	links := predicate.GetChildLinks()
	if len(links) != 2 {
		return nil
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
		value := l.nodes[links[1-i].GetChildIndex()]
		switch value.GetDisplayName() {
		case "Parameter", "Constant":
		default:
			continue
		}
		description := value.GetShortRepresentation().GetDescription()
		if value.GetKind() != spannerpb.PlanNode_SCALAR || len(value.GetChildLinks()) != 0 ||
			len(value.GetShortRepresentation().GetSubqueries()) != 0 || description == "" ||
			(value.GetDisplayName() == "Constant" && strings.EqualFold(description, "<typed null>")) ||
			(value.GetDisplayName() == "Parameter" && planParameterName(value) == "") {
			continue
		}
		return value
	}
	return nil
}

// sameInvariant compares parameters by name and literals by their rendered
// value. Omni also renders auto-parameterized literals as named parameters.
func sameInvariant(a, b *spannerpb.PlanNode) bool {
	if a == nil || b == nil || a.GetDisplayName() != b.GetDisplayName() {
		return false
	}
	if a.GetDisplayName() == "Parameter" {
		return planParameterName(a) == planParameterName(b)
	}
	return a.GetShortRepresentation().GetDescription() == b.GetShortRepresentation().GetDescription()
}

func planParameterName(node *spannerpb.PlanNode) string {
	name := node.GetMetadata().GetFields()["name"].GetStringValue()
	if name == "" || node.GetShortRepresentation().GetDescription() != "@"+name {
		return ""
	}
	return name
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
			if !lineagePassThrough(parent) && !mapBranchWrapper(parent) {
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

// mapBranchWrapper accepts local row reducers that Omni places inside an
// Apply's Map branch above the lookup. applyInput only climbs through them to
// find the Apply that owns the branch; the lookup's seek still reads that
// Apply's input. traceOutput must not cross them: an aggregate drops
// undeclared slots and a sort limit renames its outputs.
func mapBranchWrapper(node *spannerpb.PlanNode) bool {
	fields := node.GetMetadata().GetFields()
	if fields["call_type"].GetStringValue() != "Local" {
		return false
	}
	switch node.GetDisplayName() {
	case "Sort Limit":
		return true
	case "Aggregate":
		switch fields["iterator_type"].GetStringValue() {
		case "Hash", "Stream":
			return true
		}
	}
	return false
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
