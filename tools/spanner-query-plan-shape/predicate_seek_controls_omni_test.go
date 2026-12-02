//go:build integration && omni

package main

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var predicateSeekSampleVersions = []int{1, 5, latestOptimizerVersion}

func TestIntegrationPredicateSeekControlsOnOmni(t *testing.T) {
	ddls, err := parseBuiltInDDLs("predicate-seek-controls.sql", predicateSeekControlsDDL)
	if err != nil {
		t.Fatalf("parseBuiltInDDLs() error = %v", err)
	}
	clients := openOmniClients(t, ddls)
	seedPredicateSeekControls(t, clients.Client)

	byLabel := make(map[string]queryCase, len(predicateSeekControlQueries))
	for _, q := range predicateSeekControlQueries {
		byLabel[q.Label] = q
	}

	t.Run("rejected null-filtered is-null hints", func(t *testing.T) {
		for _, rejected := range predicateSeekRejectedQueries {
			for _, version := range predicateSeekSampleVersions {
				versioned := rejected
				versioned.SQL = withOptimizerVersionStatementHint(rejected.SQL, version)
				_, err := analyzePlan(t.Context(), clients.Client, versioned)
				if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "filters nulls") {
					t.Errorf("AnalyzeQuery(%s, v%d) error = %v, want InvalidArgument mentioning filters nulls", rejected.Label, version, err)
				}
			}
		}
	})

	plansByVersion := make(map[int]map[string]*spannerpb.QueryPlan, len(predicateSeekSampleVersions))
	for _, version := range predicateSeekSampleVersions {
		versionPlans := make(map[string]*spannerpb.QueryPlan, len(predicateSeekControlQueries))
		for _, query := range predicateSeekControlQueries {
			versioned := query
			versioned.SQL = withOptimizerVersionStatementHint(query.SQL, version)
			plan, err := analyzePlan(t.Context(), clients.Client, versioned)
			if err != nil {
				t.Fatalf("AnalyzeQuery(%s, v%d) error = %v", query.Label, version, err)
			}
			versionPlans[query.Label] = plan
		}
		plansByVersion[version] = versionPlans
	}

	t.Run("correlated outer guards", func(t *testing.T) {
		for _, version := range predicateSeekSampleVersions {
			plans := plansByVersion[version]
			for _, tc := range []struct {
				label, target, size string
				seekCols, resCols   []string
			}{
				{"correlated-guard/prefix-1-bare", "KeyedEntries", "0", []string{"PartA"}, nil},
				{"correlated-guard/prefix-1-gate", "KeyedEntries", "0", []string{"PartA"}, nil},
				{"correlated-guard/prefix-2-bare", "KeyedEntries", "0", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-2-gate", "KeyedEntries", "0", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-2-gate-batched", "KeyedEntries", "0", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-3-full-gate", "KeyedEntries", "0", []string{"PartA", "PartB", "PartC"}, nil},
				{"correlated-guard/prefix-2-extra-guard", "KeyedEntries", "0", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-2-outer-null-guards", "KeyedEntries", "0", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-1-range-gated", "KeyedEntries", "2", []string{"PartA", "PartB"}, nil},
				{"correlated-guard/prefix-2-range-bare", "KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil},
				{"correlated-guard/prefix-2-range-gated", "KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil},
				{"correlated-guard/hash-computed-gated", "HashedEntries", "2", []string{"PartB", "PartDigest"}, nil},
				{"correlated-guard/hash-stored-gated", "HashedEntries", "0", []string{"PartB", "PartDigest"}, nil},
				{"correlated-guard/nullable-index-gated", "OptionalRecordsByLabelSlot", "0", []string{"LabelKey"}, []string{"LabelKey"}},
			} {
				assertPredicateControlPath(t, tc.label, version, plans[tc.label], tc.target, tc.size, tc.seekCols, tc.resCols)
			}

			// Adding an outer IS NOT NULL guard on the nullable join key stays at size 0 in v1 and v5,
			// but v9 pushes ISNOTNULL($LabelKey) into the inner Seek Condition and reports size 2.
			wantNotNullSize := "0"
			if version == latestOptimizerVersion {
				wantNotNullSize = "2"
			}
			notNullPlan := plans["correlated-guard/nullable-index-not-null-gated"]
			assertPredicateControlPath(t, "correlated-guard/nullable-index-not-null-gated", version, notNullPlan,
				"OptionalRecordsByLabelSlot", wantNotNullSize, []string{"LabelKey"}, []string{"LabelKey"})
			if version == latestOptimizerVersion {
				assertConditionContains(t, notNullPlan, "Scan", "Seek Condition", "ISNOTNULL($LabelKey)")
			}
		}

		computedRows, computedSeeks := profileScanStats(t, clients.Client, byLabel["correlated-guard/hash-computed-gated"], "HashedEntries")
		storedRows, storedSeeks := profileScanStats(t, clients.Client, byLabel["correlated-guard/hash-stored-gated"], "HashedEntries")
		if computedRows != 6 || storedRows != 6 || computedSeeks != 3 || storedSeeks != -1 {
			t.Errorf("hash lookup scanned rows/seeks: computed %d/%d (want 6/3), stored %d/%d (want 6/omitted)", computedRows, computedSeeks, storedRows, storedSeeks)
		}
		bareScanned, _ := profileScanStats(t, clients.Client, byLabel["correlated-guard/nullable-index-gated"], "OptionalRecordsByLabelSlot")
		guardedScanned, guardedSeeks := profileScanStats(t, clients.Client, byLabel["correlated-guard/nullable-index-not-null-gated"], "OptionalRecordsByLabelSlot")
		if bareScanned != 7 || guardedScanned != 4 || guardedSeeks != 2 {
			t.Errorf("nullable correlated guard scan stats: bare scanned=%d (want 7), not-null guarded scanned=%d seeks=%d (want 4, 2)",
				bareScanned, guardedScanned, guardedSeeks)
		}
	})

	t.Run("nullable is-null forced size zero", func(t *testing.T) {
		// Under SEEKABLE_KEY_SIZE=0, literal IS NULL predicates leave Scan with no Seek Condition
		// and move to Residual Condition while retaining ISNULL(...) in Split Range; by contrast,
		// parameterized IS NOT DISTINCT FROM @metric keeps its Seek Condition at size 0.
		for _, version := range predicateSeekSampleVersions {
			plans := plansByVersion[version]
			for _, tc := range []struct {
				label, target, size string
				seekCols, resCols   []string
			}{
				{"nullable-is-null/metric-omitted", "OptionalRecordsByMetric", "1", []string{"Metric"}, nil},
				{"nullable-is-null/metric-size-0", "OptionalRecordsByMetric", "0", nil, []string{"Metric"}},
				{"nullable-is-null/metric-size-1", "OptionalRecordsByMetric", "1", []string{"Metric"}, nil},
				{"nullable-is-null/composite-prefix-omitted", "OptionalRecordsByLabelSlot", "1", []string{"LabelKey"}, nil},
				{"nullable-is-null/composite-prefix-size-0", "OptionalRecordsByLabelSlot", "0", nil, []string{"LabelKey"}},
				{"nullable-is-null/composite-eq-size-0", "OptionalRecordsByLabelSlot", "0", nil, []string{"LabelKey", "Slot"}},
				{"nullable-is-null/composite-range-omitted", "OptionalRecordsByLabelSlot", "2", []string{"LabelKey", "Slot"}, nil},
				{"nullable-is-null/composite-range-size-0", "OptionalRecordsByLabelSlot", "0", nil, []string{"LabelKey", "Slot"}},
				{"nullable-is-null/null-safe-param-size-0", "OptionalRecordsByMetric", "0", []string{"Metric"}, nil},
			} {
				assertPredicateControlPath(t, tc.label, version, plans[tc.label], tc.target, tc.size, tc.seekCols, tc.resCols)
			}
			assertCondition(t, plans["nullable-is-null/metric-size-0"], "Distributed Union", "Split Range", "ISNULL($Metric)")
			assertCondition(t, plans["nullable-is-null/null-safe-param-size-0"], "Scan", "Seek Condition", "IS_NOT_DISTINCT_FROM($Metric, @metric)")
		}

		// Even with Scan Seek Condition absent at size 0, the bounded Split Range scans only matching NULL prefix entries.
		if scanned, seeks := profileScanStats(t, clients.Client, byLabel["nullable-is-null/metric-size-0"], "OptionalRecordsByMetric"); scanned != 2 || seeks != -1 {
			t.Errorf("metric-size-0 scan stats: scanned=%d seeks=%d, want scanned=2 and omitted Seek Count (-1)", scanned, seeks)
		}
		if scanned, _ := profileScanStats(t, clients.Client, byLabel["nullable-is-null/composite-range-size-0"], "OptionalRecordsByLabelSlot"); scanned != 2 {
			t.Errorf("composite-range-size-0 scanned_rows = %d, want 2", scanned)
		}
	})

	t.Run("bounded and unbounded inequalities", func(t *testing.T) {
		for _, version := range predicateSeekSampleVersions {
			plans := plansByVersion[version]
			for _, tc := range []struct {
				label, target, size string
				seekCols, resCols   []string
			}{
				{"inequality-bounds/nullable-lower-unbounded", "OptionalRecordsByMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/nullable-upper-unbounded", "OptionalRecordsByMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/nullable-bounded", "OptionalRecordsByMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/nullable-bounded-size-0", "OptionalRecordsByMetric", "0", nil, []string{"Metric"}},
				{"inequality-bounds/null-filtered-lower-unbounded", "OptionalRecordsByPresentMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/null-filtered-upper-unbounded", "OptionalRecordsByPresentMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/null-filtered-bounded", "OptionalRecordsByPresentMetric", "1", []string{"Metric"}, nil},
				{"inequality-bounds/not-null-lower-unbounded", "KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil},
				{"inequality-bounds/not-null-upper-unbounded", "KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil},
				{"inequality-bounds/not-null-bounded", "KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil},
				{"inequality-bounds/hash-lower-unbounded", "HashedEntries", "2", []string{"PartB", "PartDigest"}, nil},
				{"inequality-bounds/hash-bounded", "HashedEntries", "2", []string{"PartB", "PartDigest"}, nil},
			} {
				assertPredicateControlPath(t, tc.label, version, plans[tc.label], tc.target, tc.size, tc.seekCols, tc.resCols)
			}
		}

		// Lower-unbounded (< @hi) on the regular nullable index skips the 2 NULL index entries (scanning 3, not 5).
		if scanned, seeks := profileScanStats(t, clients.Client, byLabel["inequality-bounds/nullable-lower-unbounded"], "OptionalRecordsByMetric"); scanned != 3 || seeks != 1 {
			t.Errorf("nullable-lower-unbounded scan stats: scanned=%d seeks=%d, want 3 and 1", scanned, seeks)
		}
	})

	t.Run("cross-column between vs expansion", func(t *testing.T) {
		// Spanner retains BETWEEN(...) as an atomic predicate rather than decomposing it into
		// separate >= and <= conjuncts before seek extraction, causing plan-shape divergence
		// whenever only one endpoint of BETWEEN can bound the index prefix.
		for _, version := range predicateSeekSampleVersions {
			plans := plansByVersion[version]

			assertPredicateControlPath(t, "cross-between/probe-bounds-between", version, plans["cross-between/probe-bounds-between"],
				"IntervalSpansByBounds", "0", nil, []string{"EndVal", "StartVal"})
			assertPredicateControlPath(t, "cross-between/hash-probe-bounds-between", version, plans["cross-between/hash-probe-bounds-between"],
				"IntervalSpansByDigestBounds", "0", []string{"BucketDigest"}, []string{"EndVal", "StartVal"})

			if version < latestOptimizerVersion {
				assertPredicateControlPath(t, "cross-between/probe-bounds-expanded", version, plans["cross-between/probe-bounds-expanded"],
					"IntervalSpansByBounds", "2", []string{"EndVal", "StartVal"}, nil)
				assertPredicateControlPath(t, "cross-between/hash-probe-bounds-expanded", version, plans["cross-between/hash-probe-bounds-expanded"],
					"IntervalSpansByDigestBounds", "3", []string{"BucketDigest", "EndVal", "StartVal"}, nil)
				assertPredicateControlPath(t, "cross-between/composite-key-columns-between", version, plans["cross-between/composite-key-columns-between"],
					"KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil)
				assertPredicateControlPath(t, "cross-between/composite-key-columns-expanded", version, plans["cross-between/composite-key-columns-expanded"],
					"KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil)
			} else {
				assertPredicateControlPath(t, "cross-between/probe-bounds-expanded", version, plans["cross-between/probe-bounds-expanded"],
					"IntervalSpansByBounds", "1", []string{"StartVal"}, []string{"EndVal"})
				assertPredicateControlPath(t, "cross-between/hash-probe-bounds-expanded", version, plans["cross-between/hash-probe-bounds-expanded"],
					"IntervalSpansByDigestBounds", "2", []string{"BucketDigest", "StartVal"}, []string{"EndVal"})
				assertPredicateControlPath(t, "cross-between/composite-key-columns-between", version, plans["cross-between/composite-key-columns-between"],
					"KeyedEntries", "0", []string{"PartA"}, []string{"PartB", "PartC"})
				assertPredicateControlPath(t, "cross-between/composite-key-columns-expanded", version, plans["cross-between/composite-key-columns-expanded"],
					"KeyedEntries", "2", []string{"PartA", "PartB"}, []string{"PartB", "PartC"})
			}

			for _, label := range []string{"cross-between/row-columns-between", "cross-between/row-columns-expanded"} {
				assertPredicateControlPath(t, label, version, plans[label],
					"OptionalRecordsByLabelSlot", "0", []string{"LabelKey"}, []string{"LabelKey"})
				assertPredicateControlPath(t, label, version, plans[label],
					"OptionalRecords", "0", []string{"RecId"}, []string{"CeilSlot", "FloorSlot", "Slot"})
			}
			for _, label := range []string{"cross-between/correlated-bounds-between", "cross-between/correlated-bounds-expanded"} {
				assertPredicateControlPath(t, label, version, plans[label],
					"KeyedEntries", "3", []string{"PartA", "PartB", "PartC"}, nil)
			}
		}

		betweenScanned, betweenSeeks := profileScanStats(t, clients.Client, byLabel["cross-between/probe-bounds-between"], "IntervalSpansByBounds")
		expandedScanned, expandedSeeks := profileScanStats(t, clients.Client, byLabel["cross-between/probe-bounds-expanded"], "IntervalSpansByBounds")
		if betweenScanned != 6 || betweenSeeks != -1 || expandedScanned != 5 || expandedSeeks != 1 {
			t.Errorf("probe-bounds scan stats: between=(scanned=%d,seeks=%d) want (6,-1); expanded=(scanned=%d,seeks=%d) want (5,1)",
				betweenScanned, betweenSeeks, expandedScanned, expandedSeeks)
		}
	})

	t.Run("runtime results", func(t *testing.T) {
		assertPairs := func(label string, want []string) {
			t.Helper()
			got := readPredicateControlIntPairs(t, clients.Client, byLabel[label])
			if !slices.Equal(got, want) {
				t.Errorf("%s pairs = %v, want %v", label, got, want)
			}
		}
		assertPairs("correlated-guard/prefix-1-bare", []string{"1:15", "1:15", "1:25", "1:35", "1:5", "2:15", "2:15", "2:25", "2:35", "2:5", "3:15", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-1-gate", []string{"1:15", "1:15", "1:25", "1:35", "1:5", "3:15", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-2-bare", []string{"1:15", "1:25", "1:35", "1:5", "2:15", "2:25", "2:35", "2:5", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-2-gate", []string{"1:15", "1:25", "1:35", "1:5", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-2-gate-batched", []string{"1:15", "1:25", "1:35", "1:5", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-3-full-gate", []string{"1:15", "3:25"})
		assertPairs("correlated-guard/prefix-2-extra-guard", []string{"1:15", "1:25", "1:35", "1:5"})
		assertPairs("correlated-guard/prefix-2-outer-null-guards", []string{"1:15", "1:25", "1:35", "1:5", "2:15", "2:25", "2:35", "2:5"})
		assertPairs("correlated-guard/prefix-1-range-gated", []string{"1:15", "1:15", "1:25", "1:35", "1:5", "3:15", "3:15", "3:25", "3:35", "3:5"})
		assertPairs("correlated-guard/prefix-2-range-bare", []string{"1:15", "1:25", "2:15", "2:25", "3:15", "3:25"})
		assertPairs("correlated-guard/prefix-2-range-gated", []string{"1:15", "1:25"})
		hashPairs := []string{"1:15", "1:25", "3:15", "3:25", "4:15", "4:25"}
		assertPairs("correlated-guard/hash-computed-gated", hashPairs)
		assertPairs("correlated-guard/hash-stored-gated", hashPairs)
		assertPairs("correlated-guard/nullable-index-gated", []string{"1:4", "1:5", "1:6", "4:7"})
		assertPairs("correlated-guard/nullable-index-not-null-gated", []string{"1:4", "1:5", "1:6", "4:7"})

		assertIDs := func(label string, want []int64) {
			t.Helper()
			got := readPredicateControlInt64s(t, clients.Client, byLabel[label])
			if !slices.Equal(got, want) {
				t.Errorf("%s IDs = %v, want %v", label, got, want)
			}
		}
		assertIDs("nullable-is-null/metric-omitted", []int64{1, 6})
		assertIDs("nullable-is-null/metric-size-0", []int64{1, 6})
		assertIDs("nullable-is-null/metric-size-1", []int64{1, 6})
		assertIDs("nullable-is-null/composite-prefix-omitted", []int64{1, 2, 3})
		assertIDs("nullable-is-null/composite-prefix-size-0", []int64{1, 2, 3})
		assertIDs("nullable-is-null/composite-eq-size-0", []int64{1})
		assertIDs("nullable-is-null/composite-range-omitted", []int64{1, 2})
		assertIDs("nullable-is-null/composite-range-size-0", []int64{1, 2})
		assertIDs("nullable-is-null/null-safe-param-size-0", []int64{1, 6})

		assertIDs("inequality-bounds/nullable-lower-unbounded", []int64{2, 3, 4})
		assertIDs("inequality-bounds/null-filtered-lower-unbounded", []int64{2, 3, 4})
		assertIDs("inequality-bounds/nullable-upper-unbounded", []int64{4, 5, 7})
		assertIDs("inequality-bounds/null-filtered-upper-unbounded", []int64{4, 5, 7})
		assertIDs("inequality-bounds/nullable-bounded", []int64{3, 4})
		assertIDs("inequality-bounds/nullable-bounded-size-0", []int64{3, 4})
		assertIDs("inequality-bounds/null-filtered-bounded", []int64{3, 4})
		assertIDs("inequality-bounds/not-null-lower-unbounded", []int64{5, 15, 25})
		assertIDs("inequality-bounds/not-null-upper-unbounded", []int64{15, 25, 35})
		assertIDs("inequality-bounds/not-null-bounded", []int64{15, 25})
		assertIDs("inequality-bounds/hash-lower-unbounded", []int64{5, 15, 25})
		assertIDs("inequality-bounds/hash-bounded", []int64{15, 25})

		nullHi := byLabel["inequality-bounds/nullable-lower-unbounded"]
		nullHi.Params = map[string]interface{}{"hi": spanner.NullInt64{}}
		if got := readPredicateControlInt64s(t, clients.Client, nullHi); len(got) != 0 {
			t.Errorf("nullable-lower-unbounded with NULL @hi = %v, want empty", got)
		}

		assertIDs("cross-between/probe-bounds-between", []int64{2, 3, 6})
		assertIDs("cross-between/probe-bounds-expanded", []int64{2, 3, 6})
		assertIDs("cross-between/hash-probe-bounds-between", []int64{2, 3})
		assertIDs("cross-between/hash-probe-bounds-expanded", []int64{2, 3})
		assertIDs("cross-between/row-columns-between", []int64{5, 6})
		assertIDs("cross-between/row-columns-expanded", []int64{5, 6})
		assertPairs("cross-between/correlated-bounds-between", []string{"1:15", "1:25", "3:15", "3:25"})
		assertPairs("cross-between/correlated-bounds-expanded", []string{"1:15", "1:25", "3:15", "3:25"})
		gotTriplesBetween := readPredicateControlIntTriples(t, clients.Client, byLabel["cross-between/composite-key-columns-between"])
		gotTriplesExpanded := readPredicateControlIntTriples(t, clients.Client, byLabel["cross-between/composite-key-columns-expanded"])
		wantTriples := []string{"20:20:25", "20:25:30"}
		if !slices.Equal(gotTriplesBetween, wantTriples) || !slices.Equal(gotTriplesExpanded, wantTriples) {
			t.Errorf("composite-key-columns triples: between=%v expanded=%v want=%v", gotTriplesBetween, gotTriplesExpanded, wantTriples)
		}

		for _, label := range []string{"cross-between/probe-bounds-between", "cross-between/probe-bounds-expanded"} {
			nullProbe := byLabel[label]
			nullProbe.Params = map[string]interface{}{"probe": spanner.NullInt64{}}
			if got := readPredicateControlInt64s(t, clients.Client, nullProbe); len(got) != 0 {
				t.Errorf("%s with NULL @probe = %v, want empty", label, got)
			}
		}
	})
}

func assertPredicateControlPath(t *testing.T, label string, version int, plan *spannerpb.QueryPlan, target, wantSize string, wantSeekCols, wantResCols []string) {
	t.Helper()
	paths := plancontract.NormalizeAccessPaths(plan, nil)
	for _, path := range paths {
		if path.ScanTarget != target {
			continue
		}
		if path.SeekableKeySize == wantSize &&
			path.HasSeekCondition == (len(wantSeekCols) > 0) &&
			path.HasResidualCondition == (len(wantResCols) > 0) &&
			slices.Equal(path.SeekColumns, wantSeekCols) &&
			slices.Equal(path.ResidualColumns, wantResCols) {
			return
		}
	}
	t.Errorf("%s (v%d): scan target %s did not match size=%q seek=%v res=%v in %+v",
		label, version, target, wantSize, wantSeekCols, wantResCols, paths)
}

func profileScanStats(t *testing.T, client *spanner.Client, query queryCase, target string) (scannedRows int, seekCount int) {
	t.Helper()
	stmt := spanner.NewStatement(withOptimizerVersionStatementHint(query.SQL, latestOptimizerVersion))
	stmt.Params = query.Params
	iter := client.Single().QueryWithStats(t.Context(), stmt)
	defer iter.Stop()
	if err := iter.Do(func(_ *spanner.Row) error { return nil }); err != nil {
		t.Fatalf("QueryWithStats(%s) error = %v", query.Label, err)
	}
	for _, node := range iter.QueryPlan.GetPlanNodes() {
		if node.GetDisplayName() != "Scan" || node.GetMetadata().GetFields()["scan_target"].GetStringValue() != target {
			continue
		}
		stats := node.GetExecutionStats().GetFields()
		scanned := stats["scanned_rows"].GetStructValue().GetFields()["total"].GetStringValue()
		n, err := strconv.Atoi(scanned)
		if err != nil {
			t.Fatalf("%s (%s) scanned_rows = %q: %v", query.Label, target, scanned, err)
		}
		seeks := -1
		if seekField, ok := stats["Seek Count"]; ok {
			rawSeeks := seekField.GetStructValue().GetFields()["total"].GetStringValue()
			seeks, err = strconv.Atoi(rawSeeks)
			if err != nil {
				t.Fatalf("%s (%s) Seek Count = %q: %v", query.Label, target, rawSeeks, err)
			}
		}
		return n, seeks
	}
	t.Fatalf("%s: Scan on %s not found in QueryWithStats plan", query.Label, target)
	return 0, 0
}

func seedPredicateSeekControls(t *testing.T, client *spanner.Client) {
	t.Helper()
	d10 := sha256.Sum256([]byte("10"))
	dk1 := sha256.Sum256([]byte("k1"))
	db1 := sha256.Sum256([]byte("b1"))
	db2 := sha256.Sum256([]byte("b2"))

	mutations := []*spanner.Mutation{
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(1), int64(10), int64(5), "r1"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(1), int64(10), int64(15), "r2"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(1), int64(10), int64(25), "r3"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(1), int64(10), int64(35), "r4"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(1), int64(20), int64(15), "r5"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(20), int64(15), int64(30), "r6"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(20), int64(20), int64(25), "r7"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(20), int64(25), int64(22), "r8"}),
		spanner.Insert("KeyedEntries", []string{"PartA", "PartB", "PartC", "Body"}, []interface{}{int64(20), int64(25), int64(30), "r9"}),

		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{d10[:], int64(10), int64(15), "h1"}),
		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{d10[:], int64(10), int64(25), "h2"}),
		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{dk1[:], int64(5), int64(1), "h3"}),
		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{dk1[:], int64(15), int64(2), "h4"}),
		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{dk1[:], int64(25), int64(3), "h5"}),
		spanner.Insert("HashedEntries", []string{"PartDigest", "PartB", "PartC", "Body"}, []interface{}{dk1[:], int64(35), int64(4), "h6"}),

		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(1), spanner.NullString{}, int64(10), spanner.NullInt64{}, int64(5), int64(15)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(2), spanner.NullString{}, int64(20), int64(5), int64(15), int64(25)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(3), spanner.NullString{}, int64(35), int64(10), int64(30), int64(40)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(4), "alpha", int64(10), int64(20), int64(15), int64(25)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(5), "alpha", int64(20), int64(30), int64(15), int64(25)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(6), "alpha", int64(25), spanner.NullInt64{}, int64(15), int64(25)}),
		spanner.Insert("OptionalRecords", []string{"RecId", "LabelKey", "Slot", "Metric", "FloorSlot", "CeilSlot"}, []interface{}{int64(7), "beta", int64(20), int64(40), int64(10), int64(30)}),

		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(1), db1[:], int64(10), int64(20), "below"}),
		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(2), db1[:], int64(10), int64(25), "end-boundary"}),
		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(3), db1[:], int64(25), int64(40), "start-boundary"}),
		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(4), db1[:], int64(10), spanner.NullInt64{}, "null-end"}),
		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(5), db1[:], int64(30), int64(50), "above"}),
		spanner.Insert("IntervalSpans", []string{"SpanId", "BucketDigest", "StartVal", "EndVal", "Note"}, []interface{}{int64(6), db2[:], int64(20), int64(30), "other-bucket"}),

		spanner.Insert("GuardProbes", []string{"ProbeId", "PartA", "PartB", "PartC", "LowC", "HighC", "Gate", "ExtraTag", "LabelKey", "PartDigest"},
			[]interface{}{int64(1), int64(1), int64(10), int64(15), int64(10), int64(30), true, "tag1", "alpha", d10[:]}),
		spanner.Insert("GuardProbes", []string{"ProbeId", "PartA", "PartB", "PartC", "LowC", "HighC", "Gate", "ExtraTag", "LabelKey", "PartDigest"},
			[]interface{}{int64(2), int64(1), int64(10), int64(25), int64(10), int64(30), false, "tag2", "alpha", d10[:]}),
		spanner.Insert("GuardProbes", []string{"ProbeId", "PartA", "PartB", "PartC", "LowC", "HighC", "Gate", "ExtraTag", "LabelKey", "PartDigest"},
			[]interface{}{int64(3), int64(1), int64(10), int64(25), int64(10), int64(30), true, spanner.NullString{}, spanner.NullString{}, d10[:]}),
		spanner.Insert("GuardProbes", []string{"ProbeId", "PartA", "PartB", "PartC", "LowC", "HighC", "Gate", "ExtraTag", "LabelKey", "PartDigest"},
			[]interface{}{int64(4), spanner.NullInt64{}, int64(10), int64(15), int64(10), int64(30), true, "tag4", "beta", d10[:]}),
	}
	if _, err := client.Apply(t.Context(), mutations); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
}

