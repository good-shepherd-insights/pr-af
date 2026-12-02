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
	"github.com/Agent-Field/pr-af/go/internal/reasoners"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// With a rubric, Run runs one reviewer per briefed dimension and nothing else
// (meta-selectors and the review layer fail the test; fakeApp panics on any
// merge-gate or polish .ai() call), and returns the pr-report/1.
func TestRubricPathRunsOnlyBriefedReviewers(t *testing.T) {
	raw, err := os.ReadFile("../gatereport/testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/o/r/pull/7"
	in := schemas.ReviewInput{PrURL: &pr, DryRun: true, Rubric: raw, MaxReviewDepth: 2}
	cfg, err := config.ReviewConfig{}.FromInput(in)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rubric == nil || cfg.Comments.MergeGateEnabled || cfg.Comments.PolishEnabled || cfg.Budget.MaxReviewDepth != 0 {
		t.Fatalf("rubric config = merge gate %v, polish %v, depth %d", cfg.Comments.MergeGateEnabled, cfg.Comments.PolishEnabled, cfg.Budget.MaxReviewDepth)
	}

	o := New(Deps{App: &fakeApp{}}, in, cfg)
	o.prData = &schemas.GitHubPRData{Repo: "r", Number: 7, Title: "Fix widget",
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

	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 6 || slices.ContainsFunc(prompts, func(p string) bool { return strings.Contains(p, "optimization") }) {
		t.Errorf("reviewers = %d, want one per briefed dimension (6, no optimization)", len(prompts))
	}
	var rep gatereport.Report
	if err := json.Unmarshal(res.GateReport, &rep); err != nil {
		t.Fatalf("gate_report: %v (%s)", err, res.GateReport)
	}
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "duplication FAIL" || rep.LOC.Net != -7 || rep.PR.Type != "fix" {
		t.Fatalf("report = %s", res.GateReport)
	}
}
