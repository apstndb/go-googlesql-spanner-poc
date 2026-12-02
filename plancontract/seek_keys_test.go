package plancontract

import (
	"reflect"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// seekPlan builds Scan#1 (optionally under Filter Scan#0) with the given
// output bindings and one Seek Condition rooted at node 100. Expression
// nodes are supplied by the caller from index 100 upwards.
type seekPlan struct {
	t     *testing.T
	nodes []*spannerpb.PlanNode
	next  int32
}

func newSeekPlan(t *testing.T, target string, bindings map[string]string) *seekPlan {
	t.Helper()
	p := &seekPlan{t: t, next: 100}
	scan := &spannerpb.PlanNode{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: mustMetadata(t, map[string]any{"scan_type": "IndexScan", "scan_target": target})}
	index := int32(10)
	variables := make([]string, 0, len(bindings))
	for variable := range bindings {
		variables = append(variables, variable)
	}
	slices.Sort(variables)
	for _, variable := range variables {
		p.nodes = append(p.nodes, &spannerpb.PlanNode{Index: index, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Reference", ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: bindings[variable]}})
		scan.ChildLinks = append(scan.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: index, Variable: variable})
		index++
	}
	filter := &spannerpb.PlanNode{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Filter Scan", ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}}}
	p.nodes = append(p.nodes, filter, scan)
	return p
}

func (p *seekPlan) add(display, text string, children ...int32) int32 {
	index := p.next
	p.next++
	node := &spannerpb.PlanNode{Index: index, Kind: spannerpb.PlanNode_SCALAR, DisplayName: display, ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: text}}
	for _, child := range children {
		node.ChildLinks = append(node.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: child})
	}
	p.nodes = append(p.nodes, node)
	return index
}

func (p *seekPlan) ref(text string) int32   { return p.add("Reference", text) }
func (p *seekPlan) param(text string) int32 { return p.add("Parameter", text) }
func (p *seekPlan) fn(text string, children ...int32) int32 {
	return p.add("Function", text, children...)
}

func (p *seekPlan) desc(index int32) string {
	for _, node := range p.nodes {
		if node.GetIndex() == index {
			return node.GetShortRepresentation().GetDescription()
		}
	}
	p.t.Fatalf("missing node %d", index)
	return ""
}

// and builds a structurally verified conjunction of existing nodes.
func (p *seekPlan) and(children ...int32) int32 {
	text := "("
	for i, child := range children {
		if i > 0 {
			text += " AND "
		}
		text += p.desc(child)
	}
	return p.fn(text+")", children...)
}

func (p *seekPlan) cmp(column, operator, operand string) int32 {
	left, right := p.ref(column), p.param(operand)
	return p.fn("("+column+" "+operator+" "+operand+")", left, right)
}

func (p *seekPlan) plan(seek ...int32) *spannerpb.QueryPlan {
	for _, node := range p.nodes {
		if node.GetIndex() == 1 {
			for _, root := range seek {
				node.ChildLinks = append(node.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: root, Type: "Seek Condition"})
			}
		}
	}
	return &spannerpb.QueryPlan{PlanNodes: p.nodes}
}

func seekPath(t *testing.T, plan *spannerpb.QueryPlan, keys []string) AccessPath {
	t.Helper()
	var targets []ScanTarget
	if keys != nil {
		targets = []ScanTarget{{Name: "Idx", Kind: "secondary_index", BaseTable: "T", KeyColumns: keys}}
	}
	paths := NormalizeAccessPaths(plan, targets)
	if len(paths) != 1 {
		t.Fatalf("paths = %#v", paths)
	}
	return paths[0]
}

type seekSummary struct {
	Kind, Operator, Column string
	Position               int64 // -1 for null
}

func summarizeSeek(predicates []SeekKeyPredicate) []seekSummary {
	out := []seekSummary{}
	for _, predicate := range predicates {
		position := int64(-1)
		if predicate.KeyPosition != nil {
			position = *predicate.KeyPosition
		}
		out = append(out, seekSummary{predicate.Kind, predicate.Operator, predicate.Column, position})
	}
	return out
}