func readPredicateControlInt64s(t *testing.T, client *spanner.Client, query queryCase) []int64 {
	t.Helper()
	stmt := spanner.NewStatement(withOptimizerVersionStatementHint(query.SQL, latestOptimizerVersion))
	stmt.Params = query.Params
	var got []int64
	err := client.Single().Query(t.Context(), stmt).Do(func(row *spanner.Row) error {
		var v int64
		if err := row.Columns(&v); err != nil {
			return err
		}
		got = append(got, v)
		return nil
	})
	if err != nil {
		t.Fatalf("Query(%s) error = %v", query.Label, err)
	}
	slices.Sort(got)
	return got
}

func readPredicateControlIntPairs(t *testing.T, client *spanner.Client, query queryCase) []string {
	t.Helper()
	stmt := spanner.NewStatement(withOptimizerVersionStatementHint(query.SQL, latestOptimizerVersion))
	stmt.Params = query.Params
	var got []string
	err := client.Single().Query(t.Context(), stmt).Do(func(row *spanner.Row) error {
		var a, b int64
		if err := row.Columns(&a, &b); err != nil {
			return err
		}
		got = append(got, fmt.Sprintf("%d:%d", a, b))
		return nil
	})
	if err != nil {
		t.Fatalf("Query(%s) error = %v", query.Label, err)
	}
	slices.Sort(got)
	return got
}

func readPredicateControlIntTriples(t *testing.T, client *spanner.Client, query queryCase) []string {
	t.Helper()
	stmt := spanner.NewStatement(withOptimizerVersionStatementHint(query.SQL, latestOptimizerVersion))
	stmt.Params = query.Params
	var got []string
	err := client.Single().Query(t.Context(), stmt).Do(func(row *spanner.Row) error {
		var a, b, c int64
		if err := row.Columns(&a, &b, &c); err != nil {
			return err
		}
		got = append(got, fmt.Sprintf("%d:%d:%d", a, b, c))
		return nil
	})
	if err != nil {
		t.Fatalf("Query(%s) error = %v", query.Label, err)
	}
	slices.Sort(got)
	return got
}
