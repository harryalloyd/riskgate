// Package risk gathers signals about a pull request and turns them into a score.
package risk

import (
	"context"
	"fmt"
	"path"

	"riskgate/internal/diff"
	"riskgate/internal/gh"
	"riskgate/internal/review"
)

// Report is the full result for one pull request.
type Report struct {
	PR       string   `json:"pr"`
	Title    string   `json:"title"`
	Score    int      `json:"score"`
	Level    string   `json:"level"`
	Signals  []Signal `json:"signals"`
	LLM      LLMStats `json:"llm"`
	Warnings []string `json:"warnings,omitempty"` // what the score could not take into account
}

// LLMStats counts what happened to the model's findings.
type LLMStats struct {
	Kept      int  `json:"kept"`
	Dropped   int  `json:"dropped"` // failed the citation check
	Truncated bool `json:"truncated"`
}

// Analyzer runs every check. Reviewer may be nil to use rules only.
type Analyzer struct {
	GitHub   *gh.Client
	Reviewer *review.Reviewer
}

// The model picks a severity, never the score. That bounds how much a wrong
// answer, or an instruction hidden in a diff, can move the result.
var severityPoints = map[string]float64{"low": 5, "medium": 12, "high": 25}

// Analyze scores one pull request.
func (a *Analyzer) Analyze(ctx context.Context, ref gh.Ref) (Report, error) {
	pr, err := a.GitHub.PullRequest(ctx, ref)
	if err != nil {
		return Report{}, err
	}
	files, err := a.GitHub.Files(ctx, ref)
	if err != nil {
		return Report{}, err
	}

	report := Report{PR: ref.String(), Title: pr.Title}
	warn := func(format string, args ...any) {
		report.Warnings = append(report.Warnings, fmt.Sprintf(format, args...))
	}

	signals := CheckRules(files)
	for _, f := range files {
		if f.Patch == "" && f.Additions > 0 {
			warn("%s: GitHub sent no diff, so its contents were not checked", f.Filename)
			continue
		}
		if path.Ext(f.Filename) != ".go" || IsTest(f.Filename) || f.Additions == 0 {
			continue
		}
		src, err := a.GitHub.Content(ctx, ref, f.Filename, pr.Head.SHA)
		if err != nil {
			if ctx.Err() != nil {
				return Report{}, ctx.Err()
			}
			warn("%s: Go checks skipped: %v", f.Filename, err)
			continue
		}
		found, err := CheckGo(f.Filename, src, diff.Added(f.Patch))
		if err != nil {
			warn("Go checks skipped: %v", err)
			continue
		}
		signals = append(signals, found...)
	}

	if a.Reviewer != nil {
		result, err := a.Reviewer.Review(ctx, files)
		if err != nil {
			return Report{}, err
		}
		report.LLM = LLMStats{Kept: len(result.Findings), Dropped: result.Rejected, Truncated: result.Truncated}
		for _, f := range result.Findings {
			points, ok := severityPoints[f.Severity]
			if !ok {
				points = severityPoints["low"]
			}
			signals = append(signals, Signal{Source: "llm", Name: "review", File: f.File, Line: f.Line, Points: points, Detail: f.Reason})
		}
		if result.Rejected > 0 {
			warn("dropped %d LLM finding(s) whose citation didn't match the diff", result.Rejected)
		}
		if result.Truncated {
			warn("the diff was too long, so the LLM saw only the first part")
		}
	}

	report.Signals = Top(signals, len(signals))
	report.Score = Score(signals)
	report.Level = Level(report.Score)
	return report, nil
}
