package orch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Agent-Field/pr-af/go/internal/config"
	"github.com/Agent-Field/pr-af/go/internal/gatereport"
	"github.com/Agent-Field/pr-af/go/internal/github"
	"github.com/Agent-Field/pr-af/go/internal/hitl"
	"github.com/Agent-Field/pr-af/go/internal/reasoners"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// rubricOrchestrator runs the testdata rubric on a one-file PR, recording every
// reviewer prompt. With dupConfidence > 0 the duplication reviewer cites added
// line src/w.go:2 at that confidence (verdict BLOCK); with 0 no reviewer finds
// anything (verdict SHIP). HITL is off. Meta-selectors and the review layer
// fail the test; fakeApp panics on any merge-gate or polish .ai() call.
func rubricOrchestrator(t *testing.T, dryRun bool, gh *reviewFixtureGH, dupConfidence float64) (*Orchestrator, *[]string) {
	t.Helper()
	raw, err := os.ReadFile("../gatereport/testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/o/r/pull/7"
	in := schemas.ReviewInput{PrURL: &pr, DryRun: dryRun, Rubric: raw, MaxReviewDepth: 2}
	cfg, err := config.ReviewConfig{}.FromInput(in)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rubric == nil || cfg.Comments.MergeGateEnabled || cfg.Comments.PolishEnabled || cfg.Budget.MaxReviewDepth != 0 {
		t.Fatalf("rubric config = merge gate %v, polish %v, depth %d", cfg.Comments.MergeGateEnabled, cfg.Comments.PolishEnabled, cfg.Budget.MaxReviewDepth)
	}

	o := New(Deps{App: &fakeApp{}, GH: gh}, in, cfg)
	o.prData = &schemas.GitHubPRData{Owner: "o", Repo: "r", Number: 7, Title: "Fix widget", HeadSHA: "head7",
		Diff: "diff --git a/src/w.go b/src/w.go\n--- /dev/null\n+++ b/src/w.go\n@@ -0,0 +1,2 @@\n+a\n+b\n",
		ChangedFiles: []schemas.ChangedFile{
			{Path: "src/w.go", Status: "added", Additions: 2},
			{Path: "old.go", Status: "removed", Deletions: 9},
		}}
	o.runIntakeFn = func(context.Context) (schemas.IntakeResult, error) {
		return schemas.IntakeResult{PrType: "bugfix"}, nil
	}
	o.runAnatomyFn = func(context.Context, schemas.IntakeResult) (schemas.AnatomyResult, error) {
		return schemas.AnatomyResult{}, nil
	}
	o.resolveDepthFn = func(schemas.IntakeResult) string { return "standard" }
	o.cleanupFn = func() {}
	o.buildHaxClientFn = func() *hitl.HaxClient { return nil }
	o.rfns.metaSemantic = func(context.Context, reasoners.Deps, reasoners.MetaInput) (map[string]any, error) {
		t.Error("meta-selector ran on the rubric path")
		return nil, errors.New("meta")
	}
	o.rfns.metaMechanical, o.rfns.metaSystemic = o.rfns.metaSemantic, o.rfns.metaSemantic
	o.rfns.adversary = func(context.Context, reasoners.Deps, reasoners.AdversaryInput) (map[string]any, error) {
		t.Error("review layer ran on the rubric path")
		return nil, errors.New("adversary")
	}

	var mu sync.Mutex
	var prompts []string
	o.rfns.reviewDim = func(_ context.Context, _ reasoners.Deps, in reasoners.ReviewDimensionInput) (map[string]any, error) {
		if in.MaxDepth != 0 || strings.Join(in.TargetFiles, ",") != "src/w.go" {
			t.Errorf("reviewer input: max_depth=%d targets=%v", in.MaxDepth, in.TargetFiles)
		}
		mu.Lock()
		prompts = append(prompts, in.ReviewPrompt)
		mu.Unlock()
		findings := []any{}
		if dupConfidence > 0 && strings.HasPrefix(in.ReviewPrompt, "Gate: duplication.") {
			findings = append(findings, map[string]any{"title": "copy", "file_path": "src/w.go", "line_start": 2, "severity": "important", "confidence": dupConfidence})
		}
		return map[string]any{"findings": findings, "sub_reviews": []any{}}, nil
	}
	return o, &prompts
}

// With a rubric, Run runs one reviewer per briefed dimension and nothing else
// and returns the pr-report/1; a dry run posts no check run.
func TestRubricPathRunsOnlyBriefedReviewers(t *testing.T) {
	gh := &reviewFixtureGH{}
	// Below the default confidence filter: the gate must still see it.
	o, prompts := rubricOrchestrator(t, true, gh, 0.1)
	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(*prompts) != 6 || slices.ContainsFunc(*prompts, func(p string) bool { return strings.Contains(p, "optimization") }) {
		t.Errorf("reviewers = %d, want one per briefed dimension (6, no optimization)", len(*prompts))
	}
	var rep gatereport.Report
	if err := json.Unmarshal(res.GateReport, &rep); err != nil {
		t.Fatalf("gate_report: %v (%s)", err, res.GateReport)
	}
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "duplication FAIL" || rep.LOC.Net != -7 || rep.PR.Type != "fix" {
		t.Fatalf("report = %s", res.GateReport)
	}
	if len(gh.checkRuns) != 0 || len(gh.reviews) != 0 {
		t.Errorf("dry run posted %d check runs, %d reviews", len(gh.checkRuns), len(gh.reviews))
	}
}

// Not a dry run: the verdict is posted once as the pr-af/gate check run on the
// head SHA, with the verdict as title and the gate table as summary.
func TestRubricPathPostsGateCheckRun(t *testing.T) {
	gh := &reviewFixtureGH{}
	o, _ := rubricOrchestrator(t, false, gh, 0.1)
	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.checkRuns) != 1 {
		t.Fatalf("check runs = %+v, want 1", gh.checkRuns)
	}
	run := gh.checkRuns[0]
	if run.Name != "pr-af/gate" || run.HeadSHA != "head7" || run.Conclusion != "failure" || run.Title != "BLOCK: duplication FAIL" ||
		!strings.Contains(run.Summary, "| duplication | FAIL |") || !strings.Contains(run.Summary, "`src/w.go:2`") {
		t.Errorf("check run = %+v", run)
	}
	if len(res.GateReport) == 0 || len(res.Metadata.IncompleteWork) != 0 {
		t.Errorf("gate_report %s, incomplete_work %v", res.GateReport, res.Metadata.IncompleteWork)
	}
}

