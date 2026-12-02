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
	Why  string `json:"why,omitempty"`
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

func (a addedLines) has(file string, line int) bool { return slices.Contains(a[file], line) }

// first cites the file's first added line.
func (a addedLines) first(file, why string) (Evidence, bool) {
	if lines := a[file]; len(lines) > 0 {
		return Evidence{File: file, Line: lines[0], Why: why}, true
	}
	return Evidence{}, false
}

// llmCheck scores a dimension's reviewer findings. Findings at or above
// fail_min_severity FAIL the check only when they cite an added line; the rest
// are dropped and counted. With no such findings the check PASSes only if the
// reviewer completed and review work was not stopped.
func llmCheck(c Check, key string, in Input, added addedLines) checkResult {
	minRank := slices.Index(schemas.ValidSeverities, schemas.Severity(c.FailMinSeverity))
	var res checkResult
	cited := 0
	for _, f := range in.Findings {
		if f.DimensionID != key || slices.Index(schemas.ValidSeverities, f.Severity) > minRank {
			continue
		}
		cited++
		if added.has(f.FilePath, f.LineStart) {
			res.evidence = append(res.evidence, Evidence{File: f.FilePath, Line: f.LineStart, Why: f.Title})
		}
	}
	res.dropped = cited - len(res.evidence)
	switch {
	case cited > 0:
		res.status, res.metric = Fail, fmt.Sprintf("%d findings", len(res.evidence))
	case in.Incomplete[key] || in.Stopped:
		res.status, res.metric, res.gap = NotMeasured, notMeasuredMetric, "reviewer did not complete"
	default:
		res.status, res.metric = Pass, "0 findings"
	}
	return res
}
