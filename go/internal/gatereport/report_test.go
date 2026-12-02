package gatereport

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// fixtureDiff adds src/app.ts:11-12 (10 and 13 are context, one line removed)
// and src/app.config.ts:2-12.
const fixtureDiff = "diff --git a/src/app.ts b/src/app.ts\n" +
	"--- a/src/app.ts\n+++ b/src/app.ts\n" +
	"@@ -10,3 +10,4 @@ func\n ctx10\n-old\n+new11\n+new12\n ctx13\n" +
	"diff --git a/src/app.config.ts b/src/app.config.ts\n" +
	"--- a/src/app.config.ts\n+++ b/src/app.config.ts\n" +
	"@@ -1,1 +1,12 @@\n a\n+b\n+c\n+d\n+e\n+f\n+g\n+h\n+i\n+j\n+k\n+l\n"

func fixturePR() schemas.GitHubPRData {
	return schemas.GitHubPRData{
		Owner: "o", Repo: "r", Number: 7, Title: "Add gate", Author: "dev", BaseSHA: "b0", HeadSHA: "h1",
		Diff: fixtureDiff,
		ChangedFiles: []schemas.ChangedFile{
			{Path: "src/app.ts", Additions: 2, Deletions: 1},
			{Path: "src/app.config.ts", Additions: 11},
			{Path: "package-lock.json", Additions: 900, Deletions: 3},
			{Path: "src/app.test.ts", Additions: 30},
		},
	}
}

func finding(dim, file string, line int, sev schemas.Severity) schemas.ReviewFinding {
	return schemas.ReviewFinding{DimensionID: dim, FilePath: file, LineStart: line, Severity: sev, Title: dim + " issue"}
}

func gateByKey(t *testing.T, rep Report, key string) Gate {
	t.Helper()
	for _, g := range rep.Gates {
		if g.Key == key {
			return g
		}
	}
	t.Fatalf("gate %q missing", key)
	return Gate{}
}

func dimension(r *Rubric, key string) *Dimension {
	return &r.Dimensions[slices.IndexFunc(r.Dimensions, func(d Dimension) bool { return d.Key == key })]
}

func TestCountLOC(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	loc := countLOC(r, []schemas.ChangedFile{
		{Path: "src/a.ts", Additions: 10, Deletions: 4},
		{Path: "src/components/ServiceBlocks.astro", Additions: 5},    // "lock" substring stays code
		{Path: "src/latest/feed.ts", Additions: 3, Deletions: 1},      // "latest/" is not a test path
		{Path: "pnpm-lock.yaml", Additions: 400, Deletions: 300},      // lockfile
		{Path: "docs/guide.md", Additions: 50},                        // docs
		{Path: "src/a.spec.ts", Additions: 20, Deletions: 2},          // test
		{Path: "tests/e2e.ts", Additions: 7},                          // root tests count as tests, not code
		{Path: "go/internal/x/x_test.go", Additions: 9, Deletions: 9}, // Go test
	})
	if want := (LOC{Net: 13, FilesTouched: 3, TestLines: 36}); loc != want {
		t.Fatalf("LOC = %+v, want %+v", loc, want)
	}
}

func TestEvidenceKeepsOnlyAddedLines(t *testing.T) {
	added := parseAdded(fixtureDiff)
	if !slices.Equal(added["src/app.ts"], []int{11, 12}) {
		t.Fatalf("added lines = %v, want [11 12]", added["src/app.ts"])
	}
	check := Check{Kind: KindLLM, FailMinSeverity: "important"}
	in := Input{Findings: []schemas.ReviewFinding{
		finding("dup", "src/app.ts", 12, "critical"),   // kept
		finding("dup", "src/app.ts", 10, "important"),  // context line
		finding("dup", "src/app.ts", 14, "important"),  // past the hunk
		finding("dup", "src/other.ts", 11, "critical"), // file not in the diff
		finding("dup", "src/app.ts", 11, "suggestion"), // below fail_min_severity: ignored, not dropped
		finding("other", "src/app.ts", 11, "critical"), // another gate
	}}
	res := llmCheck(check, "dup", in, added)
	if res.status != Fail || res.metric != "1/4 findings cited" || len(res.evidence) != 1 || res.evidence[0] != (Evidence{"src/app.ts", 12}) {
		t.Fatalf("llmCheck = %+v", res)
	}

	// No patch (binary or oversized file): nothing can be cited, so the FAIL loses
	// all its evidence and the gate is N/M, never PASS.
	noPatch := Input{Findings: []schemas.ReviewFinding{finding("dup", "logo.png", 1, "critical")}}
	if g := scoreGate("dup", llmCheck(check, "dup", noPatch, added)); g.Status != NotMeasured || g.Metric != "0/1 findings cited" {
		t.Fatalf("no-patch citation: gate = %+v, want N/M", g)
	}
}

