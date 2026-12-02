package orch

// rubric.go is the gate-only path (config.Rubric set): one existing reviewer
// per briefed rubric dimension, then the pr-report/1 from the raw findings,
// before synthesize filters them. The rest of the pipeline is skipped.

import (
	"context"
	"encoding/json"

	"github.com/Agent-Field/pr-af/go/internal/gatereport"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

func (o *Orchestrator) runRubricPhases(ctx context.Context, reviewerFeedback string) (schemas.ReviewPlan, []schemas.ScoredFinding, error) {
	var targets []string // o.prData is set: runAnatomy already checked it
	for _, f := range o.prData.ChangedFiles {
		if f.Status != "removed" {
			targets = append(targets, f.Path)
		}
	}
	plan := schemas.ReviewPlan{CrossRefHints: []string{}, TotalBudget: defaultBudgetAllocation()}
	for _, d := range o.config.Rubric.Dimensions {
		if d.Brief != "" {
			plan.Dimensions = append(plan.Dimensions, schemas.ReviewDimension{ID: d.Key, Name: d.Key, ReviewPrompt: d.Brief, TargetFiles: targets})
		}
	}

	var findings []schemas.ReviewFinding
	if len(plan.Dimensions) > 0 {
		var err error
		if findings, err = o.collectParallelReview(ctx, plan, reviewerFeedback); err != nil {
			return schemas.ReviewPlan{}, nil, err
		}
	}
	for i := range findings {
		findings[i].FilePath = o.normalizePath(findings[i].FilePath)
	}

	o.mu.Lock()
	incomplete := make(map[string]bool, len(plan.Dimensions))
	for _, d := range plan.Dimensions { // a budget stop may have skipped any reviewer
		incomplete[d.ID] = o.incomplete[dimensionTaskName(d)] || o.budgetExhausted
	}
	o.mu.Unlock()
	// Marshal cannot fail: a Report holds only strings, ints, bools and slices.
	o.gateReport, _ = json.Marshal(gatereport.Build(o.config.Rubric, gatereport.Input{
		PR: *o.prData, PRURL: strp(o.input.PrURL), IntakeType: o.intakeResult.PrType, // Run sets intakeResult first
		Findings: findings, Incomplete: incomplete,
	}))
	return plan, o.synthesize(findings, nil), nil
}
