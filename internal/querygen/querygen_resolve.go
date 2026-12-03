package querygen

import (
	"fmt"
	"strings"
)

// resolvedCodegen is the common input to Go emission and plan projection.
// Query fields and write-only fields stay separate: only query results require
// query decoder helpers, even when a write shares a result DTO.
type resolvedCodegen struct {
	options           GoStructOptions
	schemas           map[string]QueryCodegenSchema
	queries           []resolvedCodegenQuery
	querySpecs        []resolvedQuerySpec
	structs           map[string][]goResultField
	writeSpecs        []resolvedWriteSpec
	writeStructFields map[string][]goResultField
}

type resolvedCodegenQuery struct {
	query    QueryCodegenQuery
	fields   []goResultField
	variants []QueryCodegenPlanQueryVariant
	spec     resolvedQuerySpec
	// valueTable reports a top-level Spanner value table, taken from the
	// resolved statement rather than from its internal column name.
	valueTable bool
}

// spannerDecoderIssue reports a generated typed Spanner reader that cannot
// work. Unsupported result shapes come first, because no alias fixes them.
// Spanner omits dollar-prefixed output names from result metadata, even
// when they come from a quoted SQL alias. The Go client's ToStruct also
// matches fields by name inside ARRAY<STRUCT>.
func (q resolvedCodegenQuery) spannerDecoderIssue() *QueryCodegenPlanWarning {
	if !q.spec.isSpannerStructRead() {
		return nil
	}
	if issue := q.spannerResultShapeIssue(); issue != nil {
		return issue
	}
	path := unnamedResultField(q.fields, "")
	if path == "" {
		return nil
	}
	return &QueryCodegenPlanWarning{
		Rule: "unnamed-spanner-result-field", Severity: "error",
		Message: fmt.Sprintf("Spanner result field %s has no decodable name; add an AS alias that does not start with $", path),
	}
}

// spannerResultShapeIssue reports top-level result shapes that Spanner
// rejects at query time: value tables (SELECT AS VALUE or SELECT AS STRUCT as
// the final result), STRUCT-typed columns, and bare STRUCT fields of ARRAY<STRUCT>
// elements. ARRAY<STRUCT> columns, nested ARRAY<STRUCT> fields and
// value tables nested in a subquery remain allowed.
func (q resolvedCodegenQuery) spannerResultShapeIssue() *QueryCodegenPlanWarning {
	if q.valueTable {
		// A value table has one column. Renaming a STRUCT value still returns
		// a STRUCT column, so STRUCT values need their fields flattened.
		advice := "remove AS VALUE and select the value as a named column, for example SELECT expr AS name"
		if len(q.fields) == 1 && q.fields[0].Kind == "STRUCT" && !q.fields[0].Repeated {
			advice = "flatten the STRUCT fields into named columns, for example SELECT v.a AS a, v.b AS b FROM (SELECT AS STRUCT ...) AS v"
		}
		return &QueryCodegenPlanWarning{
			Rule: "unsupported-spanner-result-shape", Severity: "error",
			Message: "Spanner does not return a top-level value table (SELECT AS VALUE or SELECT AS STRUCT); " + advice,
		}
	}
	for i, f := range q.fields {
		if f.Kind != "STRUCT" {
			continue
		}
		column := resultShapeFieldName(f.Name, i, true)
		if !f.Repeated {
			return &QueryCodegenPlanWarning{
				Rule: "unsupported-spanner-result-shape", Severity: "error",
				Message: fmt.Sprintf("Spanner cannot return STRUCT result column %s; select its fields as separate named columns, or return ARRAY(SELECT AS STRUCT ...)", column),
			}
		}
		if path := bareStructInArrayElement(f.Fields, column+"[]."); path != "" {
			return &QueryCodegenPlanWarning{
				Rule: "unsupported-spanner-result-shape", Severity: "error",
				Message: fmt.Sprintf("Spanner cannot return STRUCT field %s directly inside an ARRAY<STRUCT> element; select its fields as separate named element fields, or make it ARRAY(SELECT AS STRUCT ...)", path),
			}
		}
	}
	return nil
}

// bareStructInArrayElement returns the first field of an ARRAY<STRUCT>
// element that is itself a non-repeated STRUCT. A nested ARRAY<STRUCT> field
// is allowed, so its element fields are checked in turn.
func bareStructInArrayElement(fields []goResultField, prefix string) string {
	for i, f := range fields {
		if f.Kind != "STRUCT" {
			continue
		}
		path := prefix + resultShapeFieldName(f.Name, i, false)
		if !f.Repeated {
			return path
		}
		if nested := bareStructInArrayElement(f.Fields, path+"[]."); nested != "" {
			return nested
		}
	}
	return ""
}

