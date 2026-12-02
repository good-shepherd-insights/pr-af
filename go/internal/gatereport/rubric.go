// Package gatereport turns a pr-rubric/1 rubric, a PR's diff and the rubric
// reviewers' findings into the deterministic pr-report/1 gate report: LOC from
// git/API numbers, new-side evidence validation, rule checks and the verdict.
// Gate keys are data — no gate name appears in this package.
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

// KindLLM marks a check answered by one rubric reviewer; kindRule a
// deterministic registry rule.
const (
	KindLLM  = "llm"
	kindRule = "rule"
)

// intakeTypes are the IntakeResult.PrType values pr_type_map must cover.
// intakeCatchAll also absorbs any value intake returns outside that list.
var (
	intakeTypes    = []string{"feature", "bugfix", "refactor", "docs", "infra", "mixed"}
	intakeCatchAll = "mixed"
	reportTypes    = []string{"feature", "fix", "optimization"}
)

// Check is one way a dimension is scored: an LLM reviewer brief, or a named
// rule from the registry. An Optional check that is N/M does not make its
// gate N/M; its gap note is still reported.
type Check struct {
	Kind            string         `json:"kind"`
	Brief           string         `json:"brief,omitempty"`
	FailMinSeverity string         `json:"fail_min_severity,omitempty"`
	Rule            string         `json:"rule,omitempty"`
	Params          map[string]int `json:"params,omitempty"`
	Optional        bool           `json:"optional,omitempty"`
}

// Dimension is one gate. Relevant has no default: the validator rejects a
// dimension that leaves it unset.
type Dimension struct {
	Key      string  `json:"key"`
	Label    string  `json:"label"`
	Relevant *bool   `json:"relevant"`
	Checks   []Check `json:"checks"`
}

// Targets is the net-LOC target scale.
type Targets struct {
	Median   int `json:"median"`
	P75      int `json:"p75"`
	ScaleMax int `json:"scale_max,omitempty"`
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

// Rubric is a validated pr-rubric/1 document.
type Rubric struct {
	Schema        string      `json:"schema"`
	Dimensions    []Dimension `json:"dimensions"`
	ReviewerBrief string      `json:"reviewer_brief"`
	Verdict       struct {
		BlockIfFail          []string `json:"block_if_fail"`
		BlockIfFailInCentral []string `json:"block_if_fail_in_central"`
		FixIfFail            []string `json:"fix_if_fail"`
	} `json:"verdict"`
	Targets Targets `json:"targets"`
	LOC     struct {
		Exclude Pattern `json:"exclude"`
		Test    Pattern `json:"test"`
	} `json:"loc"`
	CentralFiles []Pattern         `json:"central_files"`
	PRTypeMap    map[string]string `json:"pr_type_map"`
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
	case r.Targets.Median <= 0 || r.Targets.P75 < r.Targets.Median:
		return errors.New("targets need 0 < median <= p75")
	case r.LOC.Exclude.Regexp == nil || r.LOC.Test.Regexp == nil:
		return errors.New("loc.exclude and loc.test are required")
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
	for _, list := range [][]string{r.Verdict.BlockIfFail, r.Verdict.BlockIfFailInCentral, r.Verdict.FixIfFail} {
		for _, k := range list {
			if !keys[k] {
				return fmt.Errorf("verdict names unknown dimension %q", k)
			}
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
		case c.Kind == KindLLM && c.Brief != "" && slices.Contains(schemas.ValidSeverities, schemas.Severity(c.FailMinSeverity)):
			llm++
		case c.Kind == KindLLM:
			return errors.New("llm check needs a brief and a valid fail_min_severity")
		case c.Kind != kindRule:
			return fmt.Errorf("check kind must be %q or %q", KindLLM, kindRule)
		case rules[c.Rule] == nil:
			return fmt.Errorf("unknown rule %q", c.Rule)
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

// prType maps an intake PR type to the report type; values outside the intake
// list go through the catch-all.
func (r *Rubric) prType(intake string) string {
	if !slices.Contains(intakeTypes, intake) {
		intake = intakeCatchAll
	}
	return r.PRTypeMap[intake]
}
