package main

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"slices"

	"google.golang.org/protobuf/types/known/structpb"
)

// profileSampleSummary condenses the measured rounds of a scheduled capture,
// for baseline and candidate separately. It is derived from the raw samples
// alone, so a reader can recompute it from the report.
type profileSampleSummary struct {
	MeasuredRounds int                `json:"measured_rounds"`
	Baseline       profileSideSummary `json:"baseline"`
	Candidate      profileSideSummary `json:"candidate"`
}

// profileSideSummary normalizes both timings to milliseconds. rows_scanned
// is a count and is summarized separately from them. Per-scan seek counts
// are not summarized.
type profileSideSummary struct {
	ElapsedTimeMS profileStatSummary `json:"elapsed_time_ms"`
	CPUTimeMS     profileStatSummary `json:"cpu_time_ms"`
	RowsScanned   profileStatSummary `json:"rows_scanned"`
}

// profileStatSummary counts each sample once: valid, missing (null in the
// raw sample) or invalid (present but not in the accepted syntax). Missing
// and invalid samples are never read as zero. min, median and max are exact
// decimals over the valid samples and null when there are none; the median of
// an even count is the mean of the two middle values.
type profileStatSummary struct {
	Valid   int          `json:"valid"`
	Missing int          `json:"missing"`
	Invalid int          `json:"invalid"`
	Min     *json.Number `json:"min"`
	Median  *json.Number `json:"median"`
	Max     *json.Number `json:"max"`
}

// Spanner reports query timings as decimal strings with a unit, for example
// "1.69 msecs" or "0.25 secs". A bare number has no unit and is invalid.
var profileDurationPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) (usecs|msecs|secs)$`)

var profileDurationScale = map[string]*big.Rat{
	"usecs": big.NewRat(1, 1000),
	"msecs": big.NewRat(1, 1),
	"secs":  big.NewRat(1000, 1),
}

// profileDurationMS parses a timing into milliseconds.
func profileDurationMS(v *structpb.Value) (*big.Rat, bool) {
	m := profileDurationPattern.FindStringSubmatch(v.GetStringValue())
	if m == nil {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return nil, false
	}
	return r.Mul(r, profileDurationScale[m[2]]), true
}

var profileCountPattern = regexp.MustCompile(`^[0-9]+$`)

// profileCount parses a non-negative integer count, as a decimal string or an
// integral JSON number.
func profileCount(v *structpb.Value) (*big.Rat, bool) {
	switch x := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		if !profileCountPattern.MatchString(x.StringValue) {
			return nil, false
		}
		return new(big.Rat).SetString(x.StringValue)
	case *structpb.Value_NumberValue:
		n := x.NumberValue
		if n < 0 || n != math.Trunc(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return new(big.Rat).SetFloat64(n), true
	}
	return nil, false
}

func summarizeProfileSamples(samples []profileSample) *profileSampleSummary {
	side := func(pick func(profileSample) profileMetrics) profileSideSummary {
		stat := func(value func(profileMetrics) *structpb.Value, parse func(*structpb.Value) (*big.Rat, bool)) profileStatSummary {
			var s profileStatSummary
			var values []*big.Rat
			for _, sample := range samples {
				v := value(pick(sample))
				if v == nil {
					s.Missing++
					continue
				}
				r, ok := parse(v)
				if !ok {
					s.Invalid++
					continue
				}
				values = append(values, r)
			}
			s.Valid = len(values)
			if len(values) == 0 {
				return s
			}
			slices.SortFunc(values, func(a, b *big.Rat) int { return a.Cmp(b) })
			n := len(values)
			median := new(big.Rat).Set(values[n/2])
			if n%2 == 0 {
				median.Add(median, values[n/2-1]).Quo(median, big.NewRat(2, 1))
			}
			s.Min, s.Median, s.Max = profileDecimal(values[0]), profileDecimal(median), profileDecimal(values[n-1])
			return s
		}
		return profileSideSummary{
			ElapsedTimeMS: stat(func(m profileMetrics) *structpb.Value { return m.ElapsedTime }, profileDurationMS),
			CPUTimeMS:     stat(func(m profileMetrics) *structpb.Value { return m.CPUTime }, profileDurationMS),
			RowsScanned:   stat(func(m profileMetrics) *structpb.Value { return m.RowsScanned }, profileCount),
		}
	}
	return &profileSampleSummary{
		MeasuredRounds: len(samples),
		Baseline:       side(func(s profileSample) profileMetrics { return s.Baseline }),
		Candidate:      side(func(s profileSample) profileMetrics { return s.Candidate }),
	}
}

// profileDecimal renders a terminating decimal exactly, without an exponent.
// Every summarized value is a decimal input scaled by a power of ten, or the
// mean of two such values, so its reduced denominator is 2^a * 5^b and
// max(a, b) fraction digits are exact.
func profileDecimal(r *big.Rat) *json.Number {
	denominator := new(big.Int).Set(r.Denom())
	digits := 0
	for _, p := range []int64{2, 5} {
		factor, count := big.NewInt(p), 0
		for new(big.Int).Rem(denominator, factor).Sign() == 0 {
			denominator.Quo(denominator, factor)
			count++
		}
		digits = max(digits, count)
	}
	if denominator.Cmp(big.NewInt(1)) != 0 {
		// Unreachable for parsed inputs; a non-terminating value is a bug.
		panic("profileDecimal: non-terminating decimal " + r.String())
	}
	n := json.Number(r.FloatString(digits))
	return &n
}
