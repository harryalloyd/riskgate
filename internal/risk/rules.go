package risk

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"riskgate/internal/gh"
)

var sensitive = []struct {
	name    string
	pattern *regexp.Regexp
	points  float64
}{
	{"auth", regexp.MustCompile(`(?i)(^|[/_.-])(auth|authn|authz|oauth|login|session|permissions?|rbac)([/_.-]|$)`), 12},
	{"payments", regexp.MustCompile(`(?i)(^|[/_.-])(payments?|billing|checkout|invoices?)([/_.-]|$)`), 12},
	{"database migration", regexp.MustCompile(`(?i)(^|/)migrations?/|\.sql$`), 12},
	{"crypto", regexp.MustCompile(`(?i)(^|[/_.-])(crypto|tls|certs?|secrets?)([/_.-]|$)`), 10},
	{"dependencies", regexp.MustCompile(`(^|/)(go\.mod|package\.json|requirements\.txt|pyproject\.toml|Cargo\.toml)$`), 6},
	{"deploy or CI config", regexp.MustCompile(`(?i)(^|/)(\.github/workflows/|dockerfile|helm/|k8s/|terraform/)|\.tf$`), 8},
}

var codeExt = map[string]bool{
	".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
	".java": true, ".kt": true, ".rb": true, ".rs": true, ".c": true, ".cc": true,
	".cpp": true, ".cs": true, ".php": true, ".swift": true, ".scala": true,
}

var testFile = regexp.MustCompile(`(?i)(_test\.\w+$|(^|/)test_[^/]*$|\.(test|spec)\.\w+$|(^|/)(tests?|testdata|__tests__)/)`)

// IsTest reports whether a file is a test or test data.
func IsTest(name string) bool { return testFile.MatchString(name) }

// IsCode reports whether a file is source code and not a test.
func IsCode(name string) bool { return codeExt[path.Ext(name)] && !IsTest(name) }

// CheckRules looks only at which files changed and by how much.
func CheckRules(files []gh.File) []Signal {
	var signals []Signal
	add := func(name, file string, points float64, format string, args ...any) {
		signals = append(signals, Signal{Source: "rule", Name: name, File: file, Points: points, Detail: fmt.Sprintf(format, args...)})
	}

	changed, addedCode, codeFiles, hasTests := 0, 0, 0, false
	for _, f := range files {
		if IsTest(f.Filename) {
			hasTests = true
		}
		if IsCode(f.Filename) {
			codeFiles++
			changed += f.Additions + f.Deletions
			addedCode += f.Additions
		}
	}

	switch {
	case changed >= 1000:
		add("large-change", "", 20, "%d lines of non-test code changed", changed)
	case changed >= 400:
		add("large-change", "", 12, "%d lines of non-test code changed", changed)
	case changed >= 100:
		add("large-change", "", 5, "%d lines of non-test code changed", changed)
	}
	if codeFiles >= 15 {
		add("wide-change", "", 8, "%d code files touched", codeFiles)
	}
	if addedCode >= 20 && !hasTests {
		add("no-tests", "", 12, "%d lines of code added and no test file changed", addedCode)
	}

	// Each category counts once, however many files match it.
	for _, s := range sensitive {
		var hits []string
		for _, f := range files {
			if !IsTest(f.Filename) && s.pattern.MatchString(f.Filename) {
				hits = append(hits, f.Filename)
			}
		}
		if len(hits) > 0 {
			detail := "touches " + s.name
			if len(hits) > 1 {
				detail += fmt.Sprintf(" (%d files)", len(hits))
			}
			add("sensitive-path", hits[0], s.points, "%s", strings.TrimSpace(detail))
		}
	}
	return signals
}
