package risk

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"riskgate/internal/gh"
	"riskgate/internal/review"
)

func allLines(src string) map[int]string {
	added := map[int]string{}
	for i, l := range strings.Split(src, "\n") {
		added[i+1] = l
	}
	return added
}

func TestCheckGo(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"lock leak", `mu.Lock(); work()`, "lock-not-released"},
		{"lock ok", `mu.Lock(); defer mu.Unlock()`, ""},
		{"rlock needs runlock", `mu.RLock(); defer mu.Unlock()`, "lock-not-released"},
		{"other mutex unlocked", `a.mu.Lock(); b.mu.Unlock()`, "lock-not-released"},
		{"cancel dropped", `ctx, _ := context.WithCancel(p); use(ctx)`, "context-leak"},
		{"cancel kept", `ctx, cancel := context.WithCancel(p); defer cancel(); use(ctx)`, ""},
		{"goroutine leak", `go func() { for { work() } }()`, "goroutine-leak"},
		{"goroutine exits", `go func() { for { select { case <-done: return; default: } } }()`, ""},
		{"nested return is no exit", `go func() { for { func() { return }() } }()`, "goroutine-leak"},
		{"tls", `_ = tls.Config{InsecureSkipVerify: true}`, "tls-verify-off"},
		{"grpc", `dial(insecure.NewCredentials())`, "insecure-grpc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "package p\nfunc f() {\n" + tt.body + "\n}\n"
			got, err := CheckGo("f.go", []byte(src), allLines(src))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, s := range got {
				names = append(names, s.Name)
			}
			if strings.Join(names, ",") != tt.want {
				t.Errorf("got %v, want %q", names, tt.want)
			}
		})
	}
}

func TestCheckGoIgnoresUntouchedLines(t *testing.T) {
	src := "package p\nfunc f() {\nmu.Lock()\n}\n"
	got, err := CheckGo("f.go", []byte(src), map[int]string{2: "func f() {"})
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want no signals for old code", got, err)
	}
}

func TestCheckRules(t *testing.T) {
	has := func(signals []Signal, name string) bool {
		for _, s := range signals {
			if s.Name == name {
				return true
			}
		}
		return false
	}
	got := CheckRules([]gh.File{{Filename: "internal/auth/token.go", Additions: 50}})
	if !has(got, "no-tests") || !has(got, "sensitive-path") {
		t.Errorf("got %v, want no-tests and sensitive-path", got)
	}
	got = CheckRules([]gh.File{{Filename: "a.go", Additions: 50}, {Filename: "a_test.go", Additions: 9}})
	if len(got) != 0 {
		t.Errorf("small tested change: got %v, want nothing", got)
	}
	got = CheckRules([]gh.File{{Filename: "docs/author.md", Additions: 5000}})
	if len(got) != 0 {
		t.Errorf("docs change: got %v, want nothing", got)
	}
}

func TestScore(t *testing.T) {
	if got := Score(nil); got != 0 {
		t.Errorf("no signals: got %d, want 0", got)
	}
	if one, two := Score([]Signal{{Points: 10}}), Score([]Signal{{Points: 10}, {Points: 10}}); two <= one {
		t.Errorf("more evidence should score higher: %d then %d", one, two)
	}
	if got := Score([]Signal{{Points: 1e6}}); got != 100 {
		t.Errorf("got %d, want a ceiling of 100", got)
	}
}

// TestAnalyze runs the whole path against fake GitHub and LLM servers.
func TestAnalyze(t *testing.T) {
	src := "package store\n\nfunc (s *Store) Put() {\n\ts.mu.Lock()\n\ts.n++\n}\n"
	patch := "@@ -3,2 +3,4 @@\n func (s *Store) Put() {\n+\ts.mu.Lock()\n+\ts.n++\n }"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/o/r/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"number":7,"title":"Lock the store","head":{"sha":"abc"}}`)
	})
	mux.HandleFunc("GET /repos/o/r/pulls/7/files", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]gh.File{{Filename: "store.go", Status: "modified", Additions: 2, Patch: patch}})
	})
	mux.HandleFunc("GET /repos/o/r/contents/store.go", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "abc" {
			t.Errorf("fetched ref %q, want the PR head", r.URL.Query().Get("ref"))
		}
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
		findings := `{"findings":[
			{"file":"store.go","line":4,"quote":"s.mu.Lock()","severity":"high","reason":"Never unlocked."},
			{"file":"store.go","line":99,"quote":"made up","severity":"high","reason":"Invented."}]}`
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": findings}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := gh.New("")
	client.BaseURL = srv.URL
	a := &Analyzer{GitHub: client, Reviewer: review.New(srv.URL, "test", "test-model")}
	got, err := a.Analyze(context.Background(), gh.Ref{Owner: "o", Repo: "r", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Signals) != 2 || got.Signals[0].Source != "llm" || got.Signals[1].Name != "lock-not-released" {
		t.Errorf("signals = %+v, want one LLM finding and one lock finding", got.Signals)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "dropped 1") {
		t.Errorf("warnings = %v, want the invented finding dropped", got.Warnings)
	}
	if want := Score(got.Signals); got.Score != want || want != 55 {
		t.Errorf("score = %d, want 55", got.Score)
	}
}