func assertSeek(t *testing.T, path AccessPath, prefix int64, want ...seekSummary) {
	t.Helper()
	if want == nil {
		want = []seekSummary{}
	}
	if got := summarizeSeek(path.SeekKeyPredicates); !reflect.DeepEqual(got, want) {
		t.Fatalf("predicates = %#v, want %#v", got, want)
	}
	switch {
	case prefix < 0 && path.LeadingEqualityPrefix != nil:
		t.Fatalf("leading equality prefix = %d, want null", *path.LeadingEqualityPrefix)
	case prefix >= 0 && (path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != prefix):
		t.Fatalf("leading equality prefix = %v, want %d", path.LeadingEqualityPrefix, prefix)
	}
}

func TestSeekKeyPredicatesSplitCombinedAndInDeclaredKeyOrder(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"shard'2": "Shard", "created": "CreatedAt", "id": "Id"})
	// Rendered in the opposite order from the declared key.
	root := p.and(p.cmp("$created", ">=", "@start"), p.cmp("$shard'2", "=", "@shard"))
	path := seekPath(t, p.plan(root), []string{"Shard", "CreatedAt", "Id"})
	assertSeek(t, path, 1,
		seekSummary{"equality", "=", "Shard", 0},
		seekSummary{"range", ">=", "CreatedAt", 1})
	if path.SeekKeyPredicates[0].ConditionIndex != root || path.SeekKeyPredicates[0].Expression != "($shard'2 = @shard)" {
		t.Fatalf("predicate provenance = %#v", path.SeekKeyPredicates[0])
	}

	// Nested conjunctions flatten, and two equalities extend the prefix.
	p = newSeekPlan(t, "Idx", map[string]string{"shard'2": "Shard", "created": "CreatedAt", "id": "Id"})
	root = p.and(p.and(p.cmp("$shard'2", "=", "@shard"), p.cmp("$created", "=", "@at")), p.cmp("$id", "<", "@id"))
	assertSeek(t, seekPath(t, p.plan(root), []string{"Shard", "CreatedAt", "Id"}), 2,
		seekSummary{"equality", "=", "Shard", 0},
		seekSummary{"equality", "=", "CreatedAt", 1},
		seekSummary{"range", "<", "Id", 2})
}

func TestSeekKeyPredicatesPrimeSuffixesAreExact(t *testing.T) {
	// The scan binds shard'2; a reference to shard' is a different variable.
	p := newSeekPlan(t, "Idx", map[string]string{"shard'2": "Shard"})
	path := seekPath(t, p.plan(p.cmp("$shard'", "=", "@shard")), []string{"Shard"})
	assertSeek(t, path, -1, seekSummary{"unknown", "", "", -1})

	// Both a primed and an unprimed binding exist; only the exact one counts.
	p = newSeekPlan(t, "Idx", map[string]string{"k": "Other", "k'": "K"})
	assertSeek(t, seekPath(t, p.plan(p.cmp("$k'", "=", "@p")), []string{"K", "Other"}), 1,
		seekSummary{"equality", "=", "K", 0})
}

func TestSeekKeyPredicatesGuardsNeitherExtendNorEndPrefix(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"Note": "Note", "Shard": "Shard"})
	note, param := p.ref("$Note"), p.param("@note")
	equal := p.fn("IS_NOT_DISTINCT_FROM($Note, @note)", note, param)
	guard1 := p.fn("(@note IS NOT NULL)", p.param("@note"))
	guard2 := p.fn("(@x IS NOT NULL)", p.param("@x"))
	flag := p.param("@flag")
	root := p.and(guard1, equal, guard2, flag)
	assertSeek(t, seekPath(t, p.plan(root), []string{"Note", "Shard"}), 1,
		seekSummary{"equality", "IS_NOT_DISTINCT_FROM", "Note", 0},
		seekSummary{"guard", "", "", -1},
		seekSummary{"guard", "", "", -1},
		seekSummary{"guard", "", "", -1})

	// A column null check constrains the key but is not an equality.
	p = newSeekPlan(t, "Idx", map[string]string{"Note": "Note"})
	notNull := p.fn("($Note IS NOT NULL)", p.ref("$Note"))
	assertSeek(t, seekPath(t, p.plan(p.and(notNull, p.fn("(@x IS NOT NULL)", p.param("@x")))), []string{"Note"}), 0,
		seekSummary{"not_null", "IS NOT NULL", "Note", 0},
		seekSummary{"guard", "", "", -1})
}

