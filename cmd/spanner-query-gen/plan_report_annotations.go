package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spannerplan/plantree/reference"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// planReportAccessPath adds schema-derived display facts to the shared
// access path used by structural contracts.
type planReportAccessPath struct {
	plancontract.AccessPath `yaml:",inline"`
	EffectiveKeyColumns     []string `json:"effective_key_columns" yaml:"effective_key_columns"`
	EffectiveKeyCount       *int64   `json:"effective_key_count" yaml:"effective_key_count"`
	// The report projection decorates these four fields. The embedded
	// AccessPath retains the original conditions for contract evaluation.
	SeekConditions      []planReportScanCondition `json:"seek_conditions" yaml:"seek_conditions"`
	ResidualConditions  []planReportScanCondition `json:"residual_conditions" yaml:"residual_conditions"`
	TimestampConditions []planReportScanCondition `json:"timestamp_conditions" yaml:"timestamp_conditions"`
	SearchConditions    []planReportScanCondition `json:"search_conditions" yaml:"search_conditions"`
}

type planReportScanCondition struct {
	plancontract.ScanCondition `yaml:",inline"`
	UnresolvedReferences       []string `json:"unresolved_references,omitempty" yaml:"unresolved_references,omitempty"`
}

var planReportScanIdentifier = regexp.MustCompile(`^` + plancontract.IdentifierPattern + `$`)

func planReportAccessPaths(plan *spannerpb.QueryPlan, targets []plancontract.ScanTarget) []planReportAccessPath {
	// Both DDL and observed index targets share the same DDL-derived table
	// targets. A duplicate table name leaves the base key unresolved.
	primaryKeys := make(map[string][]string)
	for _, target := range targets {
		if target.Kind != "table" || target.Name == "" {
			continue
		}
		name := strings.ToLower(target.Name)
		if _, ambiguous := primaryKeys[name]; ambiguous {
			primaryKeys[name] = nil
		} else {
			primaryKeys[name] = target.KeyColumns
		}
	}
	paths := plancontract.NormalizeAccessPaths(plan, targets)
	nodes := make(map[int32]*spannerpb.PlanNode, len(plan.GetPlanNodes()))
	for _, node := range plan.GetPlanNodes() {
		nodes[node.GetIndex()] = node
	}
	out := make([]planReportAccessPath, 0, len(paths))
	for _, path := range paths {
		bound := planReportScanVariables(nodes[path.ScanIndex], nodes)
		reportPath := planReportAccessPath{
			AccessPath: path, EffectiveKeyColumns: []string{},
			SeekConditions:      planReportScanConditions(path.SeekConditions, nodes, bound),
			ResidualConditions:  planReportScanConditions(path.ResidualConditions, nodes, bound),
			TimestampConditions: planReportScanConditions(path.TimestampConditions, nodes, bound),
			SearchConditions:    planReportScanConditions(path.SearchConditions, nodes, bound),
		}
		if keys := planReportEffectiveKey(path, primaryKeys); keys != nil {
			count := int64(len(keys))
			reportPath.EffectiveKeyColumns, reportPath.EffectiveKeyCount = keys, &count
		}
		out = append(out, reportPath)
	}
	return out
}

func planReportScanVariables(scan *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode) map[string]bool {
	// Match the scan-local binding rule used by plancontract. Report-only
	// diagnostics must not turn expression spellings into column bindings.
	bound := make(map[string]bool)
	for _, link := range scan.GetChildLinks() {
		node := nodes[link.GetChildIndex()]
		if link.GetVariable() != "" && node.GetDisplayName() == "Reference" &&
			planReportScanIdentifier.MatchString(node.GetShortRepresentation().GetDescription()) {
			bound[link.GetVariable()] = true
		}
	}
	return bound
}

func planReportScanConditions(conditions []plancontract.ScanCondition, nodes map[int32]*spannerpb.PlanNode, bound map[string]bool) []planReportScanCondition {
	out := make([]planReportScanCondition, 0, len(conditions))
	for _, condition := range conditions {
		seen := make(map[int32]bool)
		var unresolved []string
		var visit func(*spannerpb.PlanNode)
		visit = func(node *spannerpb.PlanNode) {
			if node == nil || node.GetKind() == spannerpb.PlanNode_RELATIONAL || seen[node.GetIndex()] {
				return
			}
			seen[node.GetIndex()] = true
			if node.GetDisplayName() == "Reference" {
				name := node.GetShortRepresentation().GetDescription()
				if name != "" && !bound[strings.TrimPrefix(name, "$")] {
					unresolved = append(unresolved, name)
				}
			}
			for _, link := range node.GetChildLinks() {
				visit(nodes[link.GetChildIndex()])
			}
		}
		visit(nodes[condition.Index])
		slices.Sort(unresolved)
		out = append(out, planReportScanCondition{
			ScanCondition: condition, UnresolvedReferences: slices.Compact(unresolved),
		})
	}
	return out
}

func planReportEffectiveKey(path plancontract.AccessPath, primaryKeys map[string][]string) []string {
	if path.DeclaredKeyCount == nil {
		return nil
	}
	if path.ScanTargetKind == "table" {
		return slices.Clone(path.KeyColumns)
	}
	if path.ScanTargetKind != "secondary_index" || (path.Managed != nil && *path.Managed) {
		return nil
	}
	primaryKey := primaryKeys[strings.ToLower(path.BaseTable)]
	if primaryKey == nil {
		return nil
	}
	keys := slices.Clone(path.KeyColumns)
	for _, column := range primaryKey {
		if !slices.ContainsFunc(keys, func(key string) bool { return strings.EqualFold(key, column) }) {
			keys = append(keys, column)
		}
	}
	return keys
}

func renderPlanReportTree(plan *spannerpb.QueryPlan, paths []planReportAccessPath, opts planReportOptions) (string, error) {
	if len(plan.GetPlanNodes()) == 0 {
		return "", fmt.Errorf("AnalyzeQuery returned no plan nodes")
	}
	renderPlan := plan
	if opts.AnnotateSeekability {
		// Stock spannerplan already renders metadata values. Enrich a private
		// clone, so annotations require no unpublished renderer hooks and cannot
		// affect normalization, contract evaluation, or the raw plan digest.
		renderPlan = proto.Clone(plan).(*spannerpb.QueryPlan)
		values := map[int32]string{}
		nodes := map[int32]*spannerpb.PlanNode{}
		for _, node := range renderPlan.GetPlanNodes() {
			nodes[node.GetIndex()] = node
		}
		for _, path := range paths {
			if !path.ConditionsComplete || path.RangeSeekableKeySize == nil || path.EffectiveKeyCount == nil {
				continue
			}
			k, n := *path.RangeSeekableKeySize, *path.EffectiveKeyCount
			if k > 0 && n > 0 && k <= n {
				owners := []int32{path.ScanIndex}
				if path.FilterIndex != nil {
					owners = append(owners, *path.FilterIndex)
				}
				for _, index := range owners {
					if planReportOperatorMetadataString(nodes[index], "seekable_key_size") == path.SeekableKeySize {
						values[index] = fmt.Sprintf("%d/%d", k, n)
					}
				}
			}
		}
		for _, node := range renderPlan.GetPlanNodes() {
			if value, ok := values[node.GetIndex()]; ok && node.GetMetadata() != nil {
				node.Metadata.Fields["seekable_key_size"] = structpb.NewStringValue(value)
			}
		}
	}
	return reference.RenderTreeTable(renderPlan.GetPlanNodes(), opts.RenderMode, opts.Format, opts.WrapWidth)
}