func TestLLMCheckNeverPassesUnfinishedReview(t *testing.T) {
	check := Check{Kind: KindLLM, FailMinSeverity: "important"}
	if res := llmCheck(check, "dup", Input{Incomplete: map[string]bool{"dup": true}}, addedLines{}); res.status != NotMeasured {
		t.Errorf("incomplete: status = %s, want N/M", res.status)
	}
	if res := llmCheck(check, "dup", Input{}, addedLines{}); res.status != Pass {
		t.Errorf("completed with no findings: status = %s, want PASS", res.status)
	}
}

func TestDecideMatrix(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	gates := func(over map[string]Gate) []Gate {
		var out []Gate
		for _, d := range r.Dimensions {
			g, ok := over[d.Key]
			if !ok {
				g.Status = Pass
			}
			g.Key = d.Key
			out = append(out, g)
		}
		return out
	}
	fail := func(file string) Gate { return Gate{Status: Fail, Evidence: []Evidence{{File: file, Line: 1}}} }
	for name, tc := range map[string]struct {
		over          map[string]Gate
		net           int
		status, rules string
	}{
		"all pass":                {nil, 150, "SHIP", "ship_if"},
		"net at p75":              {nil, 400, "SHIP", "ship_if"},
		"net over p75":            {nil, 401, "FIX", "fix_if_net_over_p75"},
		"blocking gate fails":     {map[string]Gate{"slop": fail("src/a.ts")}, 5, "BLOCK", "block_if_any_fail"},
		"non-blocking gate fails": {map[string]Gate{"extensibility": fail("src/a.ts")}, 5, "FIX", "fix_if_any_fail"},
		"relevant gate N/M":       {map[string]Gate{"duplication": {Status: NotMeasured}}, 5, "FIX", "fix_if_relevant_n_m"},
		"block beats fix":         {map[string]Gate{"coupling": fail("src/a.ts"), "extensibility": fail("src/a.ts")}, 900, "BLOCK", "block_if_any_fail"},
		"fix reasons accumulate":  {map[string]Gate{"patchwork": {Status: NotMeasured}, "extensibility": fail("src/a.ts")}, 401, "FIX", "fix_if_relevant_n_m,fix_if_any_fail,fix_if_net_over_p75"},
	} {
		if v := decide(r, gates(tc.over), tc.net); v.Status != tc.status || v.RuleHit != tc.rules {
			t.Errorf("%s: verdict = %+v, want %s by %s", name, v, tc.status, tc.rules)
		}
	}

	// A measured FAIL never ships, relevant or not (REQUIREMENTS §11). A
	// non-relevant N/M does not stop SHIP; making the gate relevant does.
	*dimension(r, "duplication").Relevant = false
	r.Verdict.BlockIfFail = nil
	if v := decide(r, gates(map[string]Gate{"duplication": fail("src/a.ts")}), 5); v.Status != "FIX" || v.RuleHit != "fix_if_any_fail" {
		t.Errorf("non-relevant FAIL: verdict = %+v, want FIX", v)
	}
	nm := map[string]Gate{"duplication": {Status: NotMeasured}}
	if v := decide(r, gates(nm), 5); v.Status != "SHIP" {
		t.Errorf("non-relevant N/M: verdict = %+v, want SHIP", v)
	}
	*dimension(r, "duplication").Relevant = true
	if v := decide(r, gates(nm), 5); v.Status != "FIX" {
		t.Errorf("relevant N/M: verdict = %+v, want FIX", v)
	}
}

// Gate keys are data: a rubric with keys the owner's rubric never uses still
// routes through the same verdict lists.
func TestDecideIsGenericOverKeys(t *testing.T) {
	r := mustParse(t, `{"schema":"pr-rubric/1",
		"dimensions":[{"key":"alpha","relevant":true,"checks":[{"kind":"llm","brief":"a","fail_min_severity":"critical"}]},
		              {"key":"beta","relevant":false,"checks":[{"kind":"llm","brief":"b","fail_min_severity":"suggestion"}]}],
		"verdict":{"block_if_fail":["alpha"]},
		"targets":{"median":10,"p75":20},"loc":{"exclude":"\\.md$","test":"_test\\.go$"},
		"pr_type_map":{"feature":"feature","bugfix":"fix","refactor":"feature","docs":"feature","infra":"feature","mixed":"optimization"}}`)
	rep := Build(r, Input{PR: fixturePR(), Findings: []schemas.ReviewFinding{
		finding("alpha", "src/app.ts", 11, "critical"), finding("beta", "src/app.ts", 12, "suggestion"),
	}})
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "alpha FAIL" {
		t.Fatalf("verdict = %+v, want BLOCK on alpha", rep.Verdict)
	}
	if rep.PR.Type != "optimization" {
		t.Fatalf("unknown intake type must map through the catch-all, got %q", rep.PR.Type)
	}
}

