package orch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Agent-Field/pr-af/go/internal/config"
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
			findings = append(findings, map[string]any{
				"title": "copied helper", "file_path": "src/w.ts", "line_start": 2, "severity": "important", "confidence": 0.9,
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
	if len(res.Findings) != 1 || res.Findings[0].DimensionID != "duplication" || res.Findings[0].FilePath != "src/w.ts" {
		t.Fatalf("findings = %+v, want one carrying dimension_id duplication", res.Findings)
	}
}

func TestDefaultReviewerInputHasNoStaticBrief(t *testing.T) {
	in, err := json.Marshal(reasoners.ReviewDimensionInput{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(in), "static_brief") {
		t.Fatalf("default reviewer input must not carry static_brief: %s", in)
	}
}
