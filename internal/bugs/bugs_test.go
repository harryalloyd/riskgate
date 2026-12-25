package bugs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"riskgate/internal/gh"
	"riskgate/internal/review"
)

const fixPatch = "@@ -5,3 +5,3 @@ func f() {\n a\n-\tif n > len(s) {\n+\tif n >= len(s) {\n b"

func fix() []gh.File {
	return []gh.File{
		{Filename: "s.go", Status: "modified", Additions: 1, Deletions: 1, Patch: fixPatch},
		{Filename: "s_test.go", Status: "modified", Additions: 9, Patch: "@@ -1 +1,2 @@\n a\n+TestOffByOne"},
	}
}

func TestUsable(t *testing.T) {
	addsOnly := fix()
	addsOnly[0].Patch = "@@ -1 +1,2 @@\n a\n+\tcheck()"
	huge := fix()
	huge[0].Additions = 500
	for _, tt := range []struct {
		name  string
		files []gh.File
		want  bool
	}{
		{"small tested fix", fix(), true},
		{"no test", fix()[:1], false},
		{"only adds lines", addsOnly, false},
		{"too big", huge, false},
	} {
		if got := usable(tt.files); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestCollect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /search/issues", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("q"); !strings.Contains(q, "merged:>=2026-01-01") {
			t.Errorf("query %q is missing the date", q)
		}
		fmt.Fprint(w, `{"items":[{"number":1,"title":"Fix typo"},{"number":2,"title":"Fix off by one"},
			{"number":3,"title":"Fix race","user":{"type":"Bot"}},{"number":4,"title":"Prefix keys"}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/pulls/{n}/files", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(fix())
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := gh.New("")
	client.BaseURL = srv.URL
	got, err := Collect(context.Background(), client, "o", "r", "2026-01-01", 10)
	if err != nil || len(got) != 1 || got[0].Number != 2 {
		t.Errorf("got %v, %v; want only #2", got, err)
	}
}

// TestRun uses a fake model that flags the buggy comparison wherever it is added.
func TestRun(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/o/r/pulls/2/files", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(fix())
	})
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "TestOffByOne") {
			t.Error("the test file was shown to the model")
		}
		var req struct{ Messages []struct{ Content string } }
		json.Unmarshal(body, &req)
		reply := `{"findings":[]}`
		if strings.Contains(req.Messages[1].Content, "+ \tif n > len(s)") {
			reply = `{"findings":[{"file":"s.go","line":6,"quote":"if n > len(s) {","severity":"high","reason":"Off by one."}]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := gh.New("")
	client.BaseURL = srv.URL
	got, err := Run(context.Background(), client, review.New(srv.URL, "k", "m"), gh.Ref{Owner: "o", Repo: "r", Number: 2})
	if err != nil {
		t.Fatal(err)
	}
	if s := Summarize([]Outcome{got}); s != (Summary{Total: 1, Caught: 1}) {
		t.Errorf("got %+v, want one catch and no false alarm", s)
	}
}

func TestInterval(t *testing.T) {
	low, high := Interval(5, 10)
	if math.Abs(low-0.237) > 0.001 || math.Abs(high-0.763) > 0.001 {
		t.Errorf("got %.3f to %.3f, want 0.237 to 0.763", low, high)
	}
}
