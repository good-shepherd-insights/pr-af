package gatereport

import (
	"fmt"
	"slices"
)

// ruleEnv is the deterministic PR data checks read.
type ruleEnv struct {
	rubric *Rubric
	in     Input
	loc    LOC
	added  addedLines
}

// RuleParams are a rule check's typed params; each rule reads only its own.
// A nil pointer is a param the rubric did not name.
type RuleParams struct {
	MinNetLines    *int     `json:"min_net_lines"`    // tests_required
	AlwaysForTypes []string `json:"always_for_types"` // tests_required: report types that always need tests
	MaxAddedLines  *int     `json:"max_added_lines"`  // central_file_touched, required
}

// rules is the registry a rubric check names with {"kind":"rule","rule":<name>};
// a new measurement (e.g. a bundle-size delta) is one more entry.
// followup_fix_window needs commit history, which this node does not fetch, so
// it is always N/M.
var rules = map[string]struct {
	run   func(env ruleEnv, p RuleParams) checkResult
	ready func(RuleParams) bool // when set, reports whether the required params are named
}{
	"not_measured":         {run: notMeasured},
	"tests_required":       {run: testsRequired},
	"central_file_touched": {run: centralFileTouched, ready: func(p RuleParams) bool { return p.MaxAddedLines != nil }},
	"followup_fix_window":  {run: notMeasured},
}

// check runs one rubric check.
func (e ruleEnv) check(key string, c Check) checkResult {
	if c.Kind == KindLLM {
		return llmCheck(c, key, e.in, e.added)
	}
	return rules[c.Rule].run(e, c.Params)
}

// notMeasured never passes: the gate stays N/M until a measurement replaces it.
func notMeasured(ruleEnv, RuleParams) checkResult {
	return checkResult{status: NotMeasured, metric: "not measured"}
}

// testsRequired: a change over params.min_net_lines net LOC (default 100), or
// of a report type in params.always_for_types, must add test lines. A FAIL
// cites the first added line of the first code file.
func testsRequired(env ruleEnv, p RuleParams) checkResult {
	const defaultMinNetLines = 100 // REQUIREMENTS: tests on changes over 100 lines
	minNet := defaultMinNetLines
	if p.MinNetLines != nil {
		minNet = *p.MinNetLines
	}
	switch {
	case env.loc.TestLines > 0:
		return checkResult{status: Pass, metric: fmt.Sprintf("+%d test lines", env.loc.TestLines)}
	case env.loc.Net <= minNet && !slices.Contains(p.AlwaysForTypes, env.rubric.prType(env.in.IntakeType)):
		return checkResult{status: Pass, metric: "not required"}
	}
	for _, f := range env.in.PR.ChangedFiles {
		if lines := env.added[f.Path]; len(lines) > 0 && env.rubric.isCode(f.Path) {
			return checkResult{status: Fail, metric: "no tests", evidence: []Evidence{{File: f.Path, Line: lines[0]}}}
		}
	}
	return checkResult{status: Fail, metric: "no tests"}
}

// centralFileTouched FAILs for each central_files match with more than
// params.max_added_lines added lines, citing its first added line.
func centralFileTouched(env ruleEnv, p RuleParams) checkResult {
	res := checkResult{status: Pass}
	for _, f := range env.in.PR.ChangedFiles {
		if f.Additions > *p.MaxAddedLines && env.rubric.isCentral(f.Path) {
			res.status = Fail
			if lines := env.added[f.Path]; len(lines) > 0 {
				res.evidence = append(res.evidence, Evidence{File: f.Path, Line: lines[0]})
			}
		}
	}
	res.metric = fmt.Sprintf("%d central files cited", len(res.evidence))
	return res
}
