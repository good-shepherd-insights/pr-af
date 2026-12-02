package gatereport

import "github.com/Agent-Field/pr-af/go/internal/schemas"

// LOC is the PR's line count, taken from the per-file Additions/Deletions git
// or the GitHub API reported. Net, Added, Removed and FilesTouched cover code
// files only; test files (loc.test) count toward TestLines and excluded files
// (loc.exclude) toward nothing.
type LOC struct {
	Net          int `json:"net"`
	Added        int `json:"added"`
	Removed      int `json:"removed"`
	FilesTouched int `json:"files_touched"`
	TestLines    int `json:"test_lines"`
}

type fileLOC struct {
	path           string
	added, removed int
}

func countLOC(r *Rubric, changed []schemas.ChangedFile) (LOC, []fileLOC) {
	var loc LOC
	var files []fileLOC
	for _, f := range changed {
		switch {
		case r.LOC.Test.MatchString(f.Path):
			loc.TestLines += f.Additions
		case r.LOC.Exclude.MatchString(f.Path):
		default:
			loc.Added += f.Additions
			loc.Removed += f.Deletions
			files = append(files, fileLOC{f.Path, f.Additions, f.Deletions})
		}
	}
	loc.Net = loc.Added - loc.Removed
	loc.FilesTouched = len(files)
	return loc, files
}
