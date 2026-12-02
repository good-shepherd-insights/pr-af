package orch

// rubric.go is the gate-only review path, taken when the caller sends a
// pr-rubric/1 rubric. It runs one reviewer per rubric llm check through the
// existing parallel reviewer and skips the meta-selectors, the review layer
// (evidence verifier, adversary, compound), coverage and consistency. Polish,
// the merge gate and sub-reviews are switched off in config.FromInput.
// The pr-report/1 is built from the raw reviewer findings, before synthesize
// confidence-filters and truncates them.

import (
	"context"
	"encoding/json"

	"github.com/Agent-Field/pr-af/go/internal/gatereport"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

func (o *Orchestrator) runRubricPhases(
	ctx context.Context,
	reviewerFeedback string,
) (schemas.ReviewPlan, []schemas.ScoredFinding, error) {
	rubric := o.config.Rubric // o.prData is set: runAnatomy already checked it
	plan := schemas.ReviewPlan{Dimensions: rubricDimensions(rubric, o.prData.ChangedFiles), CrossRefHints: []string{}, TotalBudget: defaultBudgetAllocation()}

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

	incompleteNames := stringSet(o.incompleteWork())
	incomplete := make(map[string]bool, len(plan.Dimensions))
	for _, d := range plan.Dimensions {
		_, incomplete[d.ID] = incompleteNames[dimensionTaskName(d)]
	}
	report, err := json.Marshal(gatereport.Build(rubric, gatereport.Input{
		PR: *o.prData, PRURL: strp(o.input.PrURL), IntakeType: o.intakeResult.PrType, // Run sets intakeResult first
		Findings: findings, Incomplete: incomplete,
	}))
	if err != nil {
		return schemas.ReviewPlan{}, nil, err
	}
	o.gateReport = report
	return plan, o.synthesize(findings, nil), nil
}

// reviewerBrief is the rubric's reviewer brief; without a rubric it is "",
// which keeps the default brief.
func (o *Orchestrator) reviewerBrief() string {
	if o.config.Rubric == nil {
		return ""
	}
	return o.config.Rubric.ReviewerBrief
}

// rubricDimensions maps each rubric llm check to one reviewer over the changed
// files loc.exclude keeps; the gate key is the dimension ID, so findings carry
// it as dimension_id. With no such files no reviewer runs.
func rubricDimensions(r *gatereport.Rubric, changed []schemas.ChangedFile) []schemas.ReviewDimension {
	var targets []string
	for _, f := range changed {
		if f.Status != "removed" && !r.LOC.Exclude.MatchString(f.Path) {
			targets = append(targets, f.Path)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	var dims []schemas.ReviewDimension
	for _, d := range r.Dimensions {
		for _, c := range d.Checks { // the rubric validator allows one llm check per dimension
			if c.Kind == gatereport.KindLLM {
				dims = append(dims, schemas.ReviewDimension{ID: d.Key, Name: d.Label, ReviewPrompt: c.Brief, TargetFiles: targets})
			}
		}
	}
	return dims
}
