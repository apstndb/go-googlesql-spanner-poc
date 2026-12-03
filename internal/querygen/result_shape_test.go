package querygen

import (
	"strings"
	"testing"
)

// rule_severity cannot downgrade generated-reader decoder errors. The v1alpha
// CLI config rejects rules.severity, so this exercises the Go API directly.
func TestDecoderErrorsIgnoreSeverityOverrides(t *testing.T) {
	overrides := map[string]string{
		"unsupported-spanner-result-shape": "warning",
		"unnamed-spanner-result-field":     "warning",
	}
	for _, tc := range []struct{ sql, rule string }{
		{"SELECT STRUCT(1 AS x) AS s", "unsupported-spanner-result-shape"},
		{"SELECT AS VALUE 1", "unsupported-spanner-result-shape"},
		{"SELECT 1", "unnamed-spanner-result-field"},
	} {
		config := QueryCodegenConfig{
			Package:      "db",
			Client:       GoStructTargetBoth,
			RuleSeverity: overrides,
			Queries:      []QueryCodegenQuery{{Name: "Q", SQL: tc.sql, ResultStruct: "R"}},
		}
		plan, err := BuildQueryCodegenPlan(config, "")
		if err != nil {
			t.Fatalf("%s: BuildQueryCodegenPlan() error = %v", tc.sql, err)
		}
		found := false
		for _, w := range plan.Queries[0].Warnings {
			if w.Rule == tc.rule {
				found = true
				if w.Severity != "error" {
					t.Errorf("%s: %s severity = %q, want error", tc.sql, w.Rule, w.Severity)
				}
			}
		}
		if !found {
			t.Errorf("%s: plan warnings %+v lack %s", tc.sql, plan.Queries[0].Warnings, tc.rule)
		}
		if _, err := GenerateQueryCode(config, ""); err == nil || !strings.Contains(err.Error(), "query Q:") {
			t.Errorf("%s: GenerateQueryCode() error = %v, want decoder error", tc.sql, err)
		}
	}
}
