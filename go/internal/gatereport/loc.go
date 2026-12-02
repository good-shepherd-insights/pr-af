package gatereport

import "github.com/Agent-Field/pr-af/go/internal/schemas"

// LOC is the PR's code line count, taken from the per-file Additions/Deletions
// git or the GitHub API reported. Test files (loc.test) count toward
// TestLines only and excluded files (loc.exclude) toward nothing.
type LOC struct {
	Net          int `json:"net"`
	FilesTouched int `json:"files_touched"`
	TestLines    int `json:"test_lines"`
}

func countLOC(r *Rubric, changed []schemas.ChangedFile) LOC {
	var loc LOC
	for _, f := range changed {
		switch {
		case r.LOC.Test.MatchString(f.Path):
			loc.TestLines += f.Additions
		case r.isCode(f.Path):
			loc.Net += f.Additions - f.Deletions
			loc.FilesTouched++
		}
	}
	return loc
}
