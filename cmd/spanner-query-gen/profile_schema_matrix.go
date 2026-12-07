package main

import (
	"context"
	"fmt"
)

const profileSchemaMatrixMode = "schema_matrix"

type profileSchemaMatrixReport struct {
	Version string `json:"version"`
	Mode    string `json:"mode"`
	// Each pair captures a fresh baseline as well as its candidate.
	Candidates []profileBatchComparison `json:"candidates"`
}

func captureSchemaProfileComparisons(ctx context.Context, opts profileSchemaPairOptions, candidates []string, deps profileSeededDeps) (any, error) {
	if len(candidates) == 1 {
		opts.CandidateDDL = candidates[0]
		return captureSchemaPairProfiles(ctx, opts, deps)
	}
	pairs := make([]preparedProfileSchemaPair, len(candidates))
	for i, candidate := range candidates {
		opts.CandidateDDL = candidate
		var err error
		pairs[i], err = prepareProfileSchemaPair(opts)
		if err != nil {
			return nil, fmt.Errorf("candidate %d: %w", i+1, err)
		}
	}
	report := profileSchemaMatrixReport{Version: "v1alpha1", Mode: profileSchemaMatrixMode,
		Candidates: make([]profileBatchComparison, 0, len(pairs))}
	for i, pair := range pairs {
		captured, err := executeProfileSchemaPair(ctx, pair, deps)
		if err != nil {
			return nil, fmt.Errorf("candidate %d: %w", i+1, err)
		}
		report.Candidates = append(report.Candidates, captured)
	}
	return report, nil
}
