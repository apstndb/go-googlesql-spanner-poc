package plancontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/encoding/protojson"
)

// The fixtures are raw Spanner Omni plans; testdata/seek_operands/manifest.json
// records the runtime, DDL and SQL of each.
func loadSeekOperandPlan(t *testing.T, name string) *spannerpb.QueryPlan {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "seek_operands", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	plan := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal(data, plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

var seekOperandKeys = map[string][]string{
	"Entries":  {"G", "Kind", "Item", "Seq"},
	"Notes":    {"Bucket", "Id"},
	"Products": {"Zone", "Id"},
}

func seekOperandPath(t *testing.T, plan *spannerpb.QueryPlan, target string) AccessPath {
	t.Helper()
	targets := []ScanTarget{{Name: target, Kind: "table", BaseTable: target, KeyColumns: seekOperandKeys[target]}}
	var found []AccessPath
	for _, path := range NormalizeAccessPaths(plan, targets) {
		if path.ScanTarget == target {
			found = append(found, path)
		}
	}
	if len(found) != 1 {
		t.Fatalf("scans of %s = %d, want 1", target, len(found))
	}
	return found[0]
}

func TestSeekOperandsOmniPlans(t *testing.T) {
	if err := json.Unmarshal(mustReadFile(t, filepath.Join("testdata", "seek_operands", "manifest.json")), &struct{}{}); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	for _, c := range []struct {
		name, target string
		prefix       int64
		want         []seekSummary
	}{
		// A correlated subquery guard on outer columns only.
		{"correlated-outer-guard", "Entries", 1, []seekSummary{
			{"equality", "=", "G", 0}, {"outer_guard", "", "", -1}}},
		{"correlated-two-guards", "Entries", 2, []seekSummary{
			{"equality", "=", "G", 0}, {"equality", "=", "Kind", 1},
			{"outer_guard", "", "", -1}, {"outer_guard", "", "", -1}}},
		{"correlated-range-and-guard", "Entries", 2, []seekSummary{
			{"equality", "=", "G", 0}, {"equality", "=", "Kind", 1},
			{"range", ">", "Item", 2}, {"outer_guard", "", "", -1}}},
		{"correlated-baseline", "Entries", 2, []seekSummary{
			{"equality", "=", "G", 0}, {"equality", "=", "Kind", 1}}},
		// A batched apply input feeds the guard through a Batch Scan.
		{"apply-batch-products", "Products", 1, []seekSummary{
			{"equality", "=", "Zone", 0}, {"outer_guard", "", "", -1}}},
		{"apply-batch-two-keys-guard", "Entries", 2, []seekSummary{
			{"equality", "=", "G", 0}, {"equality", "=", "Kind", 1}}},
		// Controls: the backend moved the outer-only guard to the outer scan.
		{"apply-batch-outer-guard", "Entries", 1, []seekSummary{{"equality", "=", "G", 0}}},
		{"apply-nobatch-outer-guard", "Entries", 1, []seekSummary{{"equality", "=", "G", 0}}},
		// Direct key exclusions, including a <> spelling rendered as !=.
		{"exclusion-after-range", "Notes", 1, []seekSummary{
			{"equality", "=", "Bucket", 0}, {"range", "<=", "Id", 1}, {"exclusion", "!=", "Id", 1}}},
		{"exclusion-ltgt", "Notes", 1, []seekSummary{
			{"equality", "=", "Bucket", 0}, {"range", ">=", "Id", 1}, {"exclusion", "!=", "Id", 1}}},
		{"exclusion-two-cols", "Notes", 1, []seekSummary{
			{"equality", "=", "Bucket", 0}, {"range", "<=", "Id", 1}, {"exclusion", "!=", "Id", 1}}},
		// Control: without a bound, the exclusion stays a residual condition.
		{"exclusion-unbounded", "Notes", 1, []seekSummary{{"equality", "=", "Bucket", 0}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			assertSeek(t, seekOperandPath(t, loadSeekOperandPlan(t, c.name), c.target), c.prefix, c.want...)
		})
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func planNode(t *testing.T, plan *spannerpb.QueryPlan, index int32) *spannerpb.PlanNode {
	t.Helper()
	for _, node := range plan.GetPlanNodes() {
		if node.GetIndex() == index {
			return node
		}
	}
	t.Fatalf("missing node %d", index)
	return nil
}

func producerLink(t *testing.T, plan *spannerpb.QueryPlan, variable string) (*spannerpb.PlanNode, *spannerpb.PlanNode_ChildLink) {
	t.Helper()
	var node *spannerpb.PlanNode
	var found *spannerpb.PlanNode_ChildLink
	for _, candidate := range plan.GetPlanNodes() {
		for _, link := range candidate.GetChildLinks() {
			if link.GetVariable() == variable {
				if found != nil {
					t.Fatalf("variable %s has several producers", variable)
				}
				node, found = candidate, link
			}
		}
	}
	if found == nil {
		t.Fatalf("variable %s has no producer", variable)
	}
	return node, found
}

// Mutations of the real plans prove that outer_guard needs positive
// provenance: each one breaks a single link of the evidence.
func TestSeekOperandsOuterGuardNeedsProvenance(t *testing.T) {
	unknownLast := func(t *testing.T, path AccessPath) {
		t.Helper()
		if path.LeadingEqualityPrefix != nil {
			t.Fatalf("prefix = %d, want null; predicates %#v", *path.LeadingEqualityPrefix, path.SeekKeyPredicates)
		}
		for _, predicate := range path.SeekKeyPredicates {
			if predicate.Kind == SeekKeyPredicateOuterGuard {
				t.Fatalf("outer_guard survived: %#v", path.SeekKeyPredicates)
			}
		}
	}
	for _, c := range []struct {
		name, plan, target string
		mutate             func(*testing.T, *spannerpb.QueryPlan)
	}{
		{"lost binding", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			_, link := producerLink(t, plan, "Kind")
			link.Variable = ""
		}},
		{"renamed binding", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			_, link := producerLink(t, plan, "Kind")
			link.Variable = "Kind'"
		}},
		{"ambiguous producer", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			// Both producers are upstream; only uniqueness rejects them.
			producer, link := producerLink(t, plan, "Kind")
			producer.ChildLinks = append(producer.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: link.GetChildIndex(), Variable: "Kind"})
		}},
		{"subquery before its input", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The producer no longer precedes the subquery that holds the scan.
			serialize := planNode(t, plan, 2)
			links := serialize.GetChildLinks()
			for i, link := range links {
				if link.GetType() == "Scalar" {
					links[0], links[i] = links[i], links[0]
					break
				}
			}
		}},
		{"batched apply children swapped", "apply-batch-products", "Products", func(t *testing.T, plan *spannerpb.QueryPlan) {
			producer, _ := producerLink(t, plan, "batched_Code")
			for _, node := range plan.GetPlanNodes() {
				links := node.GetChildLinks()
				if len(links) == 2 && links[0].GetChildIndex() == producer.GetIndex() {
					links[0], links[1] = links[1], links[0]
					return
				}
			}
			t.Fatal("missing apply")
		}},
		{"batched apply without a Map link", "apply-batch-products", "Products", func(t *testing.T, plan *spannerpb.QueryPlan) {
			producer, _ := producerLink(t, plan, "batched_Code")
			for _, node := range plan.GetPlanNodes() {
				links := node.GetChildLinks()
				if len(links) == 2 && links[0].GetChildIndex() == producer.GetIndex() {
					links[1].Type = ""
					return
				}
			}
			t.Fatal("missing apply")
		}},
		{"Map link on a non-apply operator", "apply-batch-products", "Products", func(t *testing.T, plan *spannerpb.QueryPlan) {
			producer, _ := producerLink(t, plan, "batched_Code")
			for _, node := range plan.GetPlanNodes() {
				links := node.GetChildLinks()
				if len(links) == 2 && links[0].GetChildIndex() == producer.GetIndex() {
					node.DisplayName = "Union All"
					return
				}
			}
			t.Fatal("missing apply")
		}},
		{"scalar sibling without a subquery boundary", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			for _, node := range plan.GetPlanNodes() {
				if node.GetDisplayName() == "Array Subquery" {
					node.DisplayName = "Function"
					return
				}
			}
			t.Fatal("missing subquery")
		}},
		{"dangling producer child", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			_, link := producerLink(t, plan, "Kind")
			link.ChildIndex = 99999
		}},
		{"relational producer child", "correlated-outer-guard", "Entries", func(t *testing.T, plan *spannerpb.QueryPlan) {
			// A detached relational node keeps both ancestor chains intact,
			// so only the producer child kind rejects the binding.
			_, link := producerLink(t, plan, "Kind")
			plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Index: 9000, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Compute"})
			link.ChildIndex = 9000
		}},
		{"shared dependent subtree", "apply-batch-products", "Products", func(t *testing.T, plan *spannerpb.QueryPlan) {
			// A second parent makes the scan's ancestor chain ambiguous.
			scan := seekOperandPath(t, plan, "Products").ScanIndex
			root := planNode(t, plan, 0)
			root.ChildLinks = append(root.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: scan})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := loadSeekOperandPlan(t, c.plan)
			c.mutate(t, plan)
			unknownLast(t, seekOperandPath(t, plan, c.target))
		})
	}
}