func TestSeekKeyPredicatesNullTests(t *testing.T) {
	for _, c := range []struct {
		expression, ref, kind, operator, column string
		prefix, position                        int64
	}{
		{"ISNULL($k)", "$k", "null_point", "IS NULL", "K", 0, 0},
		{"($k IS NULL)", "$k", "null_point", "IS NULL", "K", 0, 0},
		{"ISNOTNULL($k)", "$k", "not_null", "IS NOT NULL", "K", 0, 0},
		{"ISNOTNULL($outer)", "$outer", "unknown", "", "", -1, -1},
	} {
		p := newSeekPlan(t, "Idx", map[string]string{"k": "K"})
		root := p.fn(c.expression, p.ref(c.ref))
		assertSeek(t, seekPath(t, p.plan(root), []string{"K"}), c.prefix, seekSummary{c.kind, c.operator, c.column, c.position})
	}
}

func TestSeekKeyPredicatesUnknownShapesAreConservative(t *testing.T) {
	keys := []string{"K", "J"}
	cases := map[string]func(p *seekPlan) int32{
		"computed column": func(p *seekPlan) int32 {
			abs := p.fn("ABS($k)", p.ref("$k"))
			return p.fn("(ABS($k) = ABS(@p))", abs, p.fn("ABS(@p)", p.param("@p")))
		},
		"two scan columns": func(p *seekPlan) int32 {
			return p.fn("($k = $j)", p.ref("$k"), p.ref("$j"))
		},
		"disjunction": func(p *seekPlan) int32 {
			a, b := p.cmp("$k", "=", "@a"), p.cmp("$k", "=", "@b")
			return p.fn("("+p.desc(a)+" OR "+p.desc(b)+")", a, b)
		},
		"and text mismatch": func(p *seekPlan) int32 {
			a, b := p.cmp("$k", "=", "@a"), p.cmp("$j", "=", "@b")
			return p.fn("(($k = @a) AND ($j = @c))", a, b)
		},
		"unbound outer reference only": func(p *seekPlan) int32 {
			return p.fn("($batched_K IS NOT NULL)", p.ref("$batched_K"))
		},
		"dangling child": func(p *seekPlan) int32 {
			return p.fn("($k = @p)", p.ref("$k"), 9999)
		},
		"opaque operand paired with a local key": func(p *seekPlan) int32 {
			return p.fn("($k = MYSTERY())", p.ref("$k"), p.add("Opaque", "MYSTERY()"))
		},
		"subquery operand": func(p *seekPlan) int32 {
			sub := p.add("Array Subquery", "")
			for _, node := range p.nodes {
				if node.GetIndex() == sub {
					node.Kind = spannerpb.PlanNode_RELATIONAL
				}
			}
			return p.fn("(@p = ARRAY_LENGTH(...))", p.param("@p"), sub)
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			p := newSeekPlan(t, "Idx", map[string]string{"k": "K", "j": "J"})
			eq := p.cmp("$k", "=", "@k")
			root := p.and(eq, build(p))
			path := seekPath(t, p.plan(root), keys)
			if path.LeadingEqualityPrefix != nil {
				t.Fatalf("prefix = %d, want null; predicates = %#v", *path.LeadingEqualityPrefix, path.SeekKeyPredicates)
			}
			last := path.SeekKeyPredicates[len(path.SeekKeyPredicates)-1]
			if last.Kind != "unknown" || last.Column != "" || last.KeyPosition != nil {
				t.Fatalf("unknown predicate = %#v", last)
			}
		})
	}
}

