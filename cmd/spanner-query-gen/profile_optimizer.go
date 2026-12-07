package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/protobuf/types/known/structpb"
)

// Optimizer version sources recorded in a seeded report.
const (
	profileOptimizerSourceFlag        = "flag"
	profileOptimizerSourceEnvironment = "environment"
	profileOptimizerSourceNone        = "none"
)

// profileOptimizerEnv is the variable the Spanner Go client reads into its
// client-level query options. Request-level options take precedence over it,
// but the low-level write path never reads it, so seeded captures resolve it
// once and send the result on every request.
const profileOptimizerEnv = "SPANNER_OPTIMIZER_VERSION"

var profileOptimizerVersionPattern = regexp.MustCompile(`^[0-9A-Za-z._:+/-]+$`)

// profileOptimizerRequest is the optimizer version a seeded capture sends.
// An empty Version sends none, so the runtime default applies.
type profileOptimizerRequest struct {
	Version string
	Source  string
}

// resolveProfileOptimizer chooses the version from --optimizer-version, then
// SPANNER_OPTIMIZER_VERSION, and otherwise sends none.
func resolveProfileOptimizer(flagValue string, getenv func(string) string) (profileOptimizerRequest, error) {
	request := profileOptimizerRequest{Source: profileOptimizerSourceNone}
	if value := strings.TrimSpace(flagValue); value != "" {
		request = profileOptimizerRequest{Version: value, Source: profileOptimizerSourceFlag}
	} else if value := strings.TrimSpace(getenv(profileOptimizerEnv)); value != "" {
		request = profileOptimizerRequest{Version: value, Source: profileOptimizerSourceEnvironment}
	}
	if request.Version != "" && !profileOptimizerVersionPattern.MatchString(request.Version) {
		name := "--optimizer-version"
		if request.Source == profileOptimizerSourceEnvironment {
			name = profileOptimizerEnv
		}
		return request, fmt.Errorf("%s %q is not a valid optimizer version", name, request.Version)
	}
	return request, nil
}

// pinned reports whether the request names a fixed version, which every
// capture must then report as its effective version.
func (r profileOptimizerRequest) pinned() bool {
	return r.Version != "" && plancontract.OptimizerVersionPinned(r.Version)
}

// queryOptions returns the request-level options, or nil when no version is
// sent.
func (r profileOptimizerRequest) queryOptions() *spannerpb.ExecuteSqlRequest_QueryOptions {
	if r.Version == "" {
		return nil
	}
	return &spannerpb.ExecuteSqlRequest_QueryOptions{OptimizerVersion: r.Version}
}

// checkProfileOptimizerHints rejects a statement hint that would override a
// pinned request. Without a pin, a hint is the case's own choice and its
// effect is observed like any other.
func (r profileOptimizerRequest) checkHints(pairs []preparedProfilePair) error {
	if !r.pinned() {
		return nil
	}
	for i, pair := range pairs {
		for _, sql := range []string{
			profileExecutedSQL(pair.Baseline, pair.BaselineExecution),
			profileExecutedSQL(pair.Candidate, pair.CandidateExecution),
		} {
			hinted, ok, err := profileStatementOptimizerHint(sql)
			if err != nil {
				return fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
			}
			if ok && !strings.EqualFold(hinted, r.Version) {
				return fmt.Errorf("PROFILE workload pair %d: statement hint OPTIMIZER_VERSION=%s conflicts with the requested optimizer version %s",
					i+1, hinted, r.Version)
			}
		}
	}
	return nil
}

