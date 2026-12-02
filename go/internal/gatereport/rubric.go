// Package gatereport scores a pull request against a pr-rubric/1 rubric and
// emits a pr-report/1. Gate keys are rubric data: no gate is named here.
package gatereport

import (
	"encoding/json"
	"fmt"
	"regexp"
)

const rubricSchema = "pr-rubric/1"

// Dimension is one gate, judged by one PR-AF reviewer running Brief; without
// a Brief it is N/M. Relevant is required: a relevant N/M gate forces FIX.
type Dimension struct {
	Key      string `json:"key"`
	Brief    string `json:"brief"`
	Relevant *bool  `json:"relevant"`
}

// Targets is the net-LOC target scale; net LOC over P75 forces FIX.
type Targets struct {
	Median int `json:"median"`
	P75    int `json:"p75"`
}

// Rubric is a validated pr-rubric/1 document.
type Rubric struct {
	Schema     string      `json:"schema"`
	Dimensions []Dimension `json:"dimensions"`
	Verdict    struct {
		BlockIfFail []string `json:"block_if_fail"`
	} `json:"verdict"`
	Targets Targets `json:"targets"`
	LOC     struct {
		Test    string `json:"test"`
		Exclude string `json:"exclude"`
	} `json:"loc"`
	test, exclude *regexp.Regexp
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

func (r *Rubric) validate() (err error) {
	if r.Schema != rubricSchema || len(r.Dimensions) == 0 || r.LOC.Test == "" || r.LOC.Exclude == "" {
		return fmt.Errorf("needs schema %q, dimensions, loc.test and loc.exclude", rubricSchema)
	}
	if r.test, err = regexp.Compile(r.LOC.Test); err != nil {
		return err
	}
	if r.exclude, err = regexp.Compile(r.LOC.Exclude); err != nil {
		return err
	}
	keys := map[string]bool{}
	for _, d := range r.Dimensions {
		if d.Key == "" || keys[d.Key] || d.Relevant == nil {
			return fmt.Errorf("dimension %q needs a unique key and relevant", d.Key)
		}
		keys[d.Key] = true
	}
	for _, k := range r.Verdict.BlockIfFail {
		if !keys[k] {
			return fmt.Errorf("verdict.block_if_fail names unknown dimension %q", k)
		}
	}
	return nil
}
