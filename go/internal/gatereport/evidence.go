package gatereport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Agent-Field/pr-af/go/internal/diffengine"
	"github.com/Agent-Field/pr-af/go/internal/schemas"
)

// Evidence is one new-side file:line citation.
type Evidence struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// addedLines maps each file in the PR diff to its added (new-side) line
// numbers, in diff order. A file without a patch has no entry, so nothing in
// it can be cited.
type addedLines map[string][]int

func parseAdded(diff string) addedLines {
	out := addedLines{}
	for _, f := range diffengine.ParseUnifiedDiff(diff) {
		for _, h := range f.Hunks {
			n := h.NewStart
			for _, line := range strings.Split(h.Content, "\n") {
				if strings.HasPrefix(line, "+") {
					out[f.Path] = append(out[f.Path], n)
				}
				if !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, `\`) {
					n++ // added and context lines occupy a new-side line
				}
			}
		}
	}
	return out
}

// llmCheck scores a dimension's reviewer findings. Findings at or above
// fail_min_severity FAIL the check, but only those citing an added line become
// evidence; the metric counts how many did. With no such findings the check
// PASSes only if the reviewer ran to completion.
func llmCheck(c Check, key string, in Input, added addedLines) checkResult {
	minRank := slices.Index(schemas.ValidSeverities, schemas.Severity(c.FailMinSeverity))
	var res checkResult
	cited := 0
	for _, f := range in.Findings {
		if f.DimensionID != key || slices.Index(schemas.ValidSeverities, f.Severity) > minRank {
			continue
		}
		cited++
		if slices.Contains(added[f.FilePath], f.LineStart) {
			res.evidence = append(res.evidence, Evidence{File: f.FilePath, Line: f.LineStart})
		}
	}
	switch {
	case cited > 0:
		res.status, res.metric = Fail, fmt.Sprintf("%d/%d findings cited", len(res.evidence), cited)
	case in.Incomplete[key]:
		res.status, res.metric = NotMeasured, "reviewer did not complete"
	default:
		res.status, res.metric = Pass, "0 findings"
	}
	return res
}
