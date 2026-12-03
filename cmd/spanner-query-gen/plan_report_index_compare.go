package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

type comparisonTable struct {
	name, alias string
	hint        **ast.Hint
}

func comparisonTables(expr ast.TableExpr) ([]comparisonTable, error) {
	var name string
	var alias *ast.AsAlias
	var hint **ast.Hint
	switch t := expr.(type) {
	case *ast.TableName:
		name, alias, hint = t.Table.Name, t.As, &t.Hint
	case *ast.PathTableExpr:
		if len(t.Path.Idents) != 2 || t.WithOffset != nil {
			return nil, fmt.Errorf("expected a schema-qualified table")
		}
		name = t.Path.Idents[0].Name + "." + t.Path.Idents[1].Name
		alias, hint = t.As, &t.Hint
	case *ast.Join:
		left, err := comparisonTables(t.Left)
		if err != nil {
			return nil, err
		}
		right, err := comparisonTables(t.Right)
		return append(left, right...), err
	default:
		return nil, fmt.Errorf("index comparison requires direct table sources")
	}
	ref := name
	if alias != nil {
		ref = alias.Alias.Name
	}
	return []comparisonTable{{name, ref, hint}}, nil
}

type indexPlanVariant struct{ label, sql string }

func indexPlanVariants(input, table string, occurrence int, targets []plancontract.ScanTarget) ([]indexPlanVariant, error) {
	stmts, err := memefish.ParseStatements("", input)
	if err != nil {
		return nil, err
	}
	if len(stmts) != 1 {
		return nil, fmt.Errorf("index comparison requires one statement")
	}
	stmt := stmts[0]
	tables, err := comparisonOccurrences(stmt)
	if err != nil {
		return nil, err
	}
	var matches []comparisonTable
	for _, t := range tables {
		if table == "" || strings.EqualFold(table, t.alias) || strings.EqualFold(table, t.name) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no matching physical table for index comparison %q", table)
	}
	if occurrence < 0 || occurrence > len(matches) {
		return nil, fmt.Errorf("index occurrence %d is outside 1..%d", occurrence, len(matches))
	}
	if occurrence == 0 {
		if len(matches) != 1 {
			return nil, fmt.Errorf("ambiguous index comparison (%d matches): select a table with --index-table or a position with --index-occurrence", len(matches))
		}
		occurrence = 1
	}
	selected := matches[occurrence-1]
	known := false
	var names []string
	for _, target := range targets {
		if !strings.EqualFold(target.BaseTable, selected.name) {
			continue
		}
		if target.Kind == "table" {
			known = true
		}
		if target.Kind == "secondary_index" {
			names = append(names, target.Name)
		}
	}
	if !known {
		return nil, fmt.Errorf("missing schema for table %q", selected.name)
	}
	slices.Sort(names)
	var records []*ast.HintRecord
	if h := *selected.hint; h != nil {
		for _, record := range h.Records {
			if len(record.Key.Idents) == 1 && strings.EqualFold(record.Key.Idents[0].Name, "FORCE_INDEX") {
				continue
			}
			records = append(records, record)
		}
	}
	*selected.hint = nil
	if len(records) > 0 {
		*selected.hint = &ast.Hint{Records: records}
	}
	out := []indexPlanVariant{{"optimizer", stmt.SQL()}}
	for _, name := range append([]string{"_BASE_TABLE"}, names...) {
		path := &ast.Path{}
		for _, part := range strings.Split(name, ".") {
			path.Idents = append(path.Idents, &ast.Ident{Name: part})
		}
		force := &ast.HintRecord{Key: &ast.Path{Idents: []*ast.Ident{{Name: "FORCE_INDEX"}}}, Value: path}
		*selected.hint = &ast.Hint{Records: append(slices.Clone(records), force)}
		out = append(out, indexPlanVariant{"force:" + name, stmt.SQL()})
	}
	return out, nil
}