// profileStatementOptimizerHint returns the statement-level OPTIMIZER_VERSION
// hint value. Table, join and expression hints do not select the optimizer.
func profileStatementOptimizerHint(sql string) (string, bool, error) {
	stmt, err := memefish.ParseStatement("", sql)
	if err != nil {
		return "", false, errors.New("cannot parse capture SQL to check its statement hint")
	}
	var hint *ast.Hint
	switch s := stmt.(type) {
	case *ast.QueryStatement:
		hint = s.Hint
	case *ast.Update:
		hint = s.Hint
	case *ast.Delete:
		hint = s.Hint
	case *ast.Insert:
		hint = s.Hint
	}
	if hint == nil {
		return "", false, nil
	}
	for _, record := range hint.Records {
		if record.Key == nil || len(record.Key.Idents) != 1 || !strings.EqualFold(record.Key.Idents[0].Name, "OPTIMIZER_VERSION") {
			continue
		}
		switch v := record.Value.(type) {
		case *ast.IntLiteral:
			return v.Value, true, nil
		case *ast.StringLiteral:
			return v.Value, true, nil
		case *ast.Ident:
			return v.Name, true, nil
		default:
			return record.Value.SQL(), true, nil
		}
	}
	return "", false, nil
}

// profileOptimizerReceipt records the optimizer version a seeded report
// requested and the one its PROFILE statistics reported.
type profileOptimizerReceipt struct {
	Requested profileOptimizerRequested `json:"requested"`
	Effective profileOptimizerEffective `json:"effective"`
	// CommitProbes is set when --measure-commit-stats committed probes. A
	// commit returns no optimizer version, so the version sent is recorded
	// and its effect is not observed.
	CommitProbes *profileOptimizerCommitProbes `json:"commit_probes,omitempty"`
}

type profileOptimizerRequested struct {
	// Version is the version sent with every capture and probe, or
	// not_pinned when none was sent.
	Version string `json:"version"`
	// Source is "flag" (--optimizer-version), "environment"
	// (SPANNER_OPTIMIZER_VERSION) or "none".
	Source string `json:"source"`
}

type profileOptimizerEffective struct {
	// Version is the optimizer_version every PROFILE capture reported,
	// "mixed" when captures reported different versions without a pinned
	// request, or not_recorded when no capture reported one.
	Version string `json:"version"`
	Basis   string `json:"basis"`
}

type profileOptimizerCommitProbes struct {
	VersionSent string `json:"version_sent"`
	Effective   string `json:"effective"`
}

// profileOptimizerObserver collects the effective versions of a run's
// captures and enforces a pinned request.
type profileOptimizerObserver struct {
	request  profileOptimizerRequest
	observed map[string]bool
	missing  bool
}

func newProfileOptimizerObserver(request profileOptimizerRequest) *profileOptimizerObserver {
	return &profileOptimizerObserver{request: request, observed: map[string]bool{}}
}

// observe records one capture's optimizer_version. A capture without it
// leaves the effective version unrecorded; a pinned request fails on any
// other reported version.
func (o *profileOptimizerObserver) observe(p *loadedProfile) error {
	if o == nil {
		return nil
	}
	value := profileMetric(p.result.GetStats().GetQueryStats().GetFields()["optimizer_version"])
	if value == nil {
		o.missing = true
		return nil
	}
	version := strings.TrimSpace(value.GetStringValue())
	if _, ok := value.GetKind().(*structpb.Value_NumberValue); ok {
		version = strconv.FormatFloat(value.GetNumberValue(), 'f', -1, 64)
	}
	o.observed[version] = true
	if o.request.pinned() && !strings.EqualFold(version, o.request.Version) {
		return fmt.Errorf("PROFILE reported optimizer version %s, but %s was requested", version, o.request.Version)
	}
	return nil
}

func (o *profileOptimizerObserver) receipt(commitProbes bool) *profileOptimizerReceipt {
	receipt := &profileOptimizerReceipt{
		Requested: profileOptimizerRequested{Version: planReportOptimizerValueOrNotPinned(o.request.Version), Source: o.request.Source},
		Effective: profileOptimizerEffective{Version: "not_recorded", Basis: "profile_query_stats"},
	}
	switch {
	case o.missing || len(o.observed) == 0:
		// Some capture did not report a version, so no single value is
		// attested for the whole run.
	case len(o.observed) == 1:
		for version := range o.observed {
			receipt.Effective.Version = version
		}
	default:
		receipt.Effective.Version = "mixed"
	}
	if commitProbes {
		receipt.CommitProbes = &profileOptimizerCommitProbes{VersionSent: receipt.Requested.Version, Effective: "not_recorded"}
	}
	return receipt
}