func TestSeekKeyPredicatesOperatorShapes(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"a": "A", "b": "B", "c": "C", "d": "D", "e": "E"})
	reversed := p.fn("(@p = $a)", p.param("@p"), p.ref("$a"))
	between := p.fn("BETWEEN($b, @lo, @hi)", p.ref("$b"), p.param("@lo"), p.param("@hi"))
	in := p.fn("($c IN [@x, @y])", p.ref("$c"), p.fn("[@x, @y]", p.param("@x"), p.param("@y")))
	prefix := p.fn("STARTS_WITH($d, 'ab')", p.ref("$d"), p.add("Constant", "'ab'"))
	nullSafe := p.fn("IS_NOT_DISTINCT_FROM($outer, $e)", p.ref("$outer"), p.ref("$e"))
	path := seekPath(t, p.plan(p.and(prefix, in, between, reversed, nullSafe)), []string{"A", "B", "C", "D", "E"})
	assertSeek(t, path, 1,
		seekSummary{"equality", "=", "A", 0},
		seekSummary{"range", "BETWEEN", "B", 1},
		seekSummary{"in_list", "IN", "C", 2},
		seekSummary{"prefix", "STARTS_WITH", "D", 3},
		seekSummary{"equality", "IS_NOT_DISTINCT_FROM", "E", 4})
}

func TestSeekKeyPredicatesUnwrapApplySeekRoot(t *testing.T) {
	// Distributed Cross Apply plans wrap the seek root in an identical Function.
	p := newSeekPlan(t, "Idx", map[string]string{"SingerId_1": "SingerId", "FirstName": "FirstName"})
	inner := p.fn("($SingerId_1 = $batched_SingerId')", p.ref("$SingerId_1"), p.ref("$batched_SingerId'"))
	root := p.fn("($SingerId_1 = $batched_SingerId')", inner)
	path := seekPath(t, p.plan(root), []string{"SingerId"})
	assertSeek(t, path, 1, seekSummary{"equality", "=", "SingerId", 0})
	if got := path.SeekKeyPredicates[0]; got.ConditionIndex != root || got.Index != inner {
		t.Fatalf("unwrapped provenance = %#v", got)
	}
}

func TestLeadingEqualityPrefixRequiresKnownKeysAndCompleteConditions(t *testing.T) {
	build := func() (*seekPlan, int32) {
		p := newSeekPlan(t, "Idx", map[string]string{"a": "A", "b": "B"})
		return p, p.and(p.cmp("$a", ">=", "@a"), p.cmp("$b", "=", "@b"))
	}
	// A range on the first key ends the prefix even though B is an equality.
	p, root := build()
	assertSeek(t, seekPath(t, p.plan(root), []string{"A", "B"}), 0,
		seekSummary{"range", ">=", "A", 0},
		seekSummary{"equality", "=", "B", 1})

	// Without schema facts predicates remain, but positions and prefix are null.
	p, root = build()
	assertSeek(t, seekPath(t, p.plan(root), nil), -1,
		seekSummary{"range", ">=", "A", -1},
		seekSummary{"equality", "=", "B", -1})

	// Case-insensitive key names resolve only when unique.
	p, root = build()
	assertSeek(t, seekPath(t, p.plan(root), []string{"b", "a"}), 1,
		seekSummary{"equality", "=", "B", 0},
		seekSummary{"range", ">=", "A", 1})

	// An ambiguous Filter Scan pairing leaves the prefix unknown.
	p, root = build()
	plan := p.plan(root)
	plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Index: 2, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: mustMetadata(t, map[string]any{"scan_type": "TableScan", "scan_target": "Other"})})
	for _, node := range plan.PlanNodes {
		if node.GetIndex() == 0 {
			node.ChildLinks = append(node.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 2})
		}
	}
	paths := NormalizeAccessPaths(plan, []ScanTarget{{Name: "Idx", Kind: "secondary_index", KeyColumns: []string{"A", "B"}}})
	if paths[0].ConditionsComplete || paths[0].LeadingEqualityPrefix != nil || len(paths[0].SeekKeyPredicates) != 2 {
		t.Fatalf("incomplete path = %#v", paths[0])
	}

	// No seek condition with known keys is a definite zero.
	p = newSeekPlan(t, "Idx", map[string]string{"a": "A"})
	assertSeek(t, seekPath(t, p.plan(), []string{"A"}), 0)
}

