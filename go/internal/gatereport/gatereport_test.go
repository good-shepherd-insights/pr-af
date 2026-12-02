package gatereport

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// fixtureDiff adds src/app.ts:11-12 (10 and 13 are context, one line removed)
// and src/app.config.ts:2-12 (a central file under the testdata rubric).
const fixtureDiff = "diff --git a/src/app.ts b/src/app.ts\n" +
	"--- a/src/app.ts\n+++ b/src/app.ts\n" +
	"@@ -10,3 +10,4 @@ func\n ctx10\n-old\n+new11\n+new12\n ctx13\n" +
	"diff --git a/src/app.config.ts b/src/app.config.ts\n" +
	"--- a/src/app.config.ts\n+++ b/src/app.config.ts\n" +
	"@@ -1,1 +1,12 @@\n a\n+b\n+c\n+d\n+e\n+f\n+g\n+h\n+i\n+j\n+k\n+l\n"

func rawRubric(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustParse(t *testing.T, raw string) *Rubric {
	t.Helper()
	r, err := Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return r
}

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

func TestParseValidation(t *testing.T) {
	raw := rawRubric(t)
	if r, err := Parse(nil); r != nil || err != nil {
		t.Fatalf("absent rubric: got %v, %v", r, err)
	}
	if r, err := Parse(json.RawMessage("null")); r != nil || err != nil {
		t.Fatalf("null rubric: got %v, %v", r, err)
	}
	mustParse(t, raw)

	for name, tc := range map[string]struct{ old, new, want string }{
		"missing relevant": {`"relevant": false,`, ``, `dimension "optimization": must set relevant`},
		"wrong schema":     {`"pr-rubric/1"`, `"pr-rubric/2"`, "schema must be"},
		"unknown rule":     {`"rule": "not_measured"`, `"rule": "bundle_size"`, `unknown rule "bundle_size"`},
		"unknown kind":     {`{"kind": "rule", "rule": "not_measured"}`, `{"kind": "lint"}`, "check kind"},
		"bad severity":     {`"fail_min_severity": "important", "brief": "Slop`, `"fail_min_severity": "high", "brief": "Slop`, "fail_min_severity"},
		"verdict key":      {`"fix_if_fail": ["tests"`, `"fix_if_fail": ["speed"`, `unknown dimension "speed"`},
		"pr type gap":      {`"infra": "feature",`, ``, `pr_type_map["infra"]`},
		"pr type value":    {`"docs": "feature"`, `"docs": "docs"`, `pr_type_map["docs"]`},
		"bad regex":        {`"central_files": ["`, `"central_files": ["(?<=x)", "`, "error parsing regexp"},
		"targets":          {`"p75": 400`, `"p75": 100`, "targets"},
		"repeated key":     {`"key": "slop"`, `"key": "coupling"`, "repeated"},
	} {
		t.Run(name, func(t *testing.T) {
			mutated := strings.Replace(raw, tc.old, tc.new, 1)
			if mutated == raw {
				t.Fatalf("fixture text %q not found", tc.old)
			}
			_, err := Parse(json.RawMessage(mutated))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestOptimizationIsAnOpenOwnerDecision(t *testing.T) {
	raw := rawRubric(t)
	r := mustParse(t, raw)
	d := r.Dimensions[slices.IndexFunc(r.Dimensions, func(d Dimension) bool { return d.Key == "optimization" })]
	if *d.Relevant || len(d.Checks) != 1 || d.Checks[0].Rule != "not_measured" {
		t.Fatalf("optimization dimension = %+v", d)
	}
	if !strings.Contains(raw, `"owner_decision": "OPEN`) {
		t.Fatal("testdata must flag optimization relevance as the owner's open decision")
	}
	rep := Build(r, Input{PR: fixturePR()})
	if g := gateByKey(t, rep, "optimization"); g.Status != NotMeasured || g.Metric != notMeasuredMetric {
		t.Fatalf("optimization gate = %+v, want N/M not measured", g)
	}
	if !slices.Contains(rep.Gaps, "optimization: no measurement rule") {
		t.Fatalf("non-relevant N/M must leave a gap line, gaps = %v", rep.Gaps)
	}
}

func TestCountLOC(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	loc, files := countLOC(r, []schemas.ChangedFile{
		{Path: "src/a.ts", Additions: 10, Deletions: 4},
		{Path: "src/components/ServiceBlocks.astro", Additions: 5},    // "lock" substring stays code
		{Path: "src/latest/feed.ts", Additions: 3, Deletions: 1},      // "latest/" is not a test path
		{Path: "pnpm-lock.yaml", Additions: 400, Deletions: 300},      // lockfile
		{Path: "docs/guide.md", Additions: 50},                        // docs
		{Path: "src/a.spec.ts", Additions: 20, Deletions: 2},          // test
		{Path: "tests/e2e.ts", Additions: 7},                          // root tests count as tests, not code
		{Path: "go/internal/x/x_test.go", Additions: 9, Deletions: 9}, // Go test
	})
	want := LOC{Net: 13, Added: 18, Removed: 5, FilesTouched: 3, TestLines: 36}
	if loc != want {
		t.Fatalf("LOC = %+v, want %+v", loc, want)
	}
	if len(files) != 3 || files[1].path != "src/components/ServiceBlocks.astro" {
		t.Fatalf("code files = %+v", files)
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
	if res.status != Fail || res.dropped != 3 || len(res.evidence) != 1 || res.evidence[0] != (Evidence{"src/app.ts", 12, "dup issue"}) {
		t.Fatalf("llmCheck = %+v", res)
	}

	// No patch (binary or oversized file): nothing can be cited, so the FAIL loses
	// all its evidence and the gate is N/M, never PASS.
	g, gaps := scoreGate(Dimension{Key: "dup", Checks: []Check{check}},
		[]checkResult{llmCheck(check, "dup", Input{Findings: []schemas.ReviewFinding{finding("dup", "logo.png", 1, "critical")}}, added)})
	if g.Status != NotMeasured || !slices.Contains(gaps, "dup: fail without diff citation") {
		t.Fatalf("no-patch citation: gate = %+v gaps = %v", g, gaps)
	}
}

func TestLLMCheckNeverPassesUnfinishedReview(t *testing.T) {
	check := Check{Kind: KindLLM, FailMinSeverity: "important"}
	for name, in := range map[string]Input{
		"incomplete": {Incomplete: map[string]bool{"dup": true}},
		"stopped":    {Stopped: true},
	} {
		if res := llmCheck(check, "dup", in, addedLines{}); res.status != NotMeasured {
			t.Errorf("%s: status = %s, want N/M", name, res.status)
		}
	}
	if res := llmCheck(check, "dup", Input{}, addedLines{}); res.status != Pass {
		t.Errorf("completed with no findings: status = %s, want PASS", res.status)
	}
}

func TestRules(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	added := parseAdded(fixtureDiff)
	env := func(net, tests int, prType string) ruleEnv {
		return ruleEnv{rubric: r, added: added, prType: prType,
			loc:   LOC{Net: net, TestLines: tests},
			files: []fileLOC{{"src/app.ts", 2, 1}, {"src/app.config.ts", 11, 0}}}
	}
	params := map[string]int{"min_net_lines": 100}
	for name, tc := range map[string]struct {
		env    ruleEnv
		status string
		why    string
	}{
		"small feature":       {env(100, 0, "feature"), Pass, ""},
		"large with tests":    {env(500, 12, "feature"), Pass, ""},
		"large without tests": {env(101, 0, "feature"), Fail, "net +101 LOC, no tests"},
		"fix without test":    {env(3, 0, "fix"), Fail, "fix without regression test"},
	} {
		res := testsRequired(tc.env, params)
		if res.status != tc.status {
			t.Errorf("%s: status = %s, want %s", name, res.status, tc.status)
		}
		if tc.status == Fail && (len(res.evidence) != 1 || res.evidence[0] != (Evidence{"src/app.config.ts", 2, tc.why})) {
			t.Errorf("%s: evidence = %+v", name, res.evidence)
		}
	}

	if res := testsRequired(env(100, 0, "feature"), nil); res.status != Pass {
		t.Errorf("missing min_net_lines, net 100: status = %s, want PASS (default 100)", res.status)
	}
	if res := testsRequired(env(101, 0, "feature"), nil); res.status != Fail {
		t.Errorf("missing min_net_lines, net 101: status = %s, want FAIL (default 100)", res.status)
	}

	if res := centralFileTouched(env(0, 0, "feature"), map[string]int{"max_added_lines": 10}); res.status != Fail ||
		len(res.evidence) != 1 || res.evidence[0].File != "src/app.config.ts" || res.evidence[0].Line != 2 {
		t.Fatalf("central file over limit = %+v", res)
	}
	if res := centralFileTouched(env(0, 0, "feature"), map[string]int{"max_added_lines": 11}); res.status != Pass {
		t.Fatalf("central file within limit = %+v", res)
	}
	if res := rules["followup_fix_window"](ruleEnv{}, nil); res.status != NotMeasured || res.gap != "history not fetched" {
		t.Fatalf("followup_fix_window without history = %+v", res)
	}
}

func TestScoreGateOptionalCheck(t *testing.T) {
	d := Dimension{Key: "k", Checks: []Check{{Kind: KindLLM}, {Kind: kindRule, Optional: true}}}
	g, gaps := scoreGate(d, []checkResult{{status: Pass, metric: "0 findings"}, {status: NotMeasured, metric: "not measured", gap: "history not fetched"}})
	if g.Status != Pass || !slices.Equal(gaps, []string{"k: history not fetched"}) {
		t.Fatalf("optional N/M: gate = %+v gaps = %v", g, gaps)
	}
	d.Checks[1].Optional = false
	if g, _ := scoreGate(d, []checkResult{{status: Pass}, {status: NotMeasured}}); g.Status != NotMeasured {
		t.Fatalf("required N/M: gate status = %s, want N/M", g.Status)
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
		"all pass":                {nil, 150, "SHIP", "ship"},
		"net at p75":              {nil, 400, "SHIP", "ship"},
		"net over p75":            {nil, 401, "FIX", "net_loc_over_p75"},
		"blocking gate fails":     {map[string]Gate{"slop": fail("src/a.ts")}, 5, "BLOCK", "block_if_fail"},
		"central bolt-on":         {map[string]Gate{"extensibility": fail("src/app.config.ts")}, 5, "BLOCK", "block_if_fail_in_central"},
		"bolt-on outside central": {map[string]Gate{"extensibility": fail("src/a.ts")}, 5, "FIX", "fix_if_fail"},
		"tests fail":              {map[string]Gate{"tests": fail("src/a.ts")}, 5, "FIX", "fix_if_fail"},
		"relevant gate N/M":       {map[string]Gate{"duplication": {Status: NotMeasured}}, 5, "FIX", "relevant_not_measured"},
		"non-relevant N/M":        {map[string]Gate{"optimization": {Status: NotMeasured}}, 5, "SHIP", "ship"},
		"block beats fix":         {map[string]Gate{"coupling": fail("src/a.ts"), "tests": fail("src/a.ts")}, 900, "BLOCK", "block_if_fail"},
		"fix reasons accumulate":  {map[string]Gate{"tests": fail("src/a.ts"), "patchwork": {Status: NotMeasured}}, 401, "FIX", "relevant_not_measured,fix_if_fail,net_loc_over_p75"},
	} {
		if v := decide(r, gates(tc.over), tc.net); v.Status != tc.status || v.RuleHit != tc.rules {
			t.Errorf("%s: verdict = %+v, want %s by %s", name, v, tc.status, tc.rules)
		}
	}

	// Flipping the owner's open decision: a relevant optimization N/M forces FIX.
	*r.Dimensions[slices.IndexFunc(r.Dimensions, func(d Dimension) bool { return d.Key == "optimization" })].Relevant = true
	if v := decide(r, gates(map[string]Gate{"optimization": {Status: NotMeasured}}), 5); v.Status != "FIX" {
		t.Errorf("relevant optimization N/M: verdict = %+v, want FIX", v)
	}
}

// Gate keys are data: a rubric with keys the owner's rubric never uses still
// routes through the same verdict lists.
func TestDecideIsGenericOverKeys(t *testing.T) {
	r := mustParse(t, `{"schema":"pr-rubric/1",
		"dimensions":[{"key":"alpha","relevant":true,"checks":[{"kind":"rule","rule":"tests_required"}]},
		              {"key":"beta","relevant":false,"checks":[{"kind":"rule","rule":"not_measured"}]}],
		"verdict":{"block_if_fail":["alpha"],"fix_if_fail":["beta"]},
		"targets":{"median":10,"p75":20},"loc":{"exclude":"\\.md$","test":"_test\\.go$"},
		"pr_type_map":{"feature":"feature","bugfix":"fix","refactor":"feature","docs":"feature","infra":"feature","mixed":"optimization"}}`)
	rep := Build(r, Input{PR: fixturePR()})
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
	if rep.LOC != (LOC{Net: 12, Added: 13, Removed: 1, FilesTouched: 2, TestLines: 30}) {
		t.Fatalf("loc = %+v", rep.LOC)
	}
	for key, want := range map[string]string{
		"duplication": Fail, "coupling": Fail, "slop": NotMeasured, "patchwork": Pass,
		"extensibility": NotMeasured, "optimization": NotMeasured, "tests": Pass,
	} {
		if g := gateByKey(t, rep, key); g.Status != want {
			t.Errorf("gate %s = %s (%+v), want %s", key, g.Status, g, want)
		}
	}
	if rep.Verdict.Status != "BLOCK" || rep.Verdict.Reason != "duplication FAIL, coupling FAIL" {
		t.Fatalf("verdict = %+v", rep.Verdict)
	}
	if len(rep.Gaps) != maxGaps || rep.Gaps[0] != "1 citations off added lines dropped" {
		t.Fatalf("gaps = %v", rep.Gaps)
	}
	if !reflect.DeepEqual(rep.Files[:2], []File{
		{Path: "src/app.config.ts", Net: 11, FailedGates: []string{"coupling"}},
		{Path: "src/app.ts", Net: 1, FailedGates: []string{"duplication"}},
	}) {
		t.Fatalf("files = %+v", rep.Files)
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
		if !strings.Contains(string(b), `"context":{"baseline":null}`) {
			t.Errorf("%s: baseline must be null: %s", name, b)
		}
	}
}