func TestBuildReport(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	rep := Build(r, Input{
		PR:         fixturePR(),
		PRURL:      "https://github.com/o/r/pull/7",
		IntakeType: "bugfix",
		Findings: []schemas.ReviewFinding{
			finding("duplication", "src/app.ts", 11, "important"),
			finding("slop", "src/app.ts", 10, "critical"), // context line: dropped
		},
		Incomplete: map[string]bool{"extensibility": true},
	})

	if rep.Schema != "pr-report/1" || rep.Project != (Project{"r", "https://github.com/o/r"}) || rep.PR.Type != "fix" || rep.PR.Head != "h1" {
		t.Fatalf("header = %+v %+v %+v", rep.Schema, rep.Project, rep.PR)
	}
	if rep.LOC != (LOC{Net: 12, FilesTouched: 2, TestLines: 30}) || rep.Targets != r.Targets {
		t.Fatalf("loc = %+v targets = %+v", rep.LOC, rep.Targets)
	}
	for key, want := range map[string]string{
		"duplication": Fail, "coupling": Fail, "slop": NotMeasured, "patchwork": Pass, "extensibility": NotMeasured,
		"optimization": NotMeasured, "tests": Pass,
	} {
		if g := gateByKey(t, rep, key); g.Status != want {
			t.Errorf("gate %s = %s (%+v), want %s", key, g.Status, g, want)
		}
	}
	if g := gateByKey(t, rep, "duplication"); !slices.Equal(g.Evidence, []Evidence{{"src/app.ts", 11}}) || g.Metric != "1/1 findings cited" {
		t.Fatalf("duplication gate = %+v", g)
	}
	if g := gateByKey(t, rep, "extensibility"); g.Metric != "reviewer did not complete" {
		t.Fatalf("extensibility gate = %+v", g)
	}
	if g := gateByKey(t, rep, "slop"); g.Metric != "0/1 findings cited" {
		t.Fatalf("slop gate = %+v, want N/M with its citation count", g)
	}
	// src/app.config.ts adds 11 lines, over coupling's central max_added_lines of 10.
	if g := gateByKey(t, rep, "coupling"); !slices.Equal(g.Evidence, []Evidence{{"src/app.config.ts", 2}}) || g.Metric != "0 findings · 1 central files cited" {
		t.Fatalf("coupling gate = %+v", g)
	}
	if g := gateByKey(t, rep, "tests"); g.Metric != "+30 test lines" {
		t.Fatalf("tests gate = %+v", g)
	}
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "duplication FAIL, coupling FAIL" || rep.Verdict.RuleHit != "block_if_any_fail" {
		t.Fatalf("verdict = %+v", rep.Verdict)
	}
}

func TestReportMatchesSchema(t *testing.T) {
	c := jsonschema.NewCompiler()
	c.Draft = jsonschema.Draft2020
	c.AssertFormat = true
	schema, err := c.Compile("testdata/pr-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	r := mustParse(t, rawRubric(t))
	full := Input{PR: fixturePR(), PRURL: "https://github.com/o/r/pull/7", IntakeType: "feature",
		Findings: []schemas.ReviewFinding{finding("patchwork", "src/app.ts", 12, "critical")}}
	local := Input{PR: schemas.GitHubPRData{Title: "Local Diff Review", Diff: fixtureDiff}, IntakeType: "docs"}
	for name, in := range map[string]Input{"pr_url": full, "diff_text": local} {
		b, err := json.Marshal(Build(r, in))
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(doc); err != nil {
			t.Errorf("%s: %s\n%#v", name, b, err)
		}
		var got struct{ Rules map[string]json.RawMessage }
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"block_if_any_fail", "fix_if", "ship_if"} {
			if got.Rules[key] == nil {
				t.Errorf("%s: rules.%s missing: %s", name, key, b)
			}
		}
		if string(got.Rules["n_m_counts_as_pass"]) != "false" || !strings.Contains(string(got.Rules["fix_if"]), "400") {
			t.Errorf("%s: rules = %s", name, b)
		}
	}
}
