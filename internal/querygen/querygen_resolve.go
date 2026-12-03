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
}

// Spanner omits dollar-prefixed output names from result metadata, even
// when they come from a quoted SQL alias. The Go client's ToStruct also
// matches fields by name inside ARRAY<STRUCT>.
func (q resolvedCodegenQuery) spannerDecoderIssue() *QueryCodegenPlanWarning {
	if !q.spec.isSpannerStructRead() {
		return nil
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
		fields, variants, err := analyzeCodegenQuery(schemas, query, baseDir)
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
		item := resolvedCodegenQuery{query: query, fields: fields, variants: variants, spec: spec}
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
