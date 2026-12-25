package gh

import "testing"

func TestParseRef(t *testing.T) {
	want := Ref{Owner: "grpc", Repo: "grpc-go", Number: 42}
	for _, s := range []string{
		"https://github.com/grpc/grpc-go/pull/42",
		"https://github.com/grpc/grpc-go/pull/42/files",
		"https://github.com/grpc/grpc-go/pull/42#issuecomment-1",
		"grpc/grpc-go#42",
	} {
		if got, err := ParseRef(s); err != nil || got != want {
			t.Errorf("ParseRef(%q) = %v, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "grpc/grpc-go", "https://github.com/grpc/grpc-go/issues/42", "https://example.com/a/b/pull/1"} {
		if got, err := ParseRef(s); err == nil {
			t.Errorf("ParseRef(%q) = %v, want an error", s, got)
		}
	}
}
