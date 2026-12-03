package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/token"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Metadata absent from a Spanner ResultSet is supplied by the capture producer.
type profileCapture struct {
	Version       string `json:"version"`
	CaseID        string `json:"case_id"`
	SQL           string `json:"sql"`
	Mode          string `json:"mode"`
	Complete      bool   `json:"complete"`
	FixtureSHA256 string `json:"fixture_sha256,omitempty"`
	Bindings      map[string]struct {
		Type  json.RawMessage `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"bindings"`
	ResultSet json.RawMessage `json:"result_set"`
}

type profileScanMetrics struct {
	Index       int32           `json:"index"`
	Target      string          `json:"target"`
	ScanType    string          `json:"scan_type,omitempty"`
	ScannedRows *structpb.Value `json:"scanned_rows"`
	SeekCount   *structpb.Value `json:"seek_count"`
}
type profileMetrics struct {
	SQLSHA256   string               `json:"sql_sha256"`
	RowsScanned *structpb.Value      `json:"rows_scanned"`
	CPUTime     *structpb.Value      `json:"cpu_time"`
	ElapsedTime *structpb.Value      `json:"elapsed_time"`
	Scans       []profileScanMetrics `json:"scans"`
}
type profileComparison struct {
	CaseID              string         `json:"case_id"`
	ResultRows          int            `json:"result_rows"`
	DistinctRows        int            `json:"distinct_rows"`
	ResultMultisetEqual bool           `json:"result_multiset_equal"`
	OrderedEqual        bool           `json:"ordered_equal"`
	FixtureComparison   string         `json:"fixture_comparison"`
	Baseline            profileMetrics `json:"baseline"`
	Candidate           profileMetrics `json:"candidate"`
}
type loadedProfile struct {
	capture profileCapture
	result  spannerpb.ResultSet
	binds   map[string]profileBind
}
type profileBind struct {
	typ  *spannerpb.Type
	wire string
}

func runProfileCompare(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("spanner-query-gen profile-compare", flag.ContinueOnError)
	fs.SetOutput(flagOutput(args, stdout, stderr))
	baseline := fs.String("baseline", "", "baseline PROFILE capture JSON")
	candidate := fs.String("candidate", "", "candidate PROFILE capture JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if *baseline == "" || *candidate == "" {
		return fmt.Errorf("--baseline and --candidate are required")
	}
	a, err := loadProfile(*baseline)
	if err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	b, err := loadProfile(*candidate)
	if err != nil {
		return fmt.Errorf("candidate: %w", err)
	}
	report, err := compareProfiles(a, b)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

// encoding/json normally keeps the last duplicate map key. A capture with
// conflicting attestations or bindings cannot establish comparable inputs.
func validateCaptureKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var walk func(depth int) error
	walk = func(depth int) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if tok != json.Delim('{') {
			return errors.New("expected capture object")
		}
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := tok.(string)
			if !ok {
				return errors.New("expected capture field")
			}
			folded := strings.ToLower(name)
			if seen[folded] {
				return errors.New("duplicate field or binding in capture")
			}
			seen[folded] = true
			if (depth == 0 && folded == "bindings") || depth == 1 {
				if err := walk(depth + 1); err != nil {
					return err
				}
			} else {
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token()
		return err
	}
	return walk(0)
}

// Statistics are open-ended protobuf Structs. Only scalar metric values
// establish that a measurement exists; nulls and containers carry no total.
func profileMetric(v *structpb.Value) *structpb.Value {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NumberValue:
		return v
	case *structpb.Value_StringValue:
		if strings.TrimSpace(x.StringValue) != "" {
			return v
		}
	}
	return nil
}

