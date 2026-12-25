// Package bugs measures the LLM reviewer on real bugs.
//
// It takes merged pull requests that fixed a bug and reverses their diffs, so
// each diff puts the bug back. A useful reviewer flags the reversed (buggy)
// version and stays quiet on the original (fixed) version.
package bugs

import (
	"context"
	"math"
	"regexp"
	"strings"

	"riskgate/internal/diff"
	"riskgate/internal/gh"
	"riskgate/internal/review"
	"riskgate/internal/risk"
)

// maxChanged keeps cases small enough that the bug is the main thing in the diff.
const maxChanged = 150

var (
	fixTitle = regexp.MustCompile(`(?i)\bfix(es|ed)?\b`)
	notABug  = regexp.MustCompile(`(?i)\b(typos?|docs?|comments?|lint|vet|flak\w*|tests?|ci|build|revert|examples?)\b`)
)

// Collect returns up to n recent bug-fix PRs merged on or after since (YYYY-MM-DD).
func Collect(ctx context.Context, client *gh.Client, owner, repo, since string, n int) ([]gh.Ref, error) {
	var refs []gh.Ref
	for page := 1; page <= 5 && len(refs) < n; page++ {
		prs, err := client.MergedFixes(ctx, owner, repo, since, page)
		if err != nil {
			return nil, err
		}
		for _, pr := range prs {
			if len(refs) == n {
				break
			}
			if pr.User.Type == "Bot" || !fixTitle.MatchString(pr.Title) || notABug.MatchString(pr.Title) {
				continue
			}
			ref := gh.Ref{Owner: owner, Repo: repo, Number: pr.Number}
			files, err := client.Files(ctx, ref)
			if err != nil {
				return nil, err
			}
			if usable(files) {
				refs = append(refs, ref)
			}
		}
		if len(prs) < 100 {
			break
		}
	}
	return refs, nil
}

// usable keeps small fixes that changed a test, which is evidence the bug was
// real, and that removed or replaced code. A fix that only adds lines leaves
// nothing to cite once it is reversed.
func usable(files []gh.File) bool {
	hasTest, removedCode, changed := false, false, 0
	for _, f := range files {
		if risk.IsTest(f.Filename) {
			hasTest = hasTest || f.Additions > 0
			continue
		}
		if !risk.IsCode(f.Filename) {
			continue
		}
		if f.Patch == "" {
			return false
		}
		changed += f.Additions + f.Deletions
		for _, l := range diff.Parse(f.Patch) {
			text := strings.TrimSpace(l.Text)
			if l.Op == '-' && len(text) > 2 && !strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "#") {
				removedCode = true
			}
		}
	}
	return hasTest && removedCode && changed <= maxChanged
}

// Versions returns the diff that adds the bug and the diff that fixes it.
// Tests are left out of both: seeing a regression test disappear would give
// the answer away.
func Versions(files []gh.File) (buggy, fixed []gh.File) {
	for _, f := range files {
		if !risk.IsCode(f.Filename) || f.Patch == "" {
			continue
		}
		fixed = append(fixed, f)

		r := f
		r.Patch = diff.Reverse(f.Patch)
		r.Additions, r.Deletions = f.Deletions, f.Additions
		switch f.Status {
		case "added":
			r.Status = "removed"
		case "removed":
			r.Status = "added"
		}
		buggy = append(buggy, r)
	}
	return buggy, fixed
}

// Outcome is what the reviewer said about both versions of one PR.
type Outcome struct {
	Ref          gh.Ref
	Buggy, Fixed review.Result
}

// Run reviews both versions of one PR.
func Run(ctx context.Context, client *gh.Client, r *review.Reviewer, ref gh.Ref) (Outcome, error) {
	files, err := client.Files(ctx, ref)
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{Ref: ref}
	buggy, fixed := Versions(files)
	if out.Buggy, err = r.Review(ctx, buggy); err != nil {
		return Outcome{}, err
	}
	out.Fixed, err = r.Review(ctx, fixed)
	return out, err
}

// Summary counts PRs, not findings.
type Summary struct {
	Total      int
	Caught     int // buggy version flagged
	FalseAlarm int // fixed version flagged
	Dropped    int // findings that failed the citation check
}

// Summarize totals the outcomes.
func Summarize(outcomes []Outcome) Summary {
	s := Summary{Total: len(outcomes)}
	for _, o := range outcomes {
		if len(o.Buggy.Findings) > 0 {
			s.Caught++
		}
		if len(o.Fixed.Findings) > 0 {
			s.FalseAlarm++
		}
		s.Dropped += o.Buggy.Rejected + o.Fixed.Rejected
	}
	return s
}

// Interval is the 95% Wilson interval for hits out of total.
func Interval(hits, total int) (low, high float64) {
	if total == 0 {
		return 0, 1
	}
	const z = 1.96
	n, p := float64(total), float64(hits)/float64(total)
	mid := (p + z*z/(2*n)) / (1 + z*z/n)
	half := z / (1 + z*z/n) * math.Sqrt(p*(1-p)/n+z*z/(4*n*n))
	return max(0, mid-half), min(1, mid+half)
}
