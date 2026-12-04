package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/api/iterator"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

type profileWorkload struct {
	Version string                `json:"version"`
	Pairs   []profileWorkloadPair `json:"pairs"`
}

type profileWorkloadPair struct {
	CaseID    string          `json:"case_id"`
	Baseline  string          `json:"baseline_sql"`
	Candidate string          `json:"candidate_sql"`
	Bindings  profileBindings `json:"bindings"`
}

type preparedProfilePair struct {
	profileWorkloadPair
	params map[string]any
}

func captureAndCompareProfiles(database, path string) (profileBatchComparison, error) {
	if strings.TrimSpace(database) == "" {
		return profileBatchComparison{}, errors.New("--capture requires --database")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return profileBatchComparison{}, err
	}
	pairs, err := readProfileWorkload(data)
	if err != nil {
		return profileBatchComparison{}, err
	}
	ctx := context.Background()
	client, err := spanner.NewClient(ctx, database)
	if err != nil {
		return profileBatchComparison{}, err
	}
	defer client.Close()
	return executeProfileWorkload(ctx, client, pairs)
}

func readProfileWorkload(data []byte) ([]preparedProfilePair, error) {
	var workload profileWorkload
	if err := decodeProfilePairManifest(data, &workload); err != nil {
		return nil, fmt.Errorf("invalid PROFILE workload: %w", err)
	}
	if workload.Version != "v1alpha1" || len(workload.Pairs) == 0 {
		return nil, errors.New("PROFILE workload requires version v1alpha1 and at least one pair")
	}
	pairs := make([]preparedProfilePair, 0, len(workload.Pairs))
	for i, pair := range workload.Pairs {
		prepared, err := prepareProfilePair(pair)
		if err != nil {
			return nil, fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
		}
		pairs = append(pairs, prepared)
	}
	return pairs, nil
}

func prepareProfilePair(pair profileWorkloadPair) (preparedProfilePair, error) {
	out := preparedProfilePair{profileWorkloadPair: pair, params: map[string]any{}}
	if strings.TrimSpace(pair.CaseID) == "" || pair.Bindings == nil {
		return out, errors.New("expected case_id and explicit bindings")
	}
	binds := map[string]profileBind{}
	for name, binding := range pair.Bindings {
		key := strings.ToLower(name)
		if _, dup := binds[key]; dup {
			return out, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		value := new(structpb.Value)
		if protojson.Unmarshal(binding.Type, typ) != nil || !validProfileType(typ) ||
			protojson.Unmarshal(binding.Value, value) != nil || !validProfileValue(value, typ) {
			return out, fmt.Errorf("invalid typed binding %q", name)
		}
		binds[key] = profileBind{typ: typ}
		out.params[name] = spanner.GenericColumnValue{Type: typ, Value: value}
	}
	for _, sql := range []string{pair.Baseline, pair.Candidate} {
		statements, err := memefish.ParseStatements("", sql)
		if err != nil || len(statements) != 1 {
			return out, errors.New("each capture requires one parseable GoogleSQL query")
		}
		if _, ok := statements[0].(*ast.QueryStatement); !ok {
			return out, errors.New("profile capture accepts read-only queries")
		}
		if err := checkProfileSQLBindings(sql, binds); err != nil {
			return out, err
		}
	}
	return out, nil
}

func executeProfileWorkload(ctx context.Context, client *spanner.Client, pairs []preparedProfilePair) (profileBatchComparison, error) {
	tx := client.ReadOnlyTransaction()
	defer tx.Close()
	report := profileBatchComparison{
		Version: "v1alpha1", Comparisons: make([]profileComparison, 0, len(pairs)),
	}
	for i, pair := range pairs {
		baseline, err := captureReadProfile(ctx, tx, pair, pair.Baseline)
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("PROFILE workload pair %d baseline: %w", i+1, err)
		}
		candidate, err := captureReadProfile(ctx, tx, pair, pair.Candidate)
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("PROFILE workload pair %d candidate: %w", i+1, err)
		}
		comparison, err := compareProfiles(baseline, candidate)
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
		}
		report.Comparisons = append(report.Comparisons, comparison)
	}
	if timestamp, err := tx.Timestamp(); err == nil {
		report.ReadTimestamp = &timestamp
	}
	return report, nil
}

func captureReadProfile(ctx context.Context, tx *spanner.ReadOnlyTransaction, pair preparedProfilePair, sql string) (*loadedProfile, error) {
	mode := spannerpb.ExecuteSqlRequest_PROFILE
	iter := tx.QueryWithOptions(ctx, spanner.Statement{SQL: sql, Params: pair.params}, spanner.QueryOptions{Mode: &mode})
	defer iter.Stop()
	var rows []*structpb.ListValue
	for {
		row, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		values := make([]*structpb.Value, row.Size())
		for i := range values {
			values[i] = row.ColumnValue(i)
		}
		rows = append(rows, &structpb.ListValue{Values: values})
	}
	stats, err := structpb.NewStruct(iter.QueryStats)
	if err != nil {
		return nil, fmt.Errorf("encode PROFILE statistics: %w", err)
	}
	return validateProfile(&loadedProfile{
		capture: profileCapture{
			Version: "v1alpha1", CaseID: pair.CaseID, SQL: sql, Mode: "PROFILE",
			Complete: true, Bindings: pair.Bindings,
		},
		result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: iter.Metadata.GetRowType()},
			Rows:     rows,
			Stats:    &spannerpb.ResultSetStats{QueryPlan: iter.QueryPlan, QueryStats: stats},
		},
	})
}
