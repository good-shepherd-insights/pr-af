package gatereport

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

const reportSchema = "pr-report/1"

// maxGaps is the pr-report/1 gaps slot count.
const maxGaps = 3

// Input is what the orchestrator knows once the rubric reviewers have run.
type Input struct {
	PR         schemas.GitHubPRData
	PRURL      string
	IntakeType string
	Findings   []schemas.ReviewFinding // raw reviewer findings, before scoring and truncation
	Incomplete map[string]bool         // gate keys whose reviewer did not complete
	Stopped    bool                    // the budget or timer stopped review work
}

// Report is a pr-report/1 document.
type Report struct {
	Schema  string  `json:"schema"`
	Project Project `json:"project"`
	PR      PR      `json:"pr"`
	LOC     LOC     `json:"loc"`
	Targets Targets `json:"targets"`
	Verdict Verdict `json:"verdict"`
	Rules   Rules   `json:"rules"`
	Gates   []Gate  `json:"gates"`
	Files   []File  `json:"files"`
	Context struct {
		Baseline *struct{} `json:"baseline"` // null: no project history is fetched
	} `json:"context"`
	Gaps []string `json:"gaps,omitempty"`
}

// Project names the repository.
type Project struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// PR identifies the reviewed pull request and its diff endpoints.
type PR struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url,omitempty"`
	Type   string `json:"type"`
	Author string `json:"author,omitempty"`
	Base   string `json:"base,omitempty"`
	Head   string `json:"head,omitempty"`
}

// Verdict is SHIP, FIX or BLOCK with the rules that produced it.
type Verdict struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	RuleHit string `json:"rule_hit"`
}

// Rules carries the verdict rule next to the result.
type Rules struct {
	BlockIfAnyFail       []string `json:"block_if_any_fail"`
	BlockIfFailInCentral []string `json:"block_if_fail_in_central"`
	FixIf                string   `json:"fix_if"`
	ShipIf               string   `json:"ship_if"`
	NMCountsAsPass       bool     `json:"n_m_counts_as_pass"`
}

// Gate is one rubric dimension scored on the PR diff.
type Gate struct {
	Key      string     `json:"key"`
	Label    string     `json:"label,omitempty"`
	Status   string     `json:"status"`
	Metric   string     `json:"metric"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// File is one code file's net LOC.
type File struct {
	Path        string   `json:"path"`
	Net         int      `json:"net"`
	FailedGates []string `json:"failed_gates,omitempty"`
}

// Build scores every rubric dimension on the PR diff and decides the verdict.
func Build(r *Rubric, in Input) Report {
	loc, files := countLOC(r, in.PR.ChangedFiles)
	env := ruleEnv{rubric: r, loc: loc, files: files, added: parseAdded(in.PR.Diff), prType: r.prType(in.IntakeType)}

	gates := make([]Gate, 0, len(r.Dimensions))
	var gaps []string
	dropped := 0
	for _, d := range r.Dimensions {
		results := make([]checkResult, len(d.Checks))
		for i, c := range d.Checks {
			if c.Kind == KindLLM {
				results[i] = llmCheck(c, d.Key, in, env.added)
			} else {
				results[i] = rules[c.Rule](env, c.Params)
			}
			dropped += results[i].dropped
		}
		g, gateGaps := scoreGate(d, results)
		gates = append(gates, g)
		gaps = append(gaps, gateGaps...)
	}
	if dropped > 0 {
		gaps = append([]string{fmt.Sprintf("%d citations off added lines dropped", dropped)}, gaps...)
	}

	projectURL, _, _ := strings.Cut(in.PRURL, "/pull/")
	return Report{
		Schema:  reportSchema,
		Project: Project{Name: in.PR.Repo, URL: projectURL},
		PR: PR{
			Number: in.PR.Number, Title: in.PR.Title, URL: in.PRURL, Type: env.prType,
			Author: in.PR.Author, Base: in.PR.BaseSHA, Head: in.PR.HeadSHA,
		},
		LOC:     loc,
		Targets: r.Targets,
		Verdict: decide(r, gates, loc.Net),
		Rules: Rules{
			BlockIfAnyFail:       r.Verdict.BlockIfFail,
			BlockIfFailInCentral: r.Verdict.BlockIfFailInCentral,
			FixIf: fmt.Sprintf("FIX if no blocking gate failed AND (%s FAIL OR a relevant gate is not PASS OR net LOC > %d)",
				strings.Join(r.Verdict.FixIfFail, ", "), r.Targets.P75),
			ShipIf: fmt.Sprintf("SHIP only if every relevant gate is measured and PASS and net LOC <= %d", r.Targets.P75),
		},
		Gates: gates,
		Files: fileRows(files, gates),
		Gaps:  gaps[:min(len(gaps), maxGaps)],
	}
}

// fileRows lists per-file net LOC, largest |net| first, with the gates whose
// evidence (only FAIL gates carry any) cites each file.
func fileRows(files []fileLOC, gates []Gate) []File {
	rows := make([]File, 0, len(files))
	for _, f := range files {
		row := File{Path: f.path, Net: f.added - f.removed}
		for _, g := range gates {
			if slices.ContainsFunc(g.Evidence, func(e Evidence) bool { return e.File == f.path }) {
				row.FailedGates = append(row.FailedGates, g.Key)
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ai, aj := max(rows[i].Net, -rows[i].Net), max(rows[j].Net, -rows[j].Net)
		return ai > aj || ai == aj && rows[i].Path < rows[j].Path
	})
	return rows
}