// resultShapeFieldName names a field in a shape diagnostic, using its
// 1-based ordinal when Spanner would return it without a name. A name that
// contains path punctuation is quoted, so a field literally named
// "child.with.dot" or "#1" cannot be read as a path or as an ordinal.
func resultShapeFieldName(name string, index int, topLevel bool) string {
	if unnamedSpannerResultName(name, topLevel) {
		return fmt.Sprintf("#%d", index+1)
	}
	if strings.ContainsAny(name, ".[]#`") {
		return quoteGoogleSQLIdent(name)
	}
	return name
}

func unnamedResultField(fields []goResultField, prefix string) string {
	for i, f := range fields {
		// Top-level aliases beginning with $ are internal output names. Nested
		// fields already use the resolved STRUCT type, where a declared field
		// (for example in a CAST) can really be named "$custom".
		if unnamedSpannerResultName(f.Name, prefix == "") {
			return fmt.Sprintf("%s#%d", prefix, i+1)
		}
		if len(f.Fields) > 0 {
			path := prefix + f.Name
			if f.Repeated {
				path += "[]"
			}
			if missing := unnamedResultField(f.Fields, path+"."); missing != "" {
				return missing
			}
		}
	}
	return ""
}

func unnamedSpannerResultName(name string, topLevel bool) bool {
	return name == "" || (topLevel && strings.HasPrefix(name, "$"))
}

// resolveQueryCodegen owns input validation, SQL analysis, DTO merging, write
// planning and package namespace validation for both public entry points.
// Audit-only catalog metadata and warnings remain in the plan projection.
func resolveQueryCodegen(config QueryCodegenConfig, baseDir string) (*resolvedCodegen, error) {
	if len(config.Queries) == 0 && len(config.Writes) == 0 {
		return nil, fmt.Errorf("no queries or writes configured")
	}
	options := GoStructOptions{
		PackageName: config.Package,
		StructName:  "QueryRow",
		Target:      GoStructTarget(strings.ToLower(string(config.Client))),
	}
	if options.Target == "" {
		options.Target = GoStructTargetBoth
	}
	if err := validateGoStructOptions(options); err != nil {
		return nil, err
	}
	schemas, err := queryCodegenSchemas(config)
	if err != nil {
		return nil, err
	}
	structs := map[string][]goResultField{}
	var queries []resolvedCodegenQuery
	var querySpecs []resolvedQuerySpec
	for i, query := range config.Queries {
		if query.Name == "" {
			return nil, fmt.Errorf("query name is required")
		}
		if err := validateQueryCodegenQuery(query); err != nil {
			return nil, err
		}
		query, err := resolveCodegenQuerySQL(schemas, query, baseDir)
		if err != nil {
			return nil, err
		}
		if err := validateQueryCodegenParams(query); err != nil {
			return nil, err
		}
		fields, variants, valueTable, err := analyzeCodegenQuery(schemas, query, baseDir)
		if err != nil {
			return nil, err
		}
		fields, err = applyRequiredFields(fields, query.Required, query.RequiredPolicy)
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", query.Name, err)
		}
		structName := queryResultStructName(query)
		spec, err := newResolvedQuerySpec(schemas, query, structName, i)
		if err != nil {
			return nil, err
		}
		if err := validateUniqueQueryResultFieldNamesAtPath(fields, "", spec.isSpannerStructRead()); err != nil {
			return nil, fmt.Errorf("query %s: %w", query.Name, err)
		}
		item := resolvedCodegenQuery{query: query, fields: fields, variants: variants, spec: spec, valueTable: valueTable}
		merged, err := mergeGoResultFields(structs[structName], fields)
		if err != nil {
			if issue := item.spannerDecoderIssue(); issue != nil {
				return nil, fmt.Errorf("query %s result_struct %s: %s (%w)", query.Name, structName, issue.Message, err)
			}
			return nil, fmt.Errorf("query %s result_struct %s: %w", query.Name, structName, err)
		}
		structs[structName] = merged
		queries = append(queries, item)
		querySpecs = append(querySpecs, spec)
	}
	writeStructFields, writeSpecs, err := planWriteSpecs(schemas, config.Writes, baseDir, structs, options.Target)
	if err != nil {
		return nil, err
	}
	if err := validateGeneratedPackageNamespace(querySpecs, writeSpecs, structs, writeStructFields, options.Target); err != nil {
		return nil, err
	}
	return &resolvedCodegen{
		options: options, schemas: schemas, queries: queries, querySpecs: querySpecs,
		structs: structs, writeSpecs: writeSpecs, writeStructFields: writeStructFields,
	}, nil
}
