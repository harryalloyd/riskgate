package eval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"riskgate/internal/gh"
)

func TestAUC(t *testing.T) {
	bad := func(s int) Case { return Case{Reverted: true, Score: s} }
	good := func(s int) Case { return Case{Score: s} }
	tests := []struct {
		name  string
		cases []Case
		want  float64
	}{
		{"perfect", []Case{bad(90), bad(80), good(10), good(20)}, 1},
		{"backwards", []Case{bad(10), good(90)}, 0},
		{"all tied", []Case{bad(50), good(50), good(50)}, 0.5},
		{"mixed", []Case{bad(60), bad(20), good(40), good(10)}, 0.75},
	}
	for _, tt := range tests {
		if got, ok := AUC(tt.cases); !ok || got != tt.want {
			t.Errorf("%s: got %v, %v; want %v", tt.name, got, ok, tt.want)
		}
	}
	if _, ok := AUC([]Case{bad(1)}); ok {
		t.Error("one class only: want ok=false")
	}
}

func TestRates(t *testing.T) {
	cases := []Case{{Reverted: true, Score: 50}, {Reverted: true, Score: 49}, {Score: 80}, {Score: 1}}
	if caught, alarms := Rates(cases, 50); caught != 0.5 || alarms != 0.5 {
		t.Errorf("got %v, %v; want 0.5, 0.5", caught, alarms)
	}
}

func TestReadCases(t *testing.T) {
	got, err := ReadCases(strings.NewReader("pr,reverted\nhttps://github.com/o/r/pull/1,true\no/r#2,false\n"))
	if err != nil || len(got) != 2 || !got[0].Reverted || got[1].Ref.Number != 2 {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := ReadCases(strings.NewReader("o/r#2,false\n")); err == nil {
		t.Error("missing header: want an error")
	}
}

func TestCollect(t *testing.T) {
	merged := `"merged_at":"2026-01-02T03:04:05Z"`
	prs := map[string]string{
		"50": `{"title":"Add cache",` + merged + `}`,
		"49": `{"title":"Never merged"}`,
		"47": `{"title":"Bump deps","user":{"type":"Bot"},` + merged + `}`,
		"46": `{"title":"Fix typo in docs",` + merged + `}`,
		"45": `{"title":"Fix timeout",` + merged + `}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /search/issues", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[{"body":"Reverts o/r#50"},{"body":"Reverts other/repo#46"},{"body":"no link"},{"body":null}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		pr, ok := prs[r.PathValue("n")]
		if !ok { // 48 is an issue
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, pr)
	})
	mux.HandleFunc("GET /repos/o/r/pulls/{n}/files", func(w http.ResponseWriter, r *http.Request) {
		name := "server.go"
		if r.PathValue("n") == "46" {
			name = "README.md"
		}
		fmt.Fprintf(w, `[{"filename":%q}]`, name)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := gh.New("")
	client.BaseURL = srv.URL

	got, err := Collect(context.Background(), client, "o", "r", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Ref.Number != 50 || !got[0].Reverted || got[1].Ref.Number != 45 || got[1].Reverted {
		t.Errorf("got %+v, want #50 reverted paired with #45", got)
	}
}
