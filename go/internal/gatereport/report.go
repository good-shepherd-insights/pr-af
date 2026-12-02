package gatereport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Agent-Field/pr-af/go/internal/diffengine"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// Gate statuses. N/M (not measured) never counts as a pass.
const (
	Pass        = "PASS"
	Fail        = "FAIL"
	NotMeasured = "N/M"
)

// Verdicts, decided from the gates only.
const (
	Ship  = "SHIP"
	Fix   = "FIX"
	Block = "BLOCK"
)

// Input is what the orchestrator knows once the rubric reviewers have run.
type Input struct {
	PR         schemas.GitHubPRData
	PRURL      string
	IntakeType string
	Findings   []schemas.ReviewFinding // raw reviewer findings; DimensionID is the gate key
	Incomplete map[string]bool         // gate keys whose reviewer did not complete
}

// Report is a pr-report/1 document (testdata/pr-schema.json).
type Report struct {
	Schema  string `json:"schema"`
	Project struct {
		Name string `json:"name"`
	} `json:"project"`
	PR struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		URL    string `json:"url,omitempty"`
		Type   string `json:"type"`
	} `json:"pr"`
	LOC     LOC      `json:"loc"`
	Targets *Targets `json:"targets,omitempty"`
	Verdict Verdict  `json:"verdict"`
	Rules   struct {
		BlockIfAnyFail []string `json:"block_if_any_fail"`
		FixIf          string   `json:"fix_if"`
		ShipIf         string   `json:"ship_if"`
		NMCountsAsPass bool     `json:"n_m_counts_as_pass"` // always false
	} `json:"rules"`
	Gates []Gate `json:"gates"`
}

// LOC counts the per-file Additions/Deletions git or GitHub reported for code
// files: those neither loc.test nor loc.exclude matches. It is context only and
// never enters the verdict.
type LOC struct {
	Net          int `json:"net"`
	FilesTouched int `json:"files_touched"`
}

