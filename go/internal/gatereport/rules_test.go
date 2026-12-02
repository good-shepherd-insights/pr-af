package gatereport

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

func intp(n int) *int { return &n }

func runRule(name string, env ruleEnv, p RuleParams) checkResult {
	return rules[name].run(env, p)
}

func TestUnmeasuredRulesNeverPass(t *testing.T) {
	env := ruleEnv{rubric: mustParse(t, rawRubric(t)), in: Input{PR: fixturePR()}}
	for _, name := range []string{"not_measured", "followup_fix_window"} {
		if res := runRule(name, env, RuleParams{}); res.status != NotMeasured || len(res.evidence) != 0 {
			t.Errorf("%s = %+v, want N/M", name, res)
		}
	}
}

func TestTestsRequired(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	pr := schemas.GitHubPRData{ChangedFiles: []schemas.ChangedFile{
		{Path: "package-lock.json", Additions: 50}, // excluded: never cited
		{Path: "src/big.ts", Additions: 101},
	}}
	added := addedLines{"package-lock.json": {1}, "src/big.ts": {7, 8}}
	env := func(net, testLines int, intake string) ruleEnv {
		return ruleEnv{rubric: r, in: Input{PR: pr, IntakeType: intake}, loc: LOC{Net: net, TestLines: testLines}, added: added}
	}

	// min_net_lines unset defaults to 100: tests are required over 100 net lines.
	if res := runRule("tests_required", env(100, 0, "feature"), RuleParams{}); res.status != Pass || res.metric != "not required" {
		t.Errorf("net 100 = %+v, want PASS", res)
	}
	res := runRule("tests_required", env(101, 0, "feature"), RuleParams{})
	if res.status != Fail || !slices.Equal(res.evidence, []Evidence{{"src/big.ts", 7}}) {
		t.Errorf("net 101 = %+v, want FAIL citing src/big.ts:7", res)
	}
	if res := runRule("tests_required", env(101, 0, "feature"), RuleParams{MinNetLines: intp(200)}); res.status != Pass {
		t.Errorf("named min_net_lines 200, net 101 = %+v, want PASS", res)
	}

	fixOnly := RuleParams{AlwaysForTypes: []string{"fix"}}
	if res := runRule("tests_required", env(5, 0, "bugfix"), fixOnly); res.status != Fail || len(res.evidence) != 1 {
		t.Errorf("small fix without tests = %+v, want cited FAIL", res)
	}
	if res := runRule("tests_required", env(5, 0, "feature"), fixOnly); res.status != Pass {
		t.Errorf("small feature = %+v, want PASS", res)
	}
	if res := runRule("tests_required", env(500, 30, "bugfix"), fixOnly); res.status != Pass || res.metric != "+30 test lines" {
		t.Errorf("with test lines = %+v, want PASS", res)
	}
}

func TestCentralFileTouched(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	env := ruleEnv{rubric: r, in: Input{PR: fixturePR()}, added: parseAdded(fixtureDiff)}
	res := runRule("central_file_touched", env, RuleParams{MaxAddedLines: intp(10)})
	if res.status != Fail || !slices.Equal(res.evidence, []Evidence{{"src/app.config.ts", 2}}) {
		t.Errorf("11 lines over max 10 = %+v, want FAIL citing src/app.config.ts:2", res)
	}
	if res := runRule("central_file_touched", env, RuleParams{MaxAddedLines: intp(11)}); res.status != Pass {
		t.Errorf("11 lines at max 11 = %+v, want PASS", res)
	}
}

func TestRuleCheckValidation(t *testing.T) {
	raw := rawRubric(t)
	for name, tc := range map[string]struct{ old, new, want string }{
		"required param missing": {`"params": {"max_added_lines": 10}`, `"params": {}`, `rule "central_file_touched" is missing a required param`},
		"unknown rule":           {`"rule": "not_measured"`, `"rule": "bundle_size"`, `unknown rule "bundle_size"`},
		"central verdict key":    {`"block_if_fail_in_central": ["extensibility"]`, `"block_if_fail_in_central": ["speed"]`, `unknown dimension "speed"`},
	} {
		mutated := strings.Replace(raw, tc.old, tc.new, 1)
		if mutated == raw {
			t.Fatalf("%s: fixture text %q not found", name, tc.old)
		}
		if _, err := Parse(json.RawMessage(mutated)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want containing %q", name, err, tc.want)
		}
	}
}