// A token that cannot create check runs (403) does not fail the review: the
// report is still returned and the missing check run is listed as incomplete.
func TestRubricPathCheckRunFailureStaysVisible(t *testing.T) {
	gh := &reviewFixtureGH{checkErr: &github.APIError{StatusCode: 403, Body: "Resource not accessible by personal access token"}}
	o, _ := rubricOrchestrator(t, false, gh, 0.1)
	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.GateReport) == 0 || !slices.Contains(res.Metadata.IncompleteWork, "pr-af/gate check run not posted") {
		t.Errorf("gate_report %s, incomplete_work %v", res.GateReport, res.Metadata.IncompleteWork)
	}
}

func TestCheckConclusion(t *testing.T) {
	for verdict, want := range map[string]string{gatereport.Ship: "success", gatereport.Fix: "failure", gatereport.Block: "failure"} {
		if got := checkConclusion(verdict); got != want {
			t.Errorf("checkConclusion(%s) = %s, want %s", verdict, got, want)
		}
	}
}

// Under HITL the check run is posted as soon as the report is built, never
// after a human: before approval is requested when there are findings, and
// also on a zero-findings SHIP, where HITL skips approval and posts no review.
func TestRubricCheckRunDoesNotWaitForHITL(t *testing.T) {
	for _, tc := range []struct {
		name          string
		dupConfidence float64
		conclusion    string
		approvals     int
	}{
		{"findings: posted before approval", 0.9, "failure", 1},
		{"zero-findings SHIP: posted without approval", 0, "success", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &reviewFixtureGH{}
			o, _ := rubricOrchestrator(t, false, gh, tc.dupConfidence)
			o.buildHaxClientFn = func() *hitl.HaxClient { return &hitl.HaxClient{} }
			o.approvalWebhookFn = func() *string { return nil }
			approvals := 0
			o.requestApprovalFn = func(context.Context, hitl.RequestReviewApprovalArgs) hitl.ReviewDecision {
				approvals++
				if len(gh.checkRuns) != 1 {
					t.Errorf("check runs when approval was requested = %d, want 1", len(gh.checkRuns))
				}
				return hitl.ReviewDecision{Action: hitl.ActionReject}
			}
			if _, err := o.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if approvals != tc.approvals || len(gh.checkRuns) != 1 || gh.checkRuns[0].Conclusion != tc.conclusion || len(gh.reviews) != 0 {
				t.Errorf("approvals %d, check runs %+v, reviews %d; want %d approvals, one %s run, no review",
					approvals, gh.checkRuns, len(gh.reviews), tc.approvals, tc.conclusion)
			}
		})
	}
}