func TestSeekKeyPredicatesCyclicExpressionTerminates(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"a": "A"})
	root := p.fn("(x AND y)")
	other := p.fn("y", root)
	for _, node := range p.nodes {
		if node.GetIndex() == root {
			node.ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: other}, {ChildIndex: root}}
		}
	}
	path := seekPath(t, p.plan(root), []string{"A"})
	if path.LeadingEqualityPrefix != nil {
		t.Fatalf("cyclic expression = %#v", path.SeekKeyPredicates)
	}
}

func TestSeekKeyPredicatesCEL(t *testing.T) {
	p := newSeekPlan(t, "EventsByShard", map[string]string{"shard'2": "Shard", "created": "CreatedAt"})
	root := p.and(p.cmp("$shard'2", "=", "@shard"), p.cmp("$created", ">=", "@start"))
	paths := NormalizeAccessPaths(p.plan(root), []ScanTarget{{Name: "EventsByShard", Kind: "secondary_index", KeyColumns: []string{"Shard", "CreatedAt", "Id"}}})
	unknown := NormalizeAccessPaths(p.plan(root), nil)
	file := File{Version: FileVersionV1Alpha, Contracts: []Contract{
		{Name: "Prefix", Target: "query/Known", CEL: `access_paths.exists(p, p.scan_target == "EventsByShard" && p.leading_equality_prefix == 1 && p.seek_key_predicates.size() == 2 && p.seek_key_predicates[0].kind == "equality" && p.seek_key_predicates[0].column == "Shard" && p.seek_key_predicates[0].key_position == 0 && p.seek_key_predicates[1].kind == "range" && p.seek_key_predicates[1].operator == ">=")`},
		{Name: "Null", Target: "query/Unknown", CEL: `access_paths.all(p, p.leading_equality_prefix == null && p.seek_key_predicates.all(k, k.key_position == null))`},
	}}
	report := Report{Queries: []Query{{Name: "Known", Status: "ok", AccessPaths: paths}, {Name: "Unknown", Status: "ok", AccessPaths: unknown}}}
	result, err := Evaluate(report, file)
	if err != nil || result.Summary.Failed != 0 || result.Summary.Passed != 2 {
		t.Fatalf("Evaluate() = %#v, %v", result, err)
	}
}

