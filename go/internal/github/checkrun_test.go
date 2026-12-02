package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// checkRunServer records every request to the check-runs endpoint and answers
// with status(call).
func checkRunServer(t *testing.T, status func(call int) int) (*client, *[]*http.Request, *[][]byte) {
	t.Helper()
	var reqs []*http.Request
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs, bodies = append(reqs, r), append(bodies, b)
		w.WriteHeader(status(len(reqs)))
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	t.Cleanup(srv.Close)
	return testClient(srv.URL, "app-token"), &reqs, &bodies
}

func TestCreateCheckRun_PayloadShape(t *testing.T) {
	c, reqs, bodies := checkRunServer(t, func(int) int { return http.StatusCreated })
	run := CheckRun{Name: "ci/x", HeadSHA: "abc123", Conclusion: "failure", Title: "FIX", Summary: "| gate |"}
	if err := c.CreateCheckRun(context.Background(), "o", "r", run); err != nil {
		t.Fatalf("CreateCheckRun: %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(*reqs))
	}
	r := (*reqs)[0]
	if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/check-runs" || r.Header.Get("Authorization") != "Bearer app-token" {
		t.Errorf("request = %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}
	var got map[string]any
	if err := json.Unmarshal((*bodies)[0], &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": "ci/x", "head_sha": "abc123", "status": "completed", "conclusion": "failure",
		"output": map[string]any{"title": "FIX", "summary": "| gate |"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("payload = %v, want %v", got, want)
	}
}

// Check runs share PostReview's retry policy: transient 5xx is retried, a 403
// (a token that cannot create check runs) fails fast as *APIError.
func TestCreateCheckRun_RetryPolicy(t *testing.T) {
	c, reqs, _ := checkRunServer(t, func(call int) int {
		if call == 1 {
			return http.StatusBadGateway
		}
		return http.StatusCreated
	})
	if err := c.CreateCheckRun(context.Background(), "o", "r", CheckRun{}); err != nil || len(*reqs) != 2 {
		t.Errorf("after one 502: err = %v, requests = %d, want nil, 2", err, len(*reqs))
	}

	c, reqs, _ = checkRunServer(t, func(int) int { return http.StatusForbidden })
	err := c.CreateCheckRun(context.Background(), "o", "r", CheckRun{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || len(*reqs) != 1 {
		t.Errorf("403: err = %v, requests = %d, want *APIError 403 after 1 request", err, len(*reqs))
	}
}
