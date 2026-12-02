// Package gatereport scores a pull request against a pr-rubric/1 rubric for
// PR-AF's gate-only review. Gate keys are data — no gate name appears in this
// package.
package gatereport

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

const rubricSchema = "pr-rubric/1"

// KindLLM marks a check answered by one rubric reviewer.
const KindLLM = "llm"

// Check is one way a dimension is scored. An llm check is one reviewer
// running Brief.
type Check struct {
	Kind  string `json:"kind"`
	Brief string `json:"brief,omitempty"`
}

// Dimension is one gate.
type Dimension struct {
	Key    string  `json:"key"`
	Label  string  `json:"label"`
	Checks []Check `json:"checks"`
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
	} `json:"loc"`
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
	return nil
}

func validateDimension(d Dimension) error {
	if len(d.Checks) == 0 {
		return errors.New("has no checks")
	}
	llm := 0
	for _, c := range d.Checks {
		switch {
		case c.Kind == KindLLM && c.Brief == "":
			return errors.New("llm check needs a brief")
		case c.Kind == KindLLM:
			llm++
		default:
			return fmt.Errorf("unknown check kind %q", c.Kind)
		}
	}
	if llm > 1 {
		return errors.New("has more than one llm check")
	}
	return nil
}
