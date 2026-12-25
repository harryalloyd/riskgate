package review

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"riskgate/internal/gh"
)

var files = []gh.File{{Filename: "a.go", Status: "modified", Patch: "@@ -1 +1,2 @@\n a\n+b := 1"}}

const goodReply = `{"choices":[{"message":{"content":"{\"findings\":[{\"file\":\"a.go\",\"line\":2,\"quote\":\"b := 1\",\"severity\":\"low\",\"reason\":\"x\"}]}"}}]}`

// serve answers each request with the next step, repeating the last one.
func serve(t *testing.T, steps ...func(http.ResponseWriter)) (*Reviewer, *int) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		step := steps[min(calls, len(steps)-1)]
		calls++
		step(w)
	}))
	t.Cleanup(srv.Close)
	r := New(srv.URL, "key", "model")
	r.Backoff = time.Millisecond
	return r, &calls
}

func status(code int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(code) }
}

func body(s string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { fmt.Fprint(w, s) }
}

func TestRetriesTemporaryFailures(t *testing.T) {
	r, calls := serve(t, status(503), status(429), body(`{"choices":[{"message":{"content":""}}]}`), body(goodReply))
	got, err := r.Review(context.Background(), files)
	if err != nil || len(got.Findings) != 1 || *calls != 4 {
		t.Errorf("got %+v, %v after %d calls; want one finding after 4", got, err, *calls)
	}
}

func TestWrongShapeIsAnError(t *testing.T) {
	r, _ := serve(t, body(`{"choices":[{"message":{"content":"{\"issues\":[]}"}}]}`))
	if got, err := r.Review(context.Background(), files); err == nil {
		t.Errorf("got %+v, want an error rather than a clean result", got)
	}
}

func TestDoesNotRetryBadKey(t *testing.T) {
	r, calls := serve(t, status(401))
	if _, err := r.Review(context.Background(), files); err == nil || *calls != 1 {
		t.Errorf("got err=%v after %d calls; want an error after 1", err, *calls)
	}
}

func TestGivesUp(t *testing.T) {
	r, calls := serve(t, status(503))
	if _, err := r.Review(context.Background(), files); err == nil || *calls != 1+maxRetries {
		t.Errorf("got err=%v after %d calls; want an error after %d", err, *calls, 1+maxRetries)
	}
}
