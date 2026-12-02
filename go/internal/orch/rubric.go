package orch

// rubric.go is the gate-only path (config.Rubric set): one existing reviewer
// per briefed rubric dimension, then the pr-report/1 from the raw findings,
// before synthesize filters them, posted at once as a check run. The rest of
// the pipeline is skipped; finish attaches the report (attachGateReport).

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
	o.gate.report = &rep
	o.postGateCheck(ctx)
	return plan, o.synthesize(findings, nil), nil
}

// gateState is the rubric path's per-run state: the latest report and whether
// posting its check run failed.
type gateState struct {
	report   *gatereport.Report
	checkErr error
}

// GateCheckName is the check run the gate result is posted as. Org rulesets
// require it by name, so it must stay stable.
const GateCheckName = "pr-af/gate"

// postGateCheck posts the latest report as the GateCheckName check run on the
// reviewed head SHA as soon as it is built, so a required check never waits
// for HITL approval. Each HITL rerun posts again, and GitHub shows the newest
// run of a name. Like postReview it posts nothing on a dry run or without a PR
// URL, and logs failures; the last failure is kept for attachGateReport.
func (o *Orchestrator) postGateCheck(ctx context.Context) {
	if o.input.DryRun || strp(o.input.PrURL) == "" {
		return
	}
	v := o.gate.report.Verdict
	o.gate.checkErr = o.deps.GH.CreateCheckRun(ctx, o.prData.Owner, o.prData.Repo, github.CheckRun{
		Name: GateCheckName, HeadSHA: o.prData.HeadSHA, Conclusion: checkConclusion(v.Status),
		Title: v.Status + ": " + v.Reason, Summary: o.gate.report.Summary(),
	})
	if o.gate.checkErr != nil {
		fmt.Printf("[PR-AF] Failed to post %s check run (check runs need a GitHub App installation token with checks:write): %v\n", GateCheckName, o.gate.checkErr)
	}
}

// attachGateReport puts the pr-report/1 on result and lists a check run that
// could not be posted in metadata.incomplete_work. Without a rubric it does
// nothing.
func (o *Orchestrator) attachGateReport(result *schemas.ReviewResult) {
	if o.gate.report == nil {
		return
	}
	// Marshal cannot fail: a Report holds only strings, ints, bools, pointers and slices.
	result.GateReport, _ = json.Marshal(o.gate.report)
	if o.gate.checkErr != nil {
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
