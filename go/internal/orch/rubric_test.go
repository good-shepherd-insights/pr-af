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

type rubricGH struct{ posts int }

func (*rubricGH) ParsePRURL(string) (string, string, int, error) { return "o", "r", 3, nil }
func (*rubricGH) FetchPR(context.Context, string, string, int) (schemas.GitHubPRData, error) {
	return schemas.GitHubPRData{
		Owner: "o", Repo: "r", Number: 3, Title: "Add widget", HeadSHA: "h",
		Diff: "diff --git a/src/w.ts b/src/w.ts\n--- /dev/null\n+++ b/src/w.ts\n@@ -0,0 +1,2 @@\n+a\n+b\n",
		ChangedFiles: []schemas.ChangedFile{
			{Path: "src/w.ts", Status: "added", Additions: 2},
			{Path: "README.md", Status: "modified", Additions: 4},
		},
	}, nil
}
func (g *rubricGH) PostReview(context.Context, string, string, int, schemas.GitHubReview, string) (map[string]any, error) {
	g.posts++
	return map[string]any{}, nil
}

// The rubric path runs intake, anatomy and one reviewer per llm check, and
// nothing else: every other phase seam and every .ai() call (merge gate,
// polish) fails the test. fakeApp panics on any AI or Harness call.
func TestRubricPathRunsOnlyGateReviewers(t *testing.T) {
	raw, err := os.ReadFile("../gatereport/testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/o/r/pull/3"
	in := schemas.ReviewInput{PrURL: &pr, DryRun: true, Rubric: raw, MaxReviewDepth: 0}
	cfg, err := config.ReviewConfig{}.FromInput(in)
	if err != nil {
		t.Fatal(err)
	}
	gh := &rubricGH{}
	o := New(Deps{App: &fakeApp{}, GH: gh}, in, cfg)
	o.cleanupFn = func() {}

	forbidden := func(phase string) error {
		t.Errorf("%s ran on the rubric path", phase)
		return errors.New(phase)
	}
	o.rfns.intake = func(context.Context, reasoners.Deps, reasoners.IntakeInput) (map[string]any, error) {
		return map[string]any{"pr_type": "feature"}, nil
	}
	o.rfns.anatomy = func(context.Context, reasoners.Deps, reasoners.AnatomyInput) (map[string]any, error) {
		return map[string]any{}, nil
	}
	o.rfns.metaSemantic = func(context.Context, reasoners.Deps, reasoners.MetaInput) (map[string]any, error) {
		return nil, forbidden("meta-selector")
	}
	o.rfns.metaMechanical, o.rfns.metaSystemic = o.rfns.metaSemantic, o.rfns.metaSemantic
	o.rfns.evidenceVerify = func(context.Context, reasoners.Deps, reasoners.EvidenceVerifierInput) (map[string]any, error) {
		return nil, forbidden("evidence verifier")
	}
	o.rfns.adversary = func(context.Context, reasoners.Deps, reasoners.AdversaryInput) (map[string]any, error) {
		return nil, forbidden("adversary")
	}
	o.rfns.compoundFinder = func(context.Context, reasoners.Deps, reasoners.CompoundFinderInput) (map[string]any, error) {
		return nil, forbidden("compound finder")
	}
	o.rfns.coverageGate = func(context.Context, reasoners.Deps, reasoners.CoverageGateInput) (map[string]any, error) {
		return nil, forbidden("coverage")
	}
	o.rfns.extractOblig = func(context.Context, reasoners.Deps, reasoners.ExtractObligationsInput) (map[string]any, error) {
		return nil, forbidden("consistency")
	}

	var mu sync.Mutex
	var briefs []string
	o.rfns.reviewDim = func(_ context.Context, _ reasoners.Deps, in reasoners.ReviewDimensionInput) (map[string]any, error) {
		if in.StaticBrief != cfg.Rubric.ReviewerBrief || in.MaxDepth != 0 || strings.Join(in.TargetFiles, ",") != "src/w.ts" {
			t.Errorf("reviewer input: brief=%q max_depth=%d targets=%v", in.StaticBrief, in.MaxDepth, in.TargetFiles)
		}
		findings := []any{}
		if strings.HasPrefix(in.ReviewPrompt, "Duplication:") {
			// Below the default 0.5 confidence filter: the gate must still see it.
			findings = append(findings, map[string]any{
				"title": "copied helper", "file_path": "src/w.ts", "line_start": 2, "severity": "important", "confidence": 0.3,
			})
		}
		mu.Lock()
		briefs = append(briefs, in.ReviewPrompt)
		mu.Unlock()
		return map[string]any{"findings": findings, "sub_reviews": []any{}}, nil
	}

	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(briefs) != 5 {
		t.Errorf("reviewers run = %d, want one per llm check (5)", len(briefs))
	}
	if gh.posts != 0 {
		t.Errorf("dry_run rubric review posted %d reviews", gh.posts)
	}
	var rep gatereport.Report
	if err := json.Unmarshal(res.GateReport, &rep); err != nil {
		t.Fatalf("gate_report: %v (%s)", err, res.GateReport)
	}
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "duplication FAIL" || rep.LOC.Net != 2 {
		t.Fatalf("report verdict = %+v loc = %+v", rep.Verdict, rep.LOC)
	}
	if ev := rep.Gates[0].Evidence; len(ev) != 1 || ev[0] != (gatereport.Evidence{File: "src/w.ts", Line: 2}) {
		t.Fatalf("duplication evidence = %+v", ev)
	}
}

func TestDefaultPathHasNoGateReport(t *testing.T) {
	b, err := json.Marshal(schemas.ReviewResult{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "gate_report") {
		t.Fatalf("ReviewResult without a rubric must not carry gate_report: %s", b)
	}
	in, err := json.Marshal(reasoners.ReviewDimensionInput{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(in), "static_brief") {
		t.Fatalf("default reviewer input must not carry static_brief: %s", in)
	}
}

// A reviewer the budget skips (here the per-phase review cap, which does not set
// the global exhausted flag) is incomplete on the rubric path, so its gate is
// N/M rather than PASS. The default path is unchanged.
func TestRubricPathMarksSkippedReviewerIncomplete(t *testing.T) {
	dim := schemas.ReviewDimension{ID: "slop", Name: "Slop"}
	for _, rubric := range []*gatereport.Rubric{nil, {}} {
		cfg := config.ReviewConfig{Rubric: rubric}
		cfg.Budget.MaxDurationSeconds, cfg.Budget.MaxCostUSD = 3600, 1
		cfg.Budget.EnforceCostCaps, cfg.Budget.PhaseBudgets = true, map[string]float64{"review": 0}
		o := New(Deps{App: &fakeApp{}}, schemas.ReviewInput{}, cfg)
		o.rfns.reviewDim = func(context.Context, reasoners.Deps, reasoners.ReviewDimensionInput) (map[string]any, error) {
			t.Error("a reviewer ran past the review cap")
			return nil, nil
		}
		plan := schemas.ReviewPlan{Dimensions: []schemas.ReviewDimension{dim}}
		if err := o.runParallelReview(context.Background(), plan, make(chan []schemas.ReviewFinding, 1), 0, "", &dimensionParseStats{}); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(o.incompleteWork(), dimensionTaskName(dim)); got != (rubric != nil) || o.isBudgetExhausted() {
			t.Errorf("rubric=%v: skipped reviewer marked incomplete = %v, want %v", rubric != nil, got, rubric != nil)
		}
	}
}
