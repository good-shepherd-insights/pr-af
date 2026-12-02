package gatereport

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// fixtureDiff adds src/app.ts:11-12 (10 and 13 are context, one line removed).
const fixtureDiff = "diff --git a/src/app.ts b/src/app.ts\n" +
	"--- a/src/app.ts\n+++ b/src/app.ts\n" +
	"@@ -10,3 +10,4 @@ func f() {\n ctx\n-old\n+new1\n+new2\n ctx\n"

func fixturePR() schemas.GitHubPRData {
	return schemas.GitHubPRData{Repo: "r", Number: 7, Title: "Add app", Diff: fixtureDiff, ChangedFiles: []schemas.ChangedFile{
		{Path: "src/app.ts", Additions: 2, Deletions: 1},
		{Path: "src/app.test.ts", Additions: 30},
		{Path: "README.md", Additions: 50},
		{Path: "pnpm-lock.yaml", Additions: 900, Deletions: 10},
	}}
}

func rawRubric(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustParse(t *testing.T, m map[string]any) *Rubric {
	t.Helper()
	b, _ := json.Marshal(m)
	r, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func finding(key, file string, line int, sev schemas.Severity) schemas.ReviewFinding {
	return schemas.ReviewFinding{DimensionID: key, FilePath: file, LineStart: line, Severity: sev}
}

func gate(rep Report, key string) Gate {
	for _, g := range rep.Gates {
		if g.Key == key {
			return g
		}
	}
	return Gate{}
}

func TestParse(t *testing.T) {
	if r, err := Parse(nil); r != nil || err != nil {
		t.Fatalf("absent rubric = %v, %v", r, err)
	}
	r := mustParse(t, rawRubric(t))
	if len(r.Dimensions) != 7 || r.Targets == nil || r.Targets.P75 != 400 || r.Dimensions[5].Brief != "" || *r.Dimensions[5].Relevant {
		t.Fatalf("testdata rubric decoded as %+v", r)
	}
	noTargets := rawRubric(t)
	delete(noTargets, "targets") // optional chart reference marks
	if r := mustParse(t, noTargets); r.Targets != nil {
		t.Fatalf("rubric without targets decoded targets %+v", r.Targets)
	}
	for name, mutate := range map[string]func(m map[string]any){
		"schema":        func(m map[string]any) { m["schema"] = "pr-rubric/2" },
		"no dimensions": func(m map[string]any) { m["dimensions"] = []any{} },
		"repeated key":  func(m map[string]any) { dims(m)[1]["key"] = "duplication" },
		"relevant":      func(m map[string]any) { delete(dims(m)[0], "relevant") },
		"block key":     func(m map[string]any) { m["verdict"] = map[string]any{"block_if_fail": []any{"nope"}} },
		"loc.test":      func(m map[string]any) { delete(m["loc"].(map[string]any), "test") },
		"bad regex":     func(m map[string]any) { m["loc"].(map[string]any)["exclude"] = "(" },
	} {
		m := rawRubric(t)
		mutate(m)
		b, _ := json.Marshal(m)
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: invalid rubric accepted", name)
		}
	}
}

func dims(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, d := range m["dimensions"].([]any) {
		out = append(out, d.(map[string]any))
	}
	return out
}

func TestLOCUsesRubricRegexes(t *testing.T) {
	got := mustParse(t, rawRubric(t)).countLOC(fixturePR().ChangedFiles)
	if got != (LOC{Net: 1, FilesTouched: 1}) {
		t.Fatalf("loc = %+v", got)
	}
}

func TestEvidenceOnlyFromAddedLines(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	rep := Build(r, Input{PR: fixturePR(), Incomplete: map[string]bool{"tests": true}, Findings: []schemas.ReviewFinding{
		finding("duplication", "src/app.ts", 11, "important"), // added: cited
		finding("duplication", "src/app.ts", 10, "critical"),  // context line: dropped
		finding("coupling", "src/app.ts", 13, "important"),    // context line: dropped, gate N/M
		finding("coupling", "src/other.ts", 11, "important"),  // not in the diff: dropped
		finding("slop", "src/app.ts", 12, "suggestion"),       // below the fail rung: ignored
	}})
	want := map[string]string{"duplication": Fail, "coupling": NotMeasured, "slop": Pass, "optimization": NotMeasured, "tests": NotMeasured}
	for key, status := range want {
		if g := gate(rep, key); g.Status != status {
			t.Errorf("%s = %+v, want %s", key, g, status)
		}
	}
	if ev := gate(rep, "duplication").Evidence; len(ev) != 1 || ev[0] != (Evidence{File: "src/app.ts", Line: 11}) {
		t.Errorf("duplication evidence = %+v", ev)
	}
}

func TestVerdictMatrix(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	pass := func() []Gate {
		gs := make([]Gate, len(r.Dimensions))
		for i, d := range r.Dimensions {
			gs[i] = Gate{Key: d.Key, Status: Pass}
		}
		return gs
	}
	set := func(gs []Gate, i int, status string) []Gate { gs[i].Status = status; return gs }
	for _, tc := range []struct {
		name  string
		gates []Gate
		want  string
	}{
		{"all pass", pass(), "SHIP"},
		{"irrelevant N/M", set(pass(), 5, NotMeasured), "SHIP"},
		{"relevant N/M", set(pass(), 6, NotMeasured), "FIX"},
		{"non-blocking FAIL", set(pass(), 4, Fail), "FIX"},
		{"blocking FAIL", set(pass(), 3, Fail), "BLOCK"},
	} {
		if got := decide(r, tc.gates); got.Status != tc.want {
			t.Errorf("%s: verdict = %+v, want %s", tc.name, got, tc.want)
		}
	}
}

// Net LOC is reported but never decides: the same gates give the same verdict
// at any size, with or without the targets reference marks.
func TestVerdictIgnoresLOC(t *testing.T) {
	noTargets := rawRubric(t)
	delete(noTargets, "targets")
	for _, r := range []*Rubric{mustParse(t, rawRubric(t)), mustParse(t, noTargets)} {
		for _, additions := range []int{0, 100000} {
			pr := fixturePR()
			pr.ChangedFiles[0].Additions = additions
			rep := Build(r, Input{PR: pr})
			if rep.LOC.Net != additions-1 || rep.Verdict != (Verdict{Status: "SHIP", Reason: "every relevant gate PASS"}) {
				t.Errorf("net %d, targets %v: verdict = %+v", rep.LOC.Net, r.Targets, rep.Verdict)
			}
		}
	}
}

func TestSummary(t *testing.T) {
	rep := Build(mustParse(t, rawRubric(t)), Input{PR: fixturePR(),
		Findings: []schemas.ReviewFinding{finding("duplication", "src/app.ts", 11, "important")}})
	got := rep.Summary()
	for _, want := range []string{
		"**BLOCK**: duplication FAIL",
		"| duplication | FAIL | 1 of 1 findings cited | `src/app.ts:11` |",
		"| optimization | N/M | not measured |  |",
		"| tests | PASS | 0 findings |  |",
		"Net LOC 1 in 1 code files (context only",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
}

func TestPRType(t *testing.T) {
	for _, tc := range [][3]string{{"bugfix", "x", "fix"}, {"refactor", "perf: faster", "optimization"}, {"docs", "x", "feature"}} {
		if got := prType(tc[0], tc[1]); got != tc[2] {
			t.Errorf("prType(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

func TestReportMatchesPRSchema(t *testing.T) {
	c := jsonschema.NewCompiler()
	c.Draft = jsonschema.Draft2020
	c.AssertFormat = true
	schema, err := c.Compile("testdata/pr-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	rep := Build(mustParse(t, rawRubric(t)), Input{PR: fixturePR(), PRURL: "https://github.com/o/r/pull/7", IntakeType: "feature",
		Findings: []schemas.ReviewFinding{finding("patchwork", "src/app.ts", 12, "critical")}})
	if rep.Verdict.Status != "BLOCK" || rep.Targets.P75 != 400 || rep.PR.URL != "https://github.com/o/r/pull/7" {
		t.Fatalf("report = %+v", rep)
	}
	for _, rule := range []string{rep.Rules.FixIf, rep.Rules.ShipIf} {
		if regexp.MustCompile(`(?i)\b(loc|lines?)\b`).MatchString(rule) || !strings.Contains(rule, "relevant: duplication, coupling, slop, patchwork, extensibility, tests") {
			t.Errorf("rule %q must name the relevant gates and never LOC", rule)
		}
	}
	b, _ := json.Marshal(rep)
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("pr-report/1 fails pr-schema.json: %v\n%s", err, b)
	}
	if !strings.Contains(string(b), `"n_m_counts_as_pass":false`) {
		t.Errorf("rules must carry n_m_counts_as_pass:false: %s", b)
	}
}
