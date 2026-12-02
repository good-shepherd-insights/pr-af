package orch

// rubric.go is the gate-only path (config.Rubric set): one existing reviewer
// per briefed rubric dimension, then the pr-report/1 from the raw findings,
// before synthesize filters them. The rest of the pipeline is skipped. finish
// publishes the report (publishGateReport).

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Agent-Field/pr-af/go/internal/gatereport"
	"github.com/Agent-Field/pr-af/go/internal/github"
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
	rep := gatereport.Build(o.config.Rubric, gatereport.Input{
		PR: *o.prData, PRURL: strp(o.input.PrURL), IntakeType: o.intakeResult.PrType, // Run sets intakeResult first
		Findings: findings, Incomplete: incomplete,
	})
	o.gateReport = &rep
	return plan, o.synthesize(findings, nil), nil
}

// GateCheckName is the check run the gate result is posted as. Org rulesets
// require it by name, so it must stay stable.
const GateCheckName = "pr-af/gate"

// publishGateReport attaches the pr-report/1 to result. Unless this is a dry
// run or there is no PR URL (postReview's rule), it also posts the verdict as
// the GateCheckName check run on the head SHA. Unlike the review, the check run
// does not depend on the HITL post decision: it is the gate status, not
// comments. A failed post is logged like postReview and listed in
// metadata.incomplete_work. Without a rubric it does nothing.
func (o *Orchestrator) publishGateReport(ctx context.Context, result *schemas.ReviewResult) {
	if o.gateReport == nil {
		return
	}
	// Marshal cannot fail: a Report holds only strings, ints, bools, pointers and slices.
	result.GateReport, _ = json.Marshal(o.gateReport)
	if o.input.DryRun || strp(o.input.PrURL) == "" {
		return
	}
	v := o.gateReport.Verdict
	err := o.deps.GH.CreateCheckRun(ctx, o.prData.Owner, o.prData.Repo, github.CheckRun{
		Name: GateCheckName, HeadSHA: o.prData.HeadSHA, Conclusion: checkConclusion(v.Status),
		Title: v.Status + ": " + v.Reason, Summary: o.gateReport.Summary(),
	})
	if err != nil {
		fmt.Printf("[PR-AF] Failed to post %s check run (check runs need a GitHub App installation token with checks:write): %v\n", GateCheckName, err)
		result.Metadata.IncompleteWork = append(result.Metadata.IncompleteWork, GateCheckName+" check run not posted")
	}
}

// checkConclusion passes the check only on SHIP; FIX and BLOCK fail it.
func checkConclusion(verdict string) string {
	if verdict == gatereport.Ship {
		return "success"
	}
	return "failure"
}