func loadProfile(path string) (*loadedProfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := validateCaptureKeys(data); err != nil {
		return nil, err
	}
	p := new(loadedProfile)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p.capture); err != nil {
		return nil, fmt.Errorf("invalid capture envelope: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one capture document")
	}
	c := p.capture
	if c.Version != "v1alpha1" || strings.TrimSpace(c.CaseID) == "" || strings.TrimSpace(c.SQL) == "" || c.Mode != "PROFILE" || !c.Complete || c.Bindings == nil {
		return nil, errors.New("expected v1alpha1, case_id, SQL, explicit bindings and a complete PROFILE capture")
	}
	if c.FixtureSHA256 != "" && !isProfileDigest(c.FixtureSHA256) {
		return nil, errors.New("invalid fixture_sha256")
	}
	if err := protojson.Unmarshal(c.ResultSet, &p.result); err != nil {
		return nil, errors.New("invalid Spanner ResultSet JSON")
	}
	rowType := p.result.GetMetadata().GetRowType()
	if rowType == nil || len(rowType.Fields) == 0 {
		return nil, errors.New("missing result row type")
	}
	for _, f := range rowType.Fields {
		if !validProfileType(f.GetType()) {
			return nil, errors.New("incomplete result column type")
		}
	}
	stats := p.result.GetStats()
	nodes := stats.GetQueryPlan().GetPlanNodes()
	if len(nodes) == 0 {
		return nil, errors.New("missing PROFILE query plan")
	}
	queryStats := stats.GetQueryStats().GetFields()
	// PLAN artifacts may carry query text and optimizer metadata alone.
	hasStats := false
	for _, key := range []string{"elapsed_time", "cpu_time", "rows_returned", "rows_scanned"} {
		hasStats = hasStats || profileMetric(queryStats[key]) != nil
	}
	for _, n := range nodes {
		fields := n.GetExecutionStats().GetFields()
		for _, stat := range fields {
			hasStats = hasStats || profileMetric(stat) != nil || profileMetric(stat.GetStructValue().GetFields()["total"]) != nil
		}
		hasStats = hasStats || profileMetric(fields["execution_summary"].GetStructValue().GetFields()["num_executions"]) != nil
	}
	if !hasStats {
		return nil, errors.New("missing PROFILE execution statistics")
	}
	if text := queryStats["query_text"]; text != nil && text.GetStringValue() != c.SQL {
		return nil, errors.New("captured query_text disagrees with envelope SQL")
	}
	if count := queryStats["rows_returned"]; count != nil {
		raw := count.GetStringValue()
		if _, ok := count.Kind.(*structpb.Value_NumberValue); ok {
			raw = strconv.FormatFloat(count.GetNumberValue(), 'f', -1, 64)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n != int64(len(p.result.Rows)) {
			return nil, errors.New("rows_returned disagrees with captured rows")
		}
	}
	for _, row := range p.result.Rows {
		if !validProfileRow(row, rowType) {
			return nil, errors.New("row does not match its declared wire type")
		}
	}
	p.binds = map[string]profileBind{}
	for name, b := range c.Bindings {
		key := strings.ToLower(name)
		if _, dup := p.binds[key]; dup {
			return nil, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		v := new(structpb.Value)
		if protojson.Unmarshal(b.Type, typ) != nil || !validProfileType(typ) || protojson.Unmarshal(b.Value, v) != nil || !validProfileValue(v, typ) {
			return nil, fmt.Errorf("invalid typed binding %q", name)
		}
		wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(v)
		if err != nil {
			return nil, err
		}
		p.binds[key] = profileBind{typ, string(wire)}
	}
	if err := checkProfileSQLBindings(c.SQL, p.binds); err != nil {
		return nil, err
	}
	return p, nil
}

func isProfileDigest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func checkProfileSQLBindings(sql string, binds map[string]profileBind) error {
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	used := map[string]bool{}
	for {
		if err := lex.NextToken(); err != nil {
			return errors.New("cannot tokenize capture SQL")
		}
		if lex.Token.Kind == token.TokenEOF {
			break
		}
		if lex.Token.Kind == token.TokenParam {
			used[strings.ToLower(lex.Token.AsString)] = true
		}
	}
	if len(used) != len(binds) {
		return errors.New("SQL parameters and supplied bindings differ")
	}
	for key := range used {
		if _, ok := binds[key]; !ok {
			return errors.New("SQL parameter has no supplied binding")
		}
	}
	return nil
}

func validProfileType(t *spannerpb.Type) bool {
	if t.GetCode() == spannerpb.TypeCode_TYPE_CODE_UNSPECIFIED {
		return false
	}
	if _, ok := spannerpb.TypeCode_name[int32(t.Code)]; !ok {
		return false
	}
	switch t.Code {
	case spannerpb.TypeCode_ARRAY:
		return validProfileType(t.ArrayElementType)
	case spannerpb.TypeCode_STRUCT:
		if t.StructType == nil {
			return false
		}
		for _, f := range t.StructType.Fields {
			if !validProfileType(f.GetType()) {
				return false
			}
		}
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return t.ProtoTypeFqn != ""
	}
	return true
}

func validProfileRow(row *structpb.ListValue, t *spannerpb.StructType) bool {
	if row == nil || len(row.Values) != len(t.Fields) {
		return false
	}
	for i, v := range row.Values {
		if !validProfileValue(v, t.Fields[i].Type) {
			return false
		}
	}
	return true
}

func validProfileValue(v *structpb.Value, t *spannerpb.Type) bool {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NullValue:
		return true
	case *structpb.Value_ListValue:
		if t.Code == spannerpb.TypeCode_STRUCT {
			return validProfileRow(x.ListValue, t.StructType)
		}
		if t.Code != spannerpb.TypeCode_ARRAY {
			return false
		}
		for _, item := range x.ListValue.Values {
			if !validProfileValue(item, t.ArrayElementType) {
				return false
			}
		}
		return true
	case *structpb.Value_BoolValue:
		return t.Code == spannerpb.TypeCode_BOOL
	case *structpb.Value_NumberValue:
		return t.Code == spannerpb.TypeCode_FLOAT64 || t.Code == spannerpb.TypeCode_FLOAT32
	case *structpb.Value_StringValue:
		switch t.Code {
		case spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64:
			return x.StringValue == "NaN" || x.StringValue == "Infinity" || x.StringValue == "-Infinity"
		case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_ARRAY, spannerpb.TypeCode_STRUCT:
			return false
		case spannerpb.TypeCode_ENUM:
			_, err := strconv.ParseInt(x.StringValue, 10, 32)
			return err == nil
		case spannerpb.TypeCode_INT64:
			_, err := strconv.ParseInt(x.StringValue, 10, 64)
			return err == nil
		default:
			return true
		}
	}
	return false
}

