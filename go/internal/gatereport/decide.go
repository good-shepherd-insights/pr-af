package gatereport

import (
	"fmt"
	"slices"
	"strings"
)

// Gate statuses. N/M (not measured) never counts as a pass.
const (
	Pass        = "PASS"
	Fail        = "FAIL"
	NotMeasured = "N/M"
)

// checkResult is one check's outcome.
type checkResult struct {
	status   string
	metric   string
	evidence []Evidence
}

// scoreGate makes a dimension's gate from its check result. A FAIL needs a
// new-side citation: a FAIL left with none is N/M, never PASS.
func scoreGate(key string, res checkResult) Gate {
	g := Gate{Key: key, Status: res.status, Metric: res.metric, Evidence: res.evidence}
	if g.Status == Fail && len(g.Evidence) == 0 {
		g.Status = NotMeasured
	}
	return g
}

// merge runs a dimension's checks and combines their results: FAIL on any
// cited FAIL; else N/M if a required check is not PASS or only optional N/M
// checks ran; else PASS. Metrics are joined.
func (e ruleEnv) merge(d Dimension) checkResult {
	var merged checkResult
	var metrics []string
	passed, gap := false, false
	for _, c := range d.Checks {
		res := e.check(d.Key, c)
		metrics = append(metrics, res.metric)
		merged.evidence = append(merged.evidence, res.evidence...)
		passed = passed || res.status == Pass
		gap = gap || (res.status != Pass && !c.Optional)
	}
	merged.status = Pass
	if gap || !passed {
		merged.status = NotMeasured
	}
	if len(merged.evidence) > 0 {
		merged.status = Fail
	}
	merged.metric = strings.Join(metrics, " · ")
	return merged
}

// Rules is the verdict rule decide applies, carried in pr-report/1 next to
// the result.
type Rules struct {
	BlockIfAnyFail []string `json:"block_if_any_fail,omitempty"`
	FixIf          string   `json:"fix_if"`
	ShipIf         string   `json:"ship_if"`
	NMCountsAsPass bool     `json:"n_m_counts_as_pass"`

	// BlockIfFailInCentral gates BLOCK only when a FAIL cites a central file.
	BlockIfFailInCentral []string `json:"block_if_fail_in_central,omitempty"`
}

func verdictRules(r *Rubric) Rules {
	return Rules{
		BlockIfAnyFail: r.Verdict.BlockIfFail,
		FixIf:          fmt.Sprintf("not BLOCK and (any gate FAIL, a relevant gate N/M, or net LOC > %d)", r.Targets.P75),
		ShipIf:         fmt.Sprintf("no gate FAIL, every relevant gate PASS and net LOC <= %d", r.Targets.P75),

		BlockIfFailInCentral: r.Verdict.BlockIfFailInCentral,
	}
}

// decide applies verdictRules to the scored gates: BLOCK if a block_if_fail
// gate FAILs; else FIX if any gate FAILs, a relevant gate is N/M, or net LOC
// exceeds targets.p75; else SHIP.
func decide(r *Rubric, gates []Gate, net int) Verdict {
	byKey := make(map[string]Gate, len(gates))
	for _, g := range gates {
		byKey[g.Key] = g
	}
	var hits, reasons []string
	hit := func(rule, reason string) {
		if !slices.Contains(hits, rule) {
			hits = append(hits, rule)
		}
		reasons = append(reasons, reason)
	}
	verdict := func(status string) Verdict {
		return Verdict{Status: status, Reason: strings.Join(reasons, ", "), RuleHit: strings.Join(hits, ",")}
	}

	for _, k := range r.Verdict.BlockIfFail {
		if byKey[k].Status == Fail {
			hit("block_if_any_fail", k+" FAIL")
		}
	}
	for _, k := range r.Verdict.BlockIfFailInCentral {
		if g := byKey[k]; g.Status == Fail && slices.ContainsFunc(g.Evidence, func(e Evidence) bool { return r.isCentral(e.File) }) {
			hit("block_if_fail_in_central", k+" FAIL in central file")
		}
	}
	if len(reasons) > 0 {
		return verdict("BLOCK")
	}

	for _, d := range r.Dimensions {
		switch g := byKey[d.Key]; {
		case g.Status == Fail:
			hit("fix_if_any_fail", d.Key+" FAIL")
		case g.Status != Pass && *d.Relevant:
			hit("fix_if_relevant_n_m", d.Key+" N/M")
		}
	}
	if net > r.Targets.P75 {
		hit("fix_if_net_over_p75", fmt.Sprintf("net LOC %d > %d", net, r.Targets.P75))
	}
	if len(reasons) > 0 {
		return verdict("FIX")
	}
	hit("ship_if", "every relevant gate PASS")
	return verdict("SHIP")
}
