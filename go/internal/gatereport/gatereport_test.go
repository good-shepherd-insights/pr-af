package gatereport

import (
	"encoding/json"
	"os"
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
	if len(r.Dimensions) != 7 || r.Targets.P75 != 400 || r.Dimensions[5].Brief != "" || *r.Dimensions[5].Relevant {
		t.Fatalf("testdata rubric decoded as %+v", r)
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
		net   int
		want  string
	}{
		{"all pass", pass(), 10, "SHIP"},
		{"irrelevant N/M", set(pass(), 5, NotMeasured), 10, "SHIP"},
		{"relevant N/M", set(pass(), 6, NotMeasured), 10, "FIX"},
		{"non-blocking FAIL", set(pass(), 4, Fail), 10, "FIX"},
		{"over p75", pass(), 401, "FIX"},
		{"blocking FAIL at low LOC", set(pass(), 3, Fail), 5, "BLOCK"},
	} {
		if got := decide(r, tc.gates, tc.net); got.Status != tc.want {
			t.Errorf("%s: verdict = %+v, want %s", tc.name, got, tc.want)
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
	if rep.Verdict.Status != "BLOCK" || !strings.Contains(rep.Rules.FixIf, "400") || rep.PR.URL != "https://github.com/o/r/pull/7" {
		t.Fatalf("report = %+v", rep)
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
