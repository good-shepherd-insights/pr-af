// Package gatereport scores a pull request against a pr-rubric/1 rubric for
// PR-AF's gate-only review. Gate keys are data — no gate name appears in this
// package.
package gatereport

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

const rubricSchema = "pr-rubric/1"

// KindLLM marks a check answered by one rubric reviewer.
const KindLLM = "llm"

// kindRule marks a check scored by a deterministic registry rule.
const kindRule = "rule"

// intakeTypes are the IntakeResult.PrType values pr_type_map must cover.
// intakeCatchAll also absorbs any value intake returns outside that list.
var (
	intakeTypes    = []string{"feature", "bugfix", "refactor", "docs", "infra", "mixed"}
	intakeCatchAll = "mixed"
	reportTypes    = []string{"feature", "fix", "optimization"}
)

// Check is one way a dimension is scored. An llm check is one reviewer
// running Brief.
type Check struct {
	Kind  string `json:"kind"`
	Brief string `json:"brief,omitempty"`

	// FailMinSeverity: reviewer findings at or above it FAIL an llm check.
	FailMinSeverity string `json:"fail_min_severity,omitempty"`

	// Rule names a registry rule (kind "rule") and Params its parameters. An
	// Optional check that is N/M does not make its gate N/M.
	Rule     string     `json:"rule,omitempty"`
	Params   RuleParams `json:"params"`
	Optional bool       `json:"optional,omitempty"`
}

// Dimension is one gate.
type Dimension struct {
	Key    string  `json:"key"`
	Label  string  `json:"label"`
	Checks []Check `json:"checks"`

	// Relevant has no default: the validator rejects a dimension that leaves
	// it unset. A relevant gate that is N/M forces FIX.
	Relevant *bool `json:"relevant"`
}

// VerdictRules are the gate-key lists the verdict BLOCKs on.
type VerdictRules struct {
	BlockIfFail []string `json:"block_if_fail"`

	// BlockIfFailInCentral gates BLOCK only when a FAIL cites a central file.
	BlockIfFailInCentral []string `json:"block_if_fail_in_central"`
}

// Targets is the net-LOC target scale; net LOC over P75 forces FIX.
type Targets struct {
	Median int `json:"median"`
	P75    int `json:"p75"`
}

// Pattern is a regular expression (RE2) compiled when the rubric is decoded.
type Pattern struct{ *regexp.Regexp }

// UnmarshalJSON compiles the JSON string.
func (p *Pattern) UnmarshalJSON(b []byte) (err error) {
	var expr string
	if err = json.Unmarshal(b, &expr); err == nil {
		p.Regexp, err = regexp.Compile(expr)
	}
	return err
}

// Rubric is a validated pr-rubric/1 document. Reviewers see only the changed
// files loc.exclude keeps.
type Rubric struct {
	Schema        string      `json:"schema"`
	Dimensions    []Dimension `json:"dimensions"`
	ReviewerBrief string      `json:"reviewer_brief"`
	LOC           struct {
		Exclude Pattern `json:"exclude"`
		Test    Pattern `json:"test"`
	} `json:"loc"`

	// Report and verdict inputs, read by Build.
	Verdict   VerdictRules      `json:"verdict"`
	Targets   Targets           `json:"targets"`
	PRTypeMap map[string]string `json:"pr_type_map"`

	// CentralFiles match config and dispatch files a change should rarely grow.
	CentralFiles []Pattern `json:"central_files"`
}

// Parse decodes and validates a rubric. An absent or null rubric is (nil, nil).
func Parse(raw json.RawMessage) (*Rubric, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var r Rubric
	err := json.Unmarshal(raw, &r)
	if err == nil {
		err = r.validate()
	}
	if err != nil {
		return nil, fmt.Errorf("rubric: %w", err)
	}
	return &r, nil
}

func (r *Rubric) validate() error {
	switch {
	case r.Schema != rubricSchema:
		return fmt.Errorf("schema must be %q", rubricSchema)
	case len(r.Dimensions) == 0:
		return errors.New("dimensions is empty")
	case r.LOC.Exclude.Regexp == nil:
		return errors.New("loc.exclude is required")
	case r.LOC.Test.Regexp == nil:
		return errors.New("loc.test is required")
	case r.Targets.Median <= 0 || r.Targets.P75 < r.Targets.Median:
		return errors.New("targets need 0 < median <= p75")
	}
	keys := map[string]bool{}
	for _, d := range r.Dimensions {
		if d.Key == "" || keys[d.Key] {
			return fmt.Errorf("dimension key %q is empty or repeated", d.Key)
		}
		keys[d.Key] = true
		if err := validateDimension(d); err != nil {
			return fmt.Errorf("dimension %q: %w", d.Key, err)
		}
	}
	for _, k := range append(slices.Clip(r.Verdict.BlockIfFail), r.Verdict.BlockIfFailInCentral...) {
		if !keys[k] {
			return fmt.Errorf("verdict names unknown dimension %q", k)
		}
	}
	for _, t := range intakeTypes {
		if !slices.Contains(reportTypes, r.PRTypeMap[t]) {
			return fmt.Errorf("pr_type_map[%q] must be one of %v", t, reportTypes)
		}
	}
	return nil
}

func validateDimension(d Dimension) error {
	if d.Relevant == nil {
		return errors.New("must set relevant")
	}
	if len(d.Checks) == 0 {
		return errors.New("has no checks")
	}
	llm := 0
	for _, c := range d.Checks {
		switch {
		case c.Kind == KindLLM && c.Brief == "":
			return errors.New("llm check needs a brief")
		case c.Kind == KindLLM && !slices.Contains(schemas.ValidSeverities, schemas.Severity(c.FailMinSeverity)):
			return errors.New("llm check needs a valid fail_min_severity")
		case c.Kind == KindLLM:
			llm++
		case c.Kind == kindRule && rules[c.Rule].run == nil:
			return fmt.Errorf("unknown rule %q", c.Rule)
		case c.Kind == kindRule && rules[c.Rule].ready != nil && !rules[c.Rule].ready(c.Params):
			return fmt.Errorf("rule %q is missing a required param", c.Rule)
		case c.Kind == kindRule:
		default:
			return fmt.Errorf("unknown check kind %q", c.Kind)
		}
	}
	if llm > 1 {
		return errors.New("has more than one llm check")
	}
	return nil
}

func (r *Rubric) isCentral(path string) bool {
	return slices.ContainsFunc(r.CentralFiles, func(p Pattern) bool { return p.MatchString(path) })
}

// isCode reports whether a changed file counts as code: loc.test and
// loc.exclude both leave it.
func (r *Rubric) isCode(path string) bool {
	return !r.LOC.Test.MatchString(path) && !r.LOC.Exclude.MatchString(path)
}

// prType maps an intake PR type to the report type; values outside the intake
// list go through the catch-all.
func (r *Rubric) prType(intake string) string {
	if !slices.Contains(intakeTypes, intake) {
		intake = intakeCatchAll
	}
	return r.PRTypeMap[intake]
}
