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

// rubricOrchestrator runs the testdata rubric on a one-file PR whose
// duplication reviewer cites added line src/w.go:2 (so the verdict is BLOCK),
// recording every reviewer prompt. Meta-selectors and the review layer fail
// the test; fakeApp panics on any merge-gate or polish .ai() call.
func rubricOrchestrator(t *testing.T, dryRun bool, gh *reviewFixtureGH) (*Orchestrator, *[]string) {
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
		if strings.HasPrefix(in.ReviewPrompt, "Gate: duplication.") {
			// Below the default confidence filter: the gate must still see it.
			findings = append(findings, map[string]any{"title": "copy", "file_path": "src/w.go", "line_start": 2, "severity": "important", "confidence": 0.1})
		}
		return map[string]any{"findings": findings, "sub_reviews": []any{}}, nil
	}
	return o, &prompts
}

// With a rubric, Run runs one reviewer per briefed dimension and nothing else
// and returns the pr-report/1; a dry run posts no check run.
func TestRubricPathRunsOnlyBriefedReviewers(t *testing.T) {
	gh := &reviewFixtureGH{}
	o, prompts := rubricOrchestrator(t, true, gh)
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
	o, _ := rubricOrchestrator(t, false, gh)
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
	o, _ := rubricOrchestrator(t, false, gh)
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

// Org rulesets require this context by name: changing it breaks merges.
func TestGateCheckNameIsStable(t *testing.T) {
	if GateCheckName != "pr-af/gate" {
		t.Fatalf("GateCheckName = %q, want pr-af/gate", GateCheckName)
	}
}