// A HITL rerun posts a new pr-af/gate check run for the re-reviewed diff, which
// supersedes the first on GitHub, and a successful later post clears the
// earlier failure: incomplete_work describes the latest run only.
func TestRubricCheckRunRerunSupersedes(t *testing.T) {
	gh := &reviewFixtureGH{checkErr: &github.APIError{StatusCode: 502, Body: "bad gateway"}}
	o, _ := rubricOrchestrator(t, false, gh, 0)
	o.config.HITL.MaxReviewRevisions = 1
	o.rfns.reviewDim = func(_ context.Context, _ reasoners.Deps, in reasoners.ReviewDimensionInput) (map[string]any, error) {
		gate := "Gate: tests." // first pass: a non-blocking FAIL (FIX)
		if in.ReviewerFeedback != "" {
			gate = "Gate: duplication." // rerun: a blocking FAIL (BLOCK)
		}
		findings := []any{}
		if strings.HasPrefix(in.ReviewPrompt, gate) {
			findings = append(findings, map[string]any{"title": "x", "file_path": "src/w.go", "line_start": 2, "severity": "important", "confidence": 0.9})
		}
		return map[string]any{"findings": findings, "sub_reviews": []any{}}, nil
	}
	o.buildHaxClientFn = func() *hitl.HaxClient { return &hitl.HaxClient{} }
	o.approvalWebhookFn = func() *string { return nil }
	approvals := 0
	o.requestApprovalFn = func(_ context.Context, args hitl.RequestReviewApprovalArgs) hitl.ReviewDecision {
		approvals++
		if len(gh.checkRuns) != approvals {
			t.Errorf("approval %d requested after %d check runs, want %d", approvals, len(gh.checkRuns), approvals)
		}
		if approvals == 1 {
			gh.checkErr = nil // the rerun's post succeeds
			return hitl.ReviewDecision{Action: hitl.ActionRerun, Instructions: "look again"}
		}
		selected := map[string]struct{}{}
		for _, f := range args.Findings {
			selected[f.ID] = struct{}{}
		}
		return hitl.ReviewDecision{Action: hitl.ActionPost, SelectedFindingIDs: selected}
	}

	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if approvals != 2 || len(gh.checkRuns) != 2 {
		t.Fatalf("approvals %d, check runs %+v; want 2 and 2", approvals, gh.checkRuns)
	}
	for i, want := range []string{"FIX: tests FAIL", "BLOCK: duplication FAIL"} {
		if run := gh.checkRuns[i]; run.Name != GateCheckName || run.HeadSHA != "head7" || run.Title != want || run.Conclusion != "failure" {
			t.Errorf("check run %d = %+v, want %q on head7", i+1, run, want)
		}
	}
	var rep gatereport.Report
	if err := json.Unmarshal(res.GateReport, &rep); err != nil || rep.Verdict.Status != gatereport.Block {
		t.Errorf("gate_report = %s (%v), want the rerun's BLOCK", res.GateReport, err)
	}
	if slices.Contains(res.Metadata.IncompleteWork, GateCheckName+" check run not posted") {
		t.Errorf("incomplete_work %v still lists the superseded failed post", res.Metadata.IncompleteWork)
	}
}