func TestSeekKeyPredicatesExclusionShapes(t *testing.T) {
	p := newSeekPlan(t, "Idx", map[string]string{"a": "A", "b": "B", "c": "C"})
	direct := p.cmp("$a", "!=", "@x")
	reversed := p.fn("(@y != $b)", p.param("@y"), p.ref("$b"))
	// Only the rendered != spelling is recognized.
	unrendered := p.cmp("$c", "<>", "@z")
	path := seekPath(t, p.plan(p.and(direct, reversed, unrendered)), []string{"A", "B", "C"})
	assertSeek(t, path, -1,
		seekSummary{"exclusion", "!=", "A", 0},
		seekSummary{"exclusion", "!=", "B", 1},
		seekSummary{"unknown", "", "", -1})

	// An exclusion constrains its key without extending the equality prefix.
	p = newSeekPlan(t, "Idx", map[string]string{"a": "A", "b": "B"})
	root := p.and(p.cmp("$a", "=", "@a"), p.cmp("$b", "!=", "@b"))
	assertSeek(t, seekPath(t, p.plan(root), []string{"A", "B"}), 1,
		seekSummary{"equality", "=", "A", 0},
		seekSummary{"exclusion", "!=", "B", 1})
}

func TestSeekOperandsCEL(t *testing.T) {
	targets := []ScanTarget{
		{Name: "Entries", KeyColumns: seekOperandKeys["Entries"]},
		{Name: "Notes", KeyColumns: seekOperandKeys["Notes"]},
	}
	file := File{Version: FileVersionV1Alpha, Contracts: []Contract{
		{Name: "OuterGuard", Target: "query/Correlated", CEL: `access_paths.exists(p, p.scan_target == "Entries" && p.leading_equality_prefix == 2 && p.seek_key_predicates.exists(k, k.kind == "outer_guard" && k.column == "" && k.key_position == null))`},
		{Name: "Exclusion", Target: "query/Exclusion", CEL: `access_paths.exists(p, p.scan_target == "Notes" && p.seek_key_predicates.exists(k, k.kind == "exclusion" && k.operator == "!=" && k.column == "Id" && k.key_position == 1))`},
	}}
	report := Report{Queries: []Query{
		{Name: "Correlated", Status: "ok", AccessPaths: NormalizeAccessPaths(loadSeekOperandPlan(t, "correlated-range-and-guard"), targets)},
		{Name: "Exclusion", Status: "ok", AccessPaths: NormalizeAccessPaths(loadSeekOperandPlan(t, "exclusion-after-range"), targets)},
	}}
	result, err := Evaluate(report, file)
	if err != nil || result.Summary.Failed != 0 || result.Summary.Passed != 2 {
		t.Fatalf("Evaluate() = %#v, %v", result, err)
	}
}