// Compare rows after checking the common type. Encoding preserves nested
// positions, NULL and wire spellings. Sorting a copy preserves multiplicity
// without retaining another map keyed by every row of the candidate.
func profileRowKeys(rows []*structpb.ListValue) ([]string, error) {
	keys := make([]string, len(rows))
	for i, row := range rows {
		data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(row)
		if err != nil {
			return nil, err
		}
		keys[i] = string(data)
	}
	return keys, nil
}

func compareProfiles(a, b *loadedProfile) (profileComparison, error) {
	var report profileComparison
	if a.capture.CaseID != b.capture.CaseID {
		return report, errors.New("different case_id")
	}
	if !maps.EqualFunc(a.binds, b.binds, func(x, y profileBind) bool { return proto.Equal(x.typ, y.typ) && x.wire == y.wire }) {
		return report, errors.New("different typed bindings")
	}
	if !proto.Equal(a.result.Metadata.RowType, b.result.Metadata.RowType) {
		return report, errors.New("different result row types")
	}
	left, err := profileRowKeys(a.result.Rows)
	if err != nil {
		return report, err
	}
	right, err := profileRowKeys(b.result.Rows)
	if err != nil {
		return report, err
	}
	ordered := slices.Equal(left, right)
	slices.Sort(left)
	slices.Sort(right)
	if !slices.Equal(left, right) {
		return report, fmt.Errorf("different result row multisets (baseline %d rows, candidate %d rows; duplicate counts included)", len(left), len(right))
	}
	distinct := len(slices.Compact(left))
	fixture := "unattested"
	if a.capture.FixtureSHA256 != "" && b.capture.FixtureSHA256 != "" {
		fixture = "different"
		if a.capture.FixtureSHA256 == b.capture.FixtureSHA256 {
			fixture = "same_digest"
		}
	}
	return profileComparison{
		CaseID: a.capture.CaseID, ResultRows: len(a.result.Rows), DistinctRows: distinct,
		ResultMultisetEqual: true, OrderedEqual: ordered, FixtureComparison: fixture,
		Baseline: a.metrics(), Candidate: b.metrics(),
	}, nil
}

func (p *loadedProfile) metrics() profileMetrics {
	stats := p.result.Stats.QueryStats.GetFields()
	m := profileMetrics{SQLSHA256: planReportDigest(p.capture.SQL), RowsScanned: profileMetric(stats["rows_scanned"]), CPUTime: profileMetric(stats["cpu_time"]), ElapsedTime: profileMetric(stats["elapsed_time"]), Scans: []profileScanMetrics{}}
	for _, n := range p.result.Stats.QueryPlan.PlanNodes {
		meta := n.GetMetadata().GetFields()
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL || meta["scan_target"].GetStringValue() == "" {
			continue
		}
		values := n.GetExecutionStats().GetFields()
		total := func(k string) *structpb.Value { return profileMetric(values[k].GetStructValue().GetFields()["total"]) }
		m.Scans = append(m.Scans, profileScanMetrics{Index: n.Index, Target: meta["scan_target"].GetStringValue(), ScanType: meta["scan_type"].GetStringValue(), ScannedRows: total("scanned_rows"), SeekCount: total("Seek Count")})
	}
	return m
}
