package gatereport

import "fmt"

const notMeasuredMetric = "not measured"

// checkResult is one check's outcome. dropped counts reviewer citations that
// were not on an added line.
type checkResult struct {
	status   string
	metric   string
	evidence []Evidence
	gap      string
	dropped  int
}

// ruleEnv is the deterministic PR data a rule reads.
type ruleEnv struct {
	rubric *Rubric
	loc    LOC
	files  []fileLOC
	added  addedLines
	prType string
}

type rule func(env ruleEnv, params map[string]int) checkResult

// rules is the registry a rubric check names with {"kind":"rule","rule":<name>}.
// A new measurement (e.g. a bundle-size delta) is one more entry.
// followup_fix_window needs commit history, which this node does not fetch, so
// like not_measured it is always N/M and never passes.
var rules = map[string]rule{
	"not_measured":         unmeasured("no measurement rule"),
	"tests_required":       testsRequired,
	"central_file_touched": centralFileTouched,
	"followup_fix_window":  unmeasured("history not fetched"),
}

func unmeasured(gap string) rule {
	return func(ruleEnv, map[string]int) checkResult {
		return checkResult{status: NotMeasured, metric: notMeasuredMetric, gap: gap}
	}
}

// testsRequired: a change over params.min_net_lines net LOC, or any fix, must
// add test lines. A FAIL cites the first added line of the largest code file.
func testsRequired(env ruleEnv, params map[string]int) checkResult {
	isFix := env.prType == "fix"
	minNet, ok := params["min_net_lines"]
	if !ok {
		minNet = 100 // REQUIREMENTS: changes over 100 lines include tests
	}
	switch {
	case env.loc.TestLines > 0:
		return checkResult{status: Pass, metric: fmt.Sprintf("+%d test lines", env.loc.TestLines)}
	case !isFix && env.loc.Net <= minNet:
		return checkResult{status: Pass, metric: "not required"}
	}
	why := fmt.Sprintf("net +%d LOC, no tests", env.loc.Net)
	if isFix {
		why = "fix without regression test"
	}
	res := checkResult{status: Fail, metric: "no tests"}
	var largest fileLOC
	for _, f := range env.files {
		if len(env.added[f.path]) > 0 && f.added > largest.added {
			largest = f
		}
	}
	if ev, ok := env.added.first(largest.path, why); ok {
		res.evidence = []Evidence{ev}
	}
	return res
}

// centralFileTouched FAILs for each central_files match with more than
// params.max_added_lines added lines.
func centralFileTouched(env ruleEnv, params map[string]int) checkResult {
	touched := 0
	var evidence []Evidence
	for _, f := range env.files {
		if f.added <= params["max_added_lines"] || !env.rubric.isCentral(f.path) {
			continue
		}
		touched++
		if ev, ok := env.added.first(f.path, fmt.Sprintf("central file +%d lines", f.added)); ok {
			evidence = append(evidence, ev)
		}
	}
	res := checkResult{status: Pass, metric: fmt.Sprintf("%d central files", touched), evidence: evidence}
	if touched > 0 {
		res.status = Fail
	}
	return res
}
