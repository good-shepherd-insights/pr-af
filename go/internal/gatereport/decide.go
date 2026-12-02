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

// scoreGate combines a dimension's check results. FAIL needs at least one
// new-side citation. A FAIL left with no citation, a required check that is
// N/M, or a gate with nothing measured is N/M. Anything else is PASS.
func scoreGate(d Dimension, results []checkResult) (Gate, []string) {
	g := Gate{Key: d.Key, Label: d.Label, Status: Pass}
	var metrics, gaps []string
	measured, unmeasured := false, false
	for i, res := range results {
		metrics = append(metrics, res.metric)
		if res.gap != "" {
			gaps = append(gaps, d.Key+": "+res.gap)
		}
		switch {
		case res.status == Fail && len(res.evidence) > 0:
			g.Evidence = append(g.Evidence, res.evidence...)
			measured = true
		case res.status == Fail:
			gaps = append(gaps, d.Key+": fail without diff citation")
			unmeasured = true
		case res.status == NotMeasured:
			unmeasured = unmeasured || !d.Checks[i].Optional
		default:
			measured = true
		}
	}
	switch {
	case len(g.Evidence) > 0:
		g.Status = Fail
	case unmeasured || !measured:
		g.Status = NotMeasured
	}
	g.Metric = strings.Join(metrics, " · ")
	return g, gaps
}

// decide applies the rubric's verdict lists to the scored gates:
// BLOCK if a block_if_fail gate FAILs, or a block_if_fail_in_central gate FAILs
// with a citation in a central file; FIX if a fix_if_fail gate FAILs, a
// relevant gate is not PASS, or net LOC exceeds targets.p75; SHIP otherwise.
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
			hit("block_if_fail", k+" FAIL")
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
		case g.Status == Fail && slices.Contains(r.Verdict.FixIfFail, d.Key):
			hit("fix_if_fail", d.Key+" FAIL")
		case g.Status == Fail && *d.Relevant:
			hit("relevant_fail", d.Key+" FAIL")
		case g.Status == NotMeasured && *d.Relevant:
			hit("relevant_not_measured", d.Key+" N/M")
		}
	}
	if net > r.Targets.P75 {
		hit("net_loc_over_p75", fmt.Sprintf("net LOC %d > %d", net, r.Targets.P75))
	}
	if len(reasons) > 0 {
		return verdict("FIX")
	}
	hit("ship", "all relevant gates PASS")
	return verdict("SHIP")
}
