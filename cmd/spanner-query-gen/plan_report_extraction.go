package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"unicode"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

// The extractor attests to locations and fidelity. Target identity and the submitted SQL or template digest
// are checked locally. Gaps are independent of plan collection and contract outcomes.
type extractionManifest struct {
	Version    string      `json:"version"`
	Origins    []sqlOrigin `json:"origins,omitempty"`
	Unanalysed []sourceGap `json:"unanalysed,omitempty"`
}

type extractionEvidence struct {
	extractionManifest
	Attestation    string `json:"attestation"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

type sourceLocation struct {
	Source string       `json:"source"`
	Lines  *sourceLines `json:"lines,omitempty"`
}

type sourceLines struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type sqlOrigin struct {
	sourceLocation
	TargetID       string `json:"target_id"`
	SQLSHA256      string `json:"sql_sha256,omitempty"`
	TemplateSHA256 string `json:"template_sha256,omitempty"`
	Fidelity       string `json:"fidelity"`
	Reason         string `json:"reason,omitempty"`
}

type sourceGap struct {
	sourceLocation
	Reason string `json:"reason"`
}

func (l sourceLocation) validate() error {
	if strings.TrimSpace(l.Source) != l.Source || l.Source == "" || l.Source == "." || !fs.ValidPath(l.Source) || strings.ContainsAny(l.Source, "\\:") || strings.IndexFunc(l.Source, unicode.IsControl) >= 0 {
		return fmt.Errorf("source must be a relative logical path")
	}
	if l.Lines != nil && (l.Lines.Start < 1 || l.Lines.End < l.Lines.Start) {
		return fmt.Errorf("invalid inclusive line range in %q", l.Source)
	}
	return nil
}

// encoding/json accepts duplicate members and case-insensitive struct fields.
// Check every object before accepting a caller's attestation.
func checkExtractionKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	var seen map[string]bool
	if tok == json.Delim('{') {
		seen = map[string]bool{}
	}
	for dec.More() {
		if seen != nil {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || strings.ToLower(name) != name || seen[name] {
				return fmt.Errorf("duplicate or noncanonical extraction field %q", key)
			}
			seen[name] = true
		}
		if err := checkExtractionKeys(dec); err != nil {
			return err
		}
	}
	// Check presence as well as decoded values. A JSON null or empty string
	// otherwise looks like an omitted optional digest in sqlOrigin.
	if seen["sql_sha256"] && seen["template_sha256"] {
		return fmt.Errorf("extraction origin cannot have both sql_sha256 and template_sha256")
	}
	_, err = dec.Token()
	return err
}

func readExtractionManifest(baseDir, file string, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) (*extractionEvidence, error) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(resolveOutputPath(baseDir, file))
	if err != nil {
		return nil, err
	}
	var m extractionManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("extraction manifest: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("extraction manifest: expected one JSON document")
	}
	if err := checkExtractionKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return nil, err
	}
	if m.Version != "v1alpha1" || len(m.Origins)+len(m.Unanalysed) == 0 {
		return nil, fmt.Errorf("extraction manifest requires version v1alpha1 and at least one origin or unanalysed location")
	}
	queries := queryCodegenQueriesByName(config.Queries)
	digests := map[string]string{}
	for _, q := range querygen.ExpandPlanReportQueries(plan.Queries) {
		target, _ := initialReportQuery(q, planReportConfigQuery(queries, q))
		if strings.TrimSpace(target.SQL) != "" {
			digests[target.TargetID] = target.SQLSHA256
		}
	}
	templateDigests := map[string]string{}
	for _, q := range plan.Queries {
		configQuery := planReportConfigQuery(queries, q)
		if len(q.Variants) > 0 && q.PlanningError == "" && strings.TrimSpace(configQuery.SQL) != "" &&
			planReportFederatedQueryIsZero(configQuery.Federated) {
			templateDigests[planReportTargetID(q.Name, q.ReportScope)] = planReportDigest(configQuery.SQL)
		}
	}
	type originKey struct {
		target   string
		template bool
	}
	seen := map[originKey]bool{}
	for _, o := range m.Origins {
		if err := o.validate(); err != nil {
			return nil, err
		}
		isTemplate := o.TemplateSHA256 != ""
		if isTemplate == (o.SQLSHA256 != "") {
			return nil, fmt.Errorf("extraction target %q requires exactly one of sql_sha256 and template_sha256", o.TargetID)
		}
		key := originKey{target: o.TargetID, template: isTemplate}
		if seen[key] {
			return nil, fmt.Errorf("duplicate extraction target %q", o.TargetID)
		}
		seen[key] = true
		if isTemplate {
			if templateDigests[o.TargetID] != o.TemplateSHA256 {
				return nil, fmt.Errorf("extraction target or template digest does not match: %q", o.TargetID)
			}
		} else if digests[o.TargetID] != o.SQLSHA256 {
			return nil, fmt.Errorf("extraction target or SQL digest does not match: %q", o.TargetID)
		}
		if o.Reason != "" && strings.TrimSpace(o.Reason) == "" {
			return nil, fmt.Errorf("empty extraction reason for %q", o.TargetID)
		}
		switch o.Fidelity {
		case "verbatim", "enumerated":
		case "substituted":
			if strings.TrimSpace(o.Reason) == "" {
				return nil, fmt.Errorf("substituted target %q requires a reason", o.TargetID)
			}
		default:
			return nil, fmt.Errorf("invalid extraction fidelity %q", o.Fidelity)
		}
	}
	for _, gap := range m.Unanalysed {
		if err := gap.validate(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(gap.Reason) == "" {
			return nil, fmt.Errorf("unanalysed source %q requires a reason", gap.Source)
		}
	}
	return &extractionEvidence{extractionManifest: m, Attestation: "caller", ManifestSHA256: planReportDigest(string(data))}, nil
}

func (l sourceLocation) String() string {
	if l.Lines == nil {
		return fmt.Sprintf("%q (whole source)", l.Source)
	}
	return fmt.Sprintf("%q lines %d–%d", l.Source, l.Lines.Start, l.Lines.End)
}

func (m extractionEvidence) markdown(b *strings.Builder) {
	b.WriteString("## Caller-declared SQL extraction\n\n")
	fmt.Fprintf(b, "Manifest SHA-256: `%s`\n\n", m.ManifestSHA256)
	for _, o := range m.Origins {
		scope := ""
		if o.TemplateSHA256 != "" {
			scope = " (SQL template)"
		}
		fmt.Fprintf(b, "    %q%s: %s, %s", o.TargetID, scope, o.Fidelity, o.sourceLocation)
		if o.Reason != "" {
			fmt.Fprintf(b, " (%q)", o.Reason)
		}
		b.WriteByte('\n')
	}
	for _, g := range m.Unanalysed {
		fmt.Fprintf(b, "    Unanalysed: %s (%q)\n", g.sourceLocation, g.Reason)
	}
	b.WriteByte('\n')
}

func extractionSchema() map[string]interface{} {
	pos := map[string]interface{}{"type": "integer", "minimum": 1}
	lines := objectSchema([]interface{}{"start", "end"}, map[string]interface{}{"start": pos, "end": pos})
	origin := objectSchema([]interface{}{"target_id", "fidelity", "source"}, map[string]interface{}{
		"target_id":       targetIDSchema("Expanded target or registered template."),
		"template_sha256": patternStringSchema("^[0-9a-f]{64}$", "Digest of the configured SQL template before variant expansion."),
		"sql_sha256":      patternStringSchema("^[0-9a-f]{64}$", "Digest of the report SQL."),
		"fidelity":        enumSchema([]interface{}{"verbatim", "enumerated", "substituted"}, "Caller-declared fidelity."), "source": stringSchema("Logical source path."), "lines": lines, "reason": stringSchema("Extraction note.")})
	origin["oneOf"] = []map[string]any{{"required": []string{"sql_sha256"}}, {"required": []string{"template_sha256"}}}
	origin["if"] = map[string]any{"properties": map[string]any{"fidelity": map[string]any{"const": "substituted"}}}
	origin["then"] = map[string]any{"required": []string{"reason"}}
	gap := objectSchema([]interface{}{"source", "reason"}, map[string]interface{}{"source": stringSchema("Logical source path."), "lines": lines, "reason": stringSchema("Reason for missing coverage.")})
	// Independent extraction sites can report identical whole-source gaps.
	gaps := map[string]any{"type": "array", "minItems": 1, "items": gap}
	schema := objectSchema([]interface{}{"version", "attestation", "manifest_sha256"}, map[string]interface{}{"attestation": map[string]interface{}{"const": "caller"}, "manifest_sha256": patternStringSchema("^[0-9a-f]{64}$", "Digest of the supplied manifest bytes."), "version": map[string]interface{}{"const": "v1alpha1"}, "origins": arraySchema(origin), "unanalysed": gaps})
	schema["anyOf"] = []map[string]any{{"required": []string{"origins"}}, {"required": []string{"unanalysed"}}}
	return schema
}