func prepareIndexComparison(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir, target, table string, occurrence int) error {
	selected, _, err := selectComparisonQuery(config, plan, target, true)
	if err != nil {
		return err
	}
	schema := queryCodegenSchemasByName(config.Schemas)[selected.Catalog]
	targets, err := planReportSchemaScanTargets(schema, baseDir)
	if err != nil {
		return err
	}
	variants, err := indexPlanVariants(selected.SQL, table, occurrence, targets)
	if err != nil {
		return err
	}
	var queries []querygen.QueryCodegenPlanQuery
	for _, v := range variants {
		q := *selected
		variant := querygen.QueryCodegenPlanQueryVariant{}
		if q.ReportVariant != nil {
			variant = *q.ReportVariant
		}
		variant.Label += " / index=" + v.label
		variant.Label = strings.TrimPrefix(variant.Label, " / ")
		variant.SQL, variant.SQLSHA256 = v.sql, planReportDigest(v.sql)
		q.ReportVariant, q.ReportVariantCanonical = &variant, false
		q.SQL, q.SQLSHA256 = variant.SQL, variant.SQLSHA256
		queries = append(queries, q)
	}
	// FORCE_INDEX does not change a write's mutations. Keep the selected
	// write's static mutation information for its variants; nothing here
	// executes DML or measures commits.
	var writes []querygen.QueryCodegenPlanWrite
	if selected.ReportScope == "write" {
		for _, write := range plan.Writes {
			if write.Name == selected.Name {
				writes = append(writes, write)
			}
		}
	}
	plan.Queries, plan.Writes = queries, writes
	return nil
}

func writeIndexComparisonMarkdown(b *strings.Builder, queries []planReportQuery) {
	fmt.Fprintln(b, "## Index comparison\n\n| Variant | PLAN status | Scans |\n| --- | --- | --- |")
	for _, q := range queries {
		if q.Variant == nil {
			continue
		}
		var scans []string
		for _, p := range q.AccessPaths {
			scans = append(scans, p.ScanTarget)
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", seekComparisonCell([]string{q.Variant.Label}), q.Status, seekComparisonCell(scans))
	}
	fmt.Fprintln(b, "\n| Variant | Scan node | Scan | Equality prefix | Declared key (0-based) | Seek | Residual |\n| --- | --- | --- | --- | --- | --- | --- |")
	for _, q := range queries {
		if q.Variant != nil {
			for _, path := range q.AccessPaths {
				writeIndexKeyRows(b, q.Variant.Label, path)
			}
		}
	}
	fmt.Fprintln(b)
}

func writeIndexKeyRows(b *strings.Builder, variant string, p planReportAccessPath) {
	prefix := "unknown"
	if p.LeadingEqualityPrefix != nil {
		prefix = fmt.Sprint(*p.LeadingEqualityPrefix)
	}
	row := func(key string, seek, residual []string) {
		fmt.Fprintf(b, "| %s | %d | %s | %s | %s | %s | %s |\n", seekComparisonCell([]string{variant}), p.ScanIndex, seekComparisonCell([]string{p.ScanTarget}), prefix, seekComparisonCell([]string{key}), seekComparisonCell(seek), seekComparisonCell(residual))
	}
	for position, key := range p.KeyColumns {
		var seek, residual []string
		for _, pred := range p.SeekKeyPredicates {
			if pred.KeyPosition != nil && *pred.KeyPosition == int64(position) {
				seek = append(seek, pred.Kind+" "+pred.Expression)
			}
		}
		for _, cond := range p.ResidualConditions {
			if slices.ContainsFunc(cond.Columns, func(col string) bool { return strings.EqualFold(key, col) }) {
				residual = append(residual, cond.Expression)
			}
		}
		row(fmt.Sprintf("%d %s", position, key), seek, residual)
	}
	var unassignedSeek, unassignedResidual []string
	for _, pred := range p.SeekKeyPredicates {
		if pred.KeyPosition == nil {
			unassignedSeek = append(unassignedSeek, pred.Kind+" "+pred.Expression)
		}
	}
	for _, cond := range p.ResidualConditions {
		hasKey := slices.ContainsFunc(cond.Columns, func(col string) bool {
			return slices.ContainsFunc(p.KeyColumns, func(key string) bool { return strings.EqualFold(key, col) })
		})
		if !hasKey {
			unassignedResidual = append(unassignedResidual, cond.Expression)
		}
	}
	if len(unassignedSeek)+len(unassignedResidual) > 0 {
		row("Unassigned to a declared key", unassignedSeek, unassignedResidual)
	}
}