// Verdict is SHIP, FIX or BLOCK; Status names the rules entry that produced it.
type Verdict struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// Gate is one rubric dimension scored on the PR diff.
type Gate struct {
	Key      string     `json:"key"`
	Status   string     `json:"status"`
	Metric   string     `json:"metric"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Evidence is a new-side file:line the PR adds.
type Evidence struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Build scores every rubric dimension on the PR diff and decides the verdict.
func Build(r *Rubric, in Input) Report {
	added := addedLines(in.PR.Diff)
	rep := Report{Schema: "pr-report/1", LOC: r.countLOC(in.PR.ChangedFiles), Targets: r.Targets}
	for _, d := range r.Dimensions {
		rep.Gates = append(rep.Gates, scoreGate(d, in, added))
	}
	rep.Project.Name = in.PR.Repo
	rep.PR.Number, rep.PR.Title, rep.PR.URL = in.PR.Number, in.PR.Title, in.PRURL
	rep.PR.Type = prType(in.IntakeType, in.PR.Title)
	rep.Verdict = decide(r, rep.Gates)
	relevant := strings.Join(r.relevantKeys(), ", ")
	rep.Rules.BlockIfAnyFail = r.Verdict.BlockIfFail
	rep.Rules.FixIf = "not BLOCK and (any gate FAIL or a relevant gate N/M; relevant: " + relevant + ")"
	rep.Rules.ShipIf = "no gate FAIL and every relevant gate PASS (relevant: " + relevant + ")"
	return rep
}

func (r *Rubric) countLOC(changed []schemas.ChangedFile) LOC {
	var loc LOC
	for _, f := range changed {
		if !r.test.MatchString(f.Path) && !r.exclude.MatchString(f.Path) {
			loc.Net += f.Additions - f.Deletions
			loc.FilesTouched++
		}
	}
	return loc
}

// addedLines maps each file in the unified diff to its added new-side lines.
func addedLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	for _, f := range diffengine.ParseUnifiedDiff(diff) {
		out[f.Path] = map[int]bool{}
		for _, h := range f.Hunks {
			n := h.NewStart
			for _, line := range strings.Split(h.Content, "\n") {
				if strings.HasPrefix(line, "+") {
					out[f.Path][n] = true
				}
				if !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, `\`) {
					n++ // added and context lines take a new-side line
				}
			}
		}
	}
	return out
}

// scoreGate FAILs a gate on findings above schemas.DefaultSeverity (the rung
// that is visible but not a blocker) that cite an added line. Other failing
// findings are dropped; a gate left with only dropped ones, or whose reviewer
// did not complete or has no brief, is N/M.
func scoreGate(d Dimension, in Input, added map[string]map[int]bool) Gate {
	g := Gate{Key: d.Key, Status: NotMeasured, Metric: "not measured"}
	if d.Brief == "" {
		return g
	}
	cutoff, found := slices.Index(schemas.ValidSeverities, schemas.DefaultSeverity), 0
	for _, f := range in.Findings {
		if f.DimensionID != d.Key || slices.Index(schemas.ValidSeverities, f.Severity) >= cutoff {
			continue
		}
		found++
		if added[f.FilePath][f.LineStart] {
			g.Evidence = append(g.Evidence, Evidence{File: f.FilePath, Line: f.LineStart})
		}
	}
	switch {
	case len(g.Evidence) > 0:
		g.Status, g.Metric = Fail, fmt.Sprintf("%d of %d findings cited", len(g.Evidence), found)
	case found > 0:
		g.Metric = fmt.Sprintf("%d findings uncited", found)
	case in.Incomplete[d.Key]:
		g.Metric = "reviewer did not complete"
	default:
		g.Status, g.Metric = Pass, "0 findings"
	}
	return g
}

// decide: BLOCK if a block_if_fail gate FAILs; else FIX if any gate FAILs or a
// relevant gate is N/M; else SHIP. Only gates decide: LOC is not an input.
func decide(r *Rubric, gates []Gate) Verdict {
	var block, fix []string
	for i, d := range r.Dimensions {
		switch g := gates[i]; {
		case g.Status == Fail && slices.Contains(r.Verdict.BlockIfFail, d.Key):
			block = append(block, d.Key+" FAIL")
		case g.Status == Fail:
			fix = append(fix, d.Key+" FAIL")
		case g.Status == NotMeasured && *d.Relevant:
			fix = append(fix, d.Key+" N/M")
		}
	}
	switch {
	case len(block) > 0:
		return Verdict{Status: Block, Reason: strings.Join(block, ", ")}
	case len(fix) > 0:
		return Verdict{Status: Fix, Reason: strings.Join(fix, ", ")}
	}
	return Verdict{Status: Ship, Reason: "every relevant gate PASS"}
}

// prType maps intake's pr_type and a conventional "perf" title onto the report
// type; every other PR defaults to "feature".
func prType(intake, title string) string {
	switch {
	case intake == "bugfix":
		return "fix"
	case strings.HasPrefix(title, "perf"):
		return "optimization"
	}
	return "feature"
}

// Summary renders the verdict, one row per gate and the net LOC (as context)
// as Markdown, for a check run or any other text sink.
func (rep Report) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**: %s\n\n| Gate | Status | Metric | Evidence |\n|---|---|---|---|\n", rep.Verdict.Status, rep.Verdict.Reason)
	for _, g := range rep.Gates {
		cites := make([]string, len(g.Evidence))
		for i, e := range g.Evidence {
			cites[i] = fmt.Sprintf("`%s:%d`", e.File, e.Line)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", g.Key, g.Status, g.Metric, strings.Join(cites, " "))
	}
	fmt.Fprintf(&b, "\nNet LOC %d in %d code files (context only, not part of the verdict).\n", rep.LOC.Net, rep.LOC.FilesTouched)
	return b.String()
}