func TestSeekKeyPredicatesSharedAndOpaqueNodesNeverInflatePrefix(t *testing.T) {
	keys := []string{"K", "J"}
	cases := map[string]func(p *seekPlan) int32{
		// One Reference node shared by both operands must count twice.
		"shared reference x = x": func(p *seekPlan) int32 {
			k := p.ref("$k")
			return p.fn("($k = $k)", k, k)
		},
		"distinct references x = x": func(p *seekPlan) int32 {
			return p.fn("($k = $k)", p.ref("$k"), p.ref("$k"))
		},
		// The operand subtree reuses the column Reference node.
		"shared reference in operand": func(p *seekPlan) int32 {
			k := p.ref("$k")
			return p.fn("($k = ABS($k))", k, p.fn("ABS($k)", k))
		},
		"compact function operand": func(p *seekPlan) int32 {
			return p.fn("($k = ABS($j))", p.ref("$k"), p.fn("ABS($j)"))
		},
		"compact conjunction": func(p *seekPlan) int32 {
			return p.fn("(($k = @a) AND ($j = @b))")
		},
		"compact comparison": func(p *seekPlan) int32 {
			return p.fn("($k = @a)")
		},
		"unrecognized scalar node": func(p *seekPlan) int32 {
			return p.fn("(@p = MYSTERY())", p.param("@p"), p.add("Opaque", "MYSTERY()"))
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			p := newSeekPlan(t, "Idx", map[string]string{"k": "K", "j": "J"})
			path := seekPath(t, p.plan(build(p)), keys)
			if path.LeadingEqualityPrefix != nil {
				t.Fatalf("prefix = %d, want null; predicates = %#v", *path.LeadingEqualityPrefix, path.SeekKeyPredicates)
			}
			for _, predicate := range path.SeekKeyPredicates {
				if predicate.Kind != SeekKeyPredicateUnknown || predicate.KeyPosition != nil {
					t.Fatalf("predicate = %#v, want unknown", predicate)
				}
			}
		})
	}

	// A compact conjunction whose emitted conjuncts are compact still splits,
	// but each conjunct stays unknown.
	p := newSeekPlan(t, "Idx", map[string]string{"k": "K", "j": "J"})
	root := p.and(p.fn("($k = @a)"), p.fn("($j = @b)"))
	assertSeek(t, seekPath(t, p.plan(root), keys), -1,
		seekSummary{"unknown", "", "", -1}, seekSummary{"unknown", "", "", -1})

	// A dangling Seek Condition root and a dangling conjunct child.
	p = newSeekPlan(t, "Idx", map[string]string{"k": "K"})
	assertSeek(t, seekPath(t, p.plan(p.cmp("$k", "=", "@k"), 9999), []string{"K"}), -1,
		seekSummary{"equality", "=", "K", 0}, seekSummary{"unknown", "", "", -1})
	p = newSeekPlan(t, "Idx", map[string]string{"k": "K"})
	missing := p.fn("(@a = @b)", p.param("@a"), 9998)
	assertSeek(t, seekPath(t, p.plan(p.and(p.cmp("$k", "=", "@k"), missing)), []string{"K"}), -1,
		seekSummary{"equality", "=", "K", 0}, seekSummary{"unknown", "", "", -1})

	// A childless parameter check without `$` remains a guard.
	p = newSeekPlan(t, "Idx", map[string]string{"k": "K"})
	assertSeek(t, seekPath(t, p.plan(p.and(p.cmp("$k", "=", "@k"), p.fn("(@x IS NOT NULL)"))), []string{"K"}), 1,
		seekSummary{"equality", "=", "K", 0}, seekSummary{"guard", "", "", -1})
}

func TestSeekKeyPredicatesUnwrappedConjunction(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"qty": "Qty", "id": "Id"})
	a, b := p.cmp("$qty", "=", "@q"), p.cmp("$id", ">", "@lo")
	root := p.fn(p.desc(a)+" AND "+p.desc(b), a, b)
	assertSeek(t, seekPath(t, p.plan(root), []string{"Qty", "Id"}), 1, seekSummary{"equality", "=", "Qty", 0}, seekSummary{"range", ">", "Id", 1})
}

func TestSeekKeyPredicatesUnwrappedConjunctionBoundaries(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"k": "K", "s": "S"})
	a, b := p.cmp("$k", "=", "@k"), p.cmp("$s", "=", "@s")
	root := p.fn(p.desc(a)+" AND ($s = @other)", a, b)
	assertSeek(t, seekPath(t, p.plan(root), []string{"K", "S"}), -1, seekSummary{"unknown", "", "", -1})

	p = newSeekPlan(t, "Idx", map[string]string{"k": "K", "s": "S"})
	a = p.cmp("$k", "=", "@k")
	b, c := p.cmp("$s", "=", "@x"), p.cmp("$s", "=", "@y")
	disjunction := p.fn("("+p.desc(b)+" OR "+p.desc(c)+")", b, c)
	root = p.fn(p.desc(a)+" AND "+p.desc(disjunction), a, disjunction)
	assertSeek(t, seekPath(t, p.plan(root), []string{"K", "S"}), -1, seekSummary{"equality", "=", "K", 0}, seekSummary{"unknown", "", "", -1})
}

func TestSeekKeyPredicatesDollarInConstant(t *testing.T) {
	for _, literal := range []string{"'usd'", "'$usd'", "'a$usd'", "'$'"} {
		t.Run(literal, func(t *testing.T) {
			p := newSeekPlan(t, "Idx", map[string]string{"k": "K"})
			root := p.fn("($k = "+literal+")", p.ref("$k"), p.add("Constant", literal))
			assertSeek(t, seekPath(t, p.plan(root), []string{"K"}), 1,
				seekSummary{"equality", "=", "K", 0})
		})
	}
}
