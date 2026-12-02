package gatereport

import (
	"strings"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

const reportSchema = "pr-report/1"

// Input is what the orchestrator knows once the rubric reviewers have run.
type Input struct {
	PR         schemas.GitHubPRData
	PRURL      string
	IntakeType string
	Findings   []schemas.ReviewFinding // raw reviewer findings, before scoring and truncation
	Incomplete map[string]bool         // gate keys whose reviewer was skipped or did not complete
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
}

// Project names the repository; URL is the repo link the report shows.
type Project struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// PR identifies the reviewed pull request; Head lets a caller discard a
// report for a stale head.
type PR struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url,omitempty"`
	Type   string `json:"type"`
	Head   string `json:"head,omitempty"`
}

// Verdict is SHIP, FIX or BLOCK with the rules that produced it.
type Verdict struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	RuleHit string `json:"rule_hit"`
}

// Gate is one rubric dimension scored on the PR diff.
type Gate struct {
	Key      string     `json:"key"`
	Status   string     `json:"status"`
	Metric   string     `json:"metric"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Build scores every rubric dimension on the PR diff and decides the verdict.
func Build(r *Rubric, in Input) Report {
	loc := countLOC(r, in.PR.ChangedFiles)
	added := parseAdded(in.PR.Diff)
	prType := r.prType(in.IntakeType)
	gates := make([]Gate, 0, len(r.Dimensions))
	for _, d := range r.Dimensions {
		res := llmCheck(d.Checks[0], d.Key, in, added) // the validator allows only one check, an llm one
		gates = append(gates, scoreGate(d.Key, res))
	}

	projectURL, _, _ := strings.Cut(in.PRURL, "/pull/")
	return Report{
		Schema:  reportSchema,
		Project: Project{Name: in.PR.Repo, URL: projectURL},
		PR:      PR{Number: in.PR.Number, Title: in.PR.Title, URL: in.PRURL, Type: prType, Head: in.PR.HeadSHA},
		LOC:     loc,
		Targets: r.Targets,
		Verdict: decide(r, gates, loc.Net),
		Rules:   verdictRules(r),
		Gates:   gates,
	}
}
