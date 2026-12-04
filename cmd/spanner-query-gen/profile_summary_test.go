package main

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

func TestProfileSampleSummary(t *testing.T) {
	str := structpb.NewStringValue
	num := structpb.NewNumberValue
	metrics := func(elapsed, cpu, rows *structpb.Value) profileMetrics {
		return profileMetrics{ElapsedTime: elapsed, CPUTime: cpu, RowsScanned: rows}
	}
	samples := []profileSample{
		// Mixed units normalize to milliseconds.
		{Round: 1, Baseline: metrics(str("1.5 msecs"), str("250 usecs"), str("10")), Candidate: metrics(str("0.002 secs"), nil, num(900))},
		{Round: 2, Baseline: metrics(str("0.5 msecs"), str("0.001 secs"), str("12")), Candidate: metrics(str("3 msecs"), str("bogus"), num(900))},
		{Round: 3, Baseline: metrics(str("2 secs"), str("1 msecs"), str("11")), Candidate: metrics(str("1.25 msecs"), nil, str("901"))},
		{Round: 4, Baseline: metrics(str("750 usecs"), str("1.25 msecs"), str("10")), Candidate: metrics(nil, nil, nil)},
	}
	got := summarizeProfileSamples(samples)
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"measured_rounds":4,` +
		// Sorted 0.5, 0.75, 1.5, 2000: the even median is (0.75+1.5)/2.
		`"baseline":{"elapsed_time_ms":{"valid":4,"missing":0,"invalid":0,"min":0.5,"median":1.125,"max":2000},` +
		`"cpu_time_ms":{"valid":4,"missing":0,"invalid":0,"min":0.25,"median":1,"max":1.25},` +
		`"rows_scanned":{"valid":4,"missing":0,"invalid":0,"min":10,"median":10.5,"max":12}},` +
		// Sorted 1.25, 2, 3: the odd median is the middle value.
		`"candidate":{"elapsed_time_ms":{"valid":3,"missing":1,"invalid":0,"min":1.25,"median":2,"max":3},` +
		// Missing and invalid samples are counted, never read as zero.
		`"cpu_time_ms":{"valid":0,"missing":3,"invalid":1,"min":null,"median":null,"max":null},` +
		`"rows_scanned":{"valid":3,"missing":1,"invalid":0,"min":900,"median":900,"max":901}}}`
	if string(data) != want {
		t.Fatalf("summary:\n got %s\nwant %s", data, want)
	}
}

func TestProfileSummaryLongMedian(t *testing.T) {
	// The even median of two 70-digit fractions needs one more digit.
	long := func(last string) profileMetrics {
		return profileMetrics{ElapsedTime: structpb.NewStringValue("0." + strings.Repeat("0", 69) + last + " msecs")}
	}
	got := summarizeProfileSamples([]profileSample{{Baseline: long("1")}, {Baseline: long("2")}}).Baseline.ElapsedTimeMS
	if want := "0." + strings.Repeat("0", 69) + "15"; got.Median == nil || got.Median.String() != want || got.Valid != 2 {
		t.Fatalf("median = %+v, want %s", got, want)
	}
}

func TestProfileSummaryParsing(t *testing.T) {
	for _, tc := range []struct {
		value *structpb.Value
		ms    string
	}{
		{structpb.NewStringValue("1.69 msecs"), "1.69"},
		{structpb.NewStringValue("0.12 msecs"), "0.12"},
		{structpb.NewStringValue("0 msecs"), "0"},
		{structpb.NewStringValue("1.234567 secs"), "1234.567"},
		{structpb.NewStringValue("3 usecs"), "0.003"},
		// Long fractions stay exact: 70 digits in usecs become 73 in msecs.
		{structpb.NewStringValue("0." + strings.Repeat("1", 69) + "7 usecs"), "0.000" + strings.Repeat("1", 69) + "7"},
		{structpb.NewStringValue("12345678901234567890.5 secs"), "12345678901234567890500"},
		// A bare number has no unit: it must not become milliseconds.
		{structpb.NewNumberValue(1.5), ""},
		{structpb.NewStringValue("1.5"), ""},
		{structpb.NewStringValue("2 mins"), ""},
		{structpb.NewStringValue("-1 msecs"), ""},
		{structpb.NewStringValue("1e3 msecs"), ""},
		{structpb.NewStringValue(".5 msecs"), ""},
		{structpb.NewStringValue("1.5  msecs"), ""},
		{structpb.NewStringValue("1.5msecs"), ""},
		{structpb.NewBoolValue(true), ""},
	} {
		r, ok := profileDurationMS(tc.value)
		got := ""
		if ok {
			got = profileDecimal(r).String()
		}
		if got != tc.ms {
			t.Errorf("%v: got %q, want %q", tc.value, got, tc.ms)
		}
	}
	for _, tc := range []struct {
		value *structpb.Value
		count string
	}{
		{structpb.NewStringValue("0"), "0"},
		{structpb.NewStringValue("18446744073709551617"), "18446744073709551617"},
		{structpb.NewNumberValue(900), "900"},
		{structpb.NewNumberValue(1.5), ""},
		{structpb.NewNumberValue(-1), ""},
		{structpb.NewStringValue("1.0"), ""},
		{structpb.NewStringValue("-3"), ""},
		{structpb.NewStringValue("3 rows"), ""},
	} {
		r, ok := profileCount(tc.value)
		got := ""
		if ok {
			got = profileDecimal(r).String()
		}
		if got != tc.count {
			t.Errorf("%v: got %q, want %q", tc.value, got, tc.count)
		}
	}
}