func TestMergeChecks(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	pr := fixturePR()
	pr.ChangedFiles = append(pr.ChangedFiles, schemas.ChangedFile{Path: "src/routes.ts", Additions: 40}) // central, no patch
	env := ruleEnv{rubric: r, in: Input{PR: pr}, added: parseAdded(pr.Diff)}
	llm := Check{Kind: KindLLM, FailMinSeverity: "important", Brief: "b"} // no findings: PASS
	rule := func(name string, optional bool, max *int) Check {
		return Check{Kind: kindRule, Rule: name, Optional: optional, Params: RuleParams{MaxAddedLines: max}}
	}
	for name, tc := range map[string]struct {
		checks []Check
		want   string
	}{
		"optional N/M ignored":    {[]Check{llm, rule("followup_fix_window", true, nil)}, Pass},
		"only optional N/M":       {[]Check{rule("followup_fix_window", true, nil)}, NotMeasured},
		"required N/M":            {[]Check{llm, rule("not_measured", false, nil)}, NotMeasured},
		"FAIL without citation":   {[]Check{llm, rule("central_file_touched", false, intp(20))}, NotMeasured},
		"cited FAIL beats N/M":    {[]Check{rule("not_measured", false, nil), rule("central_file_touched", false, intp(10))}, Fail},
		"optional cited FAIL":     {[]Check{llm, rule("central_file_touched", true, intp(10))}, Fail},
		"every required one PASS": {[]Check{llm, rule("central_file_touched", false, intp(100))}, Pass},
	} {
		if res := env.merge(Dimension{Key: "coupling", Checks: tc.checks}); res.status != tc.want {
			t.Errorf("%s: merged = %+v, want %s", name, res, tc.want)
		}
	}
	res := env.merge(Dimension{Key: "coupling", Checks: []Check{llm, rule("central_file_touched", false, intp(10))}})
	if res.metric != "0 findings · 1 central files cited" || !slices.Equal(res.evidence, []Evidence{{"src/app.config.ts", 2}}) {
		t.Errorf("merged metric/evidence = %+v", res)
	}
}

func TestBlockIfFailInCentral(t *testing.T) {
	r := mustParse(t, rawRubric(t))
	gates := func(file string) []Gate {
		var out []Gate
		for _, d := range r.Dimensions {
			g := Gate{Key: d.Key, Status: Pass}
			if d.Key == "extensibility" {
				g.Status, g.Evidence = Fail, []Evidence{{File: file, Line: 1}}
			}
			out = append(out, g)
		}
		return out
	}
	if v := decide(r, gates("src/app.config.ts"), 5); v.Status != "BLOCK" || v.RuleHit != "block_if_fail_in_central" || v.Reason != "extensibility FAIL in central file" {
		t.Errorf("central FAIL: verdict = %+v, want BLOCK", v)
	}
	if v := decide(r, gates("src/a.ts"), 5); v.Status != "FIX" || v.RuleHit != "fix_if_any_fail" {
		t.Errorf("non-central FAIL: verdict = %+v, want FIX", v)
	}
	if rules := verdictRules(r); !slices.Equal(rules.BlockIfFailInCentral, []string{"extensibility"}) {
		t.Errorf("report rules = %+v, want block_if_fail_in_central carried", rules)
	}
}

// Optimization is not measured yet: relevant:false keeps its N/M from forcing
// FIX, and the testdata rubric carries the owner's open decision.
func TestOptimizationIsOwnerOpen(t *testing.T) {
	raw := rawRubric(t)
	if d := dimension(mustParse(t, raw), "optimization"); *d.Relevant || d.Checks[0].Rule != "not_measured" {
		t.Fatalf("optimization = %+v", d)
	}
	if !strings.Contains(raw, `"owner_decision": "OPEN: the owner has not decided whether optimization is relevant.`) {
		t.Fatal("optimization lost its owner_decision note")
	}
}
