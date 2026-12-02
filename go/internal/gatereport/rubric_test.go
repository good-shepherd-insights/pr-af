package gatereport

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func rawRubric(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/rubric.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustParse(t *testing.T, raw string) *Rubric {
	t.Helper()
	r, err := Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return r
}

func TestParseValidation(t *testing.T) {
	raw := rawRubric(t)
	if r, err := Parse(nil); r != nil || err != nil {
		t.Fatalf("absent rubric: got %v, %v", r, err)
	}
	if r, err := Parse(json.RawMessage("null")); r != nil || err != nil {
		t.Fatalf("null rubric: got %v, %v", r, err)
	}
	if r := mustParse(t, raw); len(r.Dimensions) == 0 || r.ReviewerBrief == "" {
		t.Fatalf("testdata rubric = %+v", r)
	}

	for name, tc := range map[string]struct{ old, new, want string }{
		"wrong schema":   {`"pr-rubric/1"`, `"pr-rubric/2"`, "schema must be"},
		"unknown kind":   {`"kind": "llm", "brief": "Slop`, `"kind": "lint", "brief": "Slop`, `unknown check kind "lint"`},
		"missing brief":  {`"brief": "Slop`, `"note": "Slop`, "needs a brief"},
		"no checks":      {`"checks": [{"kind": "llm", "brief": "Slop`, `"checks": [], "x": [{"brief": "Slop`, "has no checks"},
		"two llm checks": {`"checks": [{"kind": "llm", "brief": "Slop`, `"checks": [{"kind": "llm", "brief": "x"}, {"kind": "llm", "brief": "Slop`, "more than one llm check"},
		"repeated key":   {`"key": "slop"`, `"key": "coupling"`, "repeated"},
		"no dimensions":  {`"dimensions": [`, `"dimensions": [], "x": [`, "dimensions is empty"},
		"bad regex":      {`"exclude": "`, `"exclude": "(?<=x)", "x": "`, "error parsing regexp"},
		"missing loc":    {`"exclude": `, `"x": `, "loc.exclude is required"},
	} {
		t.Run(name, func(t *testing.T) {
			mutated := strings.Replace(raw, tc.old, tc.new, 1)
			if mutated == raw {
				t.Fatalf("fixture text %q not found", tc.old)
			}
			_, err := Parse(json.RawMessage(mutated))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}
