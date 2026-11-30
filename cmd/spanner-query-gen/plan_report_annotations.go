package main

import (
	"fmt"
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
}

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
	out := make([]planReportAccessPath, 0, len(paths))
	for _, path := range paths {
		reportPath := planReportAccessPath{AccessPath: path, EffectiveKeyColumns: []string{}}
		if keys := planReportEffectiveKey(path, primaryKeys); keys != nil {
			count := int64(len(keys))
			reportPath.EffectiveKeyColumns, reportPath.EffectiveKeyCount = keys, &count
		}
		out = append(out, reportPath)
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
