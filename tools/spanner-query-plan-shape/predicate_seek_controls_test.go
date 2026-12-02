package main

import (
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

const predicateSeekControlsDDL = `
CREATE TABLE GuardProbes (
  ProbeId INT64 NOT NULL,
  PartA INT64,
  PartB INT64 NOT NULL,
  PartC INT64 NOT NULL,
  LowC INT64 NOT NULL,
  HighC INT64 NOT NULL,
  Gate BOOL NOT NULL,
  ExtraTag STRING(MAX),
  LabelKey STRING(MAX),
  PartDigest BYTES(32),
) PRIMARY KEY (ProbeId);

CREATE TABLE KeyedEntries (
  PartA INT64 NOT NULL,
  PartB INT64 NOT NULL,
  PartC INT64 NOT NULL,
  Body STRING(MAX),
) PRIMARY KEY (PartA, PartB, PartC);

CREATE TABLE HashedEntries (
  PartDigest BYTES(32) NOT NULL,
  PartB INT64 NOT NULL,
  PartC INT64 NOT NULL,
  Body STRING(MAX),
) PRIMARY KEY (PartDigest, PartB, PartC);

CREATE TABLE OptionalRecords (
  RecId INT64 NOT NULL,
  LabelKey STRING(MAX),
  Slot INT64 NOT NULL,
  Metric INT64,
  FloorSlot INT64 NOT NULL,
  CeilSlot INT64 NOT NULL,
) PRIMARY KEY (RecId);

CREATE INDEX OptionalRecordsByLabelSlot ON OptionalRecords(LabelKey, Slot);
CREATE NULL_FILTERED INDEX OptionalRecordsByPresentLabelSlot ON OptionalRecords(LabelKey, Slot);
CREATE INDEX OptionalRecordsByMetric ON OptionalRecords(Metric);
CREATE NULL_FILTERED INDEX OptionalRecordsByPresentMetric ON OptionalRecords(Metric);

CREATE TABLE IntervalSpans (
  SpanId INT64 NOT NULL,
  BucketDigest BYTES(32) NOT NULL,
  StartVal INT64 NOT NULL,
  EndVal INT64,
  Note STRING(MAX),
) PRIMARY KEY (SpanId);

CREATE INDEX IntervalSpansByBounds ON IntervalSpans(StartVal, EndVal);
CREATE INDEX IntervalSpansByDigestBounds ON IntervalSpans(BucketDigest, StartVal, EndVal);
`

var predicateSeekControlQueries = []queryCase{
	// Correlated outer guards: vary key prefix width, extra outer guards, trailing key range,
	// batch mode, computed/stored hash prefixes, and nullable secondary-index lookups.
	{
		Label: "correlated-guard/prefix-1-bare",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA`,
	},
	{
		Label: "correlated-guard/prefix-1-gate",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND p.Gate`,
	},
	{
		Label: "correlated-guard/prefix-2-bare",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB`,
	},
	{
		Label: "correlated-guard/prefix-2-gate",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND p.Gate`,
	},
	{
		Label: "correlated-guard/prefix-2-gate-batched",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=TRUE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND p.Gate`,
	},
	{
		Label: "correlated-guard/prefix-3-full-gate",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND e.PartC = p.PartC AND p.Gate`,
	},
	{
		Label: "correlated-guard/prefix-2-extra-guard",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND p.Gate AND p.ExtraTag IS NOT NULL`,
	},
	{
		Label: "correlated-guard/prefix-2-outer-null-guards",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND p.PartA IS NOT NULL AND p.ExtraTag IS NOT NULL`,
	},
	{
		Label: "correlated-guard/prefix-1-range-gated",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB >= p.PartB AND p.Gate`,
	},
	{
		Label: "correlated-guard/prefix-2-range-bare",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND e.PartC >= p.LowC AND e.PartC < p.HighC`,
	},
	{
		Label: "correlated-guard/prefix-2-range-gated",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND e.PartC >= p.LowC AND e.PartC < p.HighC AND p.Gate AND p.ExtraTag IS NOT NULL`,
	},
	{
		Label: "correlated-guard/hash-computed-gated",
		SQL:   `SELECT p.ProbeId, h.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} HashedEntries AS h ON h.PartDigest = SHA256(CAST(p.PartB AS STRING)) AND h.PartB = p.PartB AND p.Gate`,
	},
	{
		Label: "correlated-guard/hash-stored-gated",
		SQL:   `SELECT p.ProbeId, h.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} HashedEntries AS h ON h.PartDigest = p.PartDigest AND h.PartB = p.PartB AND p.Gate`,
	},
	{
		Label: "correlated-guard/nullable-index-gated",
		SQL:   `SELECT p.ProbeId, r.RecId FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} AS r ON r.LabelKey = p.LabelKey AND p.Gate`,
	},
	{
		Label: "correlated-guard/nullable-index-not-null-gated",
		SQL:   `SELECT p.ProbeId, r.RecId FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} AS r ON r.LabelKey = p.LabelKey AND p.LabelKey IS NOT NULL AND p.Gate`,
	},

	// Nullable IS NULL under SEEKABLE_KEY_SIZE=0, with omitted/size-1, composite trailing equality/range,
	// and IS NOT DISTINCT FROM controls.
	{
		Label: "nullable-is-null/metric-omitted",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric} WHERE Metric IS NULL`,
	},
	{
		Label: "nullable-is-null/metric-size-0",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric, SEEKABLE_KEY_SIZE=0} WHERE Metric IS NULL`,
	},
	{
		Label: "nullable-is-null/metric-size-1",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric, SEEKABLE_KEY_SIZE=1} WHERE Metric IS NULL`,
	},
	{
		Label: "nullable-is-null/composite-prefix-omitted",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} WHERE LabelKey IS NULL`,
	},
	{
		Label: "nullable-is-null/composite-prefix-size-0",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot, SEEKABLE_KEY_SIZE=0} WHERE LabelKey IS NULL`,
	},
	{
		Label:  "nullable-is-null/composite-eq-size-0",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot, SEEKABLE_KEY_SIZE=0} WHERE LabelKey IS NULL AND Slot = @slot`,
		Params: map[string]interface{}{"slot": int64(10)},
	},
	{
		Label:  "nullable-is-null/composite-range-omitted",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} WHERE LabelKey IS NULL AND Slot >= @lo AND Slot < @hi`,
		Params: map[string]interface{}{"lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "nullable-is-null/composite-range-size-0",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot, SEEKABLE_KEY_SIZE=0} WHERE LabelKey IS NULL AND Slot >= @lo AND Slot < @hi`,
		Params: map[string]interface{}{"lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "nullable-is-null/null-safe-param-size-0",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric, SEEKABLE_KEY_SIZE=0} WHERE Metric IS NOT DISTINCT FROM @metric`,
		Params: map[string]interface{}{"metric": spanner.NullInt64{}},
	},

	// Bounded vs unbounded inequality across nullable secondary indexes, NULL_FILTERED indexes,
	// NOT NULL primary keys, and SHA256 hashed prefixes.
	{
		Label:  "inequality-bounds/nullable-lower-unbounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric} WHERE Metric < @hi`,
		Params: map[string]interface{}{"hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/nullable-upper-unbounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric} WHERE Metric > @lo`,
		Params: map[string]interface{}{"lo": int64(10)},
	},
	{
		Label:  "inequality-bounds/nullable-bounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric} WHERE Metric >= @lo AND Metric < @hi`,
		Params: map[string]interface{}{"lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/nullable-bounded-size-0",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByMetric, SEEKABLE_KEY_SIZE=0} WHERE Metric >= @lo AND Metric < @hi`,
		Params: map[string]interface{}{"lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/null-filtered-lower-unbounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByPresentMetric} WHERE Metric < @hi`,
		Params: map[string]interface{}{"hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/null-filtered-upper-unbounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByPresentMetric} WHERE Metric > @lo`,
		Params: map[string]interface{}{"lo": int64(10)},
	},
	{
		Label:  "inequality-bounds/null-filtered-bounded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByPresentMetric} WHERE Metric >= @lo AND Metric < @hi`,
		Params: map[string]interface{}{"lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/not-null-lower-unbounded",
		SQL:    `SELECT PartC FROM KeyedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartA = @a AND PartB = @b AND PartC < @hi`,
		Params: map[string]interface{}{"a": int64(1), "b": int64(10), "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/not-null-upper-unbounded",
		SQL:    `SELECT PartC FROM KeyedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartA = @a AND PartB = @b AND PartC > @lo`,
		Params: map[string]interface{}{"a": int64(1), "b": int64(10), "lo": int64(10)},
	},
	{
		Label:  "inequality-bounds/not-null-bounded",
		SQL:    `SELECT PartC FROM KeyedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartA = @a AND PartB = @b AND PartC >= @lo AND PartC < @hi`,
		Params: map[string]interface{}{"a": int64(1), "b": int64(10), "lo": int64(10), "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/hash-lower-unbounded",
		SQL:    `SELECT PartB FROM HashedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartDigest = SHA256(@key) AND PartB < @hi`,
		Params: map[string]interface{}{"key": "k1", "hi": int64(30)},
	},
	{
		Label:  "inequality-bounds/hash-bounded",
		SQL:    `SELECT PartB FROM HashedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartDigest = SHA256(@key) AND PartB >= @lo AND PartB < @hi`,
		Params: map[string]interface{}{"key": "k1", "lo": int64(10), "hi": int64(30)},
	},

	// Cross-column BETWEEN versus explicit conjunction expansion, with hash and nullable controls.
	{
		Label:  "cross-between/probe-bounds-between",
		SQL:    `SELECT SpanId FROM IntervalSpans@{FORCE_INDEX=IntervalSpansByBounds} WHERE @probe BETWEEN StartVal AND EndVal`,
		Params: map[string]interface{}{"probe": int64(25)},
	},
	{
		Label:  "cross-between/probe-bounds-expanded",
		SQL:    `SELECT SpanId FROM IntervalSpans@{FORCE_INDEX=IntervalSpansByBounds} WHERE StartVal <= @probe AND @probe <= EndVal`,
		Params: map[string]interface{}{"probe": int64(25)},
	},
	{
		Label:  "cross-between/hash-probe-bounds-between",
		SQL:    `SELECT SpanId FROM IntervalSpans@{FORCE_INDEX=IntervalSpansByDigestBounds} WHERE BucketDigest = SHA256(@bucket) AND @probe BETWEEN StartVal AND EndVal`,
		Params: map[string]interface{}{"bucket": "b1", "probe": int64(25)},
	},
	{
		Label:  "cross-between/hash-probe-bounds-expanded",
		SQL:    `SELECT SpanId FROM IntervalSpans@{FORCE_INDEX=IntervalSpansByDigestBounds} WHERE BucketDigest = SHA256(@bucket) AND StartVal <= @probe AND @probe <= EndVal`,
		Params: map[string]interface{}{"bucket": "b1", "probe": int64(25)},
	},
	{
		Label:  "cross-between/row-columns-between",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} WHERE LabelKey = @label AND Slot BETWEEN FloorSlot AND CeilSlot`,
		Params: map[string]interface{}{"label": "alpha"},
	},
	{
		Label:  "cross-between/row-columns-expanded",
		SQL:    `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByLabelSlot} WHERE LabelKey = @label AND Slot >= FloorSlot AND Slot <= CeilSlot`,
		Params: map[string]interface{}{"label": "alpha"},
	},
	{
		Label: "cross-between/correlated-bounds-between",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND e.PartC BETWEEN p.LowC AND p.HighC AND p.Gate`,
	},
	{
		Label: "cross-between/correlated-bounds-expanded",
		SQL:   `SELECT p.ProbeId, e.PartC FROM GuardProbes AS p JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyedEntries AS e ON e.PartA = p.PartA AND e.PartB = p.PartB AND e.PartC >= p.LowC AND e.PartC <= p.HighC AND p.Gate`,
	},
	{
		Label:  "cross-between/composite-key-columns-between",
		SQL:    `SELECT PartA, PartB, PartC FROM KeyedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartA = @a AND PartB BETWEEN PartA AND PartC`,
		Params: map[string]interface{}{"a": int64(20)},
	},
	{
		Label:  "cross-between/composite-key-columns-expanded",
		SQL:    `SELECT PartA, PartB, PartC FROM KeyedEntries@{FORCE_INDEX=_BASE_TABLE} WHERE PartA = @a AND PartB >= PartA AND PartB <= PartC`,
		Params: map[string]interface{}{"a": int64(20)},
	},
}

// predicateSeekRejectedQueries cover NULL_FILTERED index hints with IS NULL predicates
// under SEEKABLE_KEY_SIZE=0, which Spanner rejects because NULL entries are absent from
// the forced index regardless of the requested seekable key size.
var predicateSeekRejectedQueries = []queryCase{
	{
		Label: "nullable-is-null/null-filtered-metric-size-0",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByPresentMetric, SEEKABLE_KEY_SIZE=0} WHERE Metric IS NULL`,
	},
	{
		Label: "nullable-is-null/null-filtered-composite-size-0",
		SQL:   `SELECT RecId FROM OptionalRecords@{FORCE_INDEX=OptionalRecordsByPresentLabelSlot, SEEKABLE_KEY_SIZE=0} WHERE LabelKey IS NULL`,
	},
}

var predicateSeekBetweenPairs = [][2]string{
	{"cross-between/probe-bounds-between", "cross-between/probe-bounds-expanded"},
	{"cross-between/hash-probe-bounds-between", "cross-between/hash-probe-bounds-expanded"},
	{"cross-between/row-columns-between", "cross-between/row-columns-expanded"},
	{"cross-between/correlated-bounds-between", "cross-between/correlated-bounds-expanded"},
	{"cross-between/composite-key-columns-between", "cross-between/composite-key-columns-expanded"},
}

func TestPredicateSeekControlCases(t *testing.T) {
	ddls, err := parseBuiltInDDLs("predicate-seek-controls.sql", predicateSeekControlsDDL)
	if err != nil {
		t.Fatalf("parseBuiltInDDLs() error = %v", err)
	}
	joinedDDL := strings.Join(ddls, "\n")
	for _, want := range []string{
		"CREATE TABLE GuardProbes",
		"CREATE TABLE KeyedEntries",
		"CREATE TABLE HashedEntries",
		"CREATE TABLE OptionalRecords",
		"CREATE INDEX OptionalRecordsByLabelSlot",
		"CREATE NULL_FILTERED INDEX OptionalRecordsByPresentLabelSlot",
		"CREATE INDEX OptionalRecordsByMetric",
		"CREATE NULL_FILTERED INDEX OptionalRecordsByPresentMetric",
		"CREATE TABLE IntervalSpans",
		"CREATE INDEX IntervalSpansByBounds",
		"CREATE INDEX IntervalSpansByDigestBounds",
	} {
		if !strings.Contains(joinedDDL, want) {
			t.Errorf("predicateSeekControlsDDL missing %q", want)
		}
	}

	allQueries := slices.Concat(predicateSeekControlQueries, predicateSeekRejectedQueries)
	byLabel := make(map[string]queryCase, len(allQueries))
	familyCounts := map[string]int{}
	for _, query := range allQueries {
		if query.Label == "" {
			t.Fatal("predicate seek control query has empty label")
		}
		if _, dup := byLabel[query.Label]; dup {
			t.Fatalf("duplicate predicate seek control label %q", query.Label)
		}
		byLabel[query.Label] = query
		prefix, _, ok := strings.Cut(query.Label, "/")
		if !ok {
			t.Fatalf("label %q lacks family prefix", query.Label)
		}
		familyCounts[prefix]++

		stmt, err := memefish.ParseStatement(query.Label, query.SQL)
		if err != nil {
			t.Fatalf("ParseStatement(%s) error = %v\nSQL: %s", query.Label, err, query.SQL)
		}
		var astParams []string
		ast.Inspect(stmt, func(node ast.Node) bool {
			if param, ok := node.(*ast.Param); ok {
				astParams = append(astParams, param.Name)
			}
			return true
		})
		slices.Sort(astParams)
		astParams = slices.Compact(astParams)

		var boundParams []string
		for name := range query.Params {
			boundParams = append(boundParams, name)
		}
		slices.Sort(boundParams)
		if !slices.Equal(astParams, boundParams) {
			t.Errorf("%s parameter mismatch: SQL uses %v, Params binds %v", query.Label, astParams, boundParams)
		}
	}

	for _, family := range []string{"correlated-guard", "nullable-is-null", "inequality-bounds", "cross-between"} {
		if familyCounts[family] == 0 {
			t.Errorf("family %q has zero cases", family)
		}
	}

	for _, pair := range predicateSeekBetweenPairs {
		betweenCase, okA := byLabel[pair[0]]
		expandedCase, okB := byLabel[pair[1]]
		if !okA || !okB {
			t.Fatalf("missing BETWEEN pair %v", pair)
		}
		if !strings.Contains(strings.ToUpper(betweenCase.SQL), " BETWEEN ") {
			t.Errorf("%s SQL does not contain BETWEEN: %s", pair[0], betweenCase.SQL)
		}
		if strings.Contains(strings.ToUpper(expandedCase.SQL), " BETWEEN ") {
			t.Errorf("%s SQL unexpectedly contains BETWEEN: %s", pair[1], expandedCase.SQL)
		}
	}
}
