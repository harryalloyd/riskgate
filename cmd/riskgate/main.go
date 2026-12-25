// Command riskgate scores how risky a GitHub pull request is to ship.
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"riskgate/internal/eval"
	"riskgate/internal/gh"
	"riskgate/internal/review"
	"riskgate/internal/risk"
)

const usage = `riskgate scores how risky a pull request is to ship.

  riskgate score   [-no-llm] [-json] <pr-url>
  riskgate collect [-n 10] <owner/repo>            find reverted PRs, print a CSV
  riskgate eval    [-no-llm] [-threshold 50] [-out results.csv] <prs.csv>
  riskgate collect-bugs [-n 10] [-since YYYY-MM-DD] <owner/repo>   find bug fixes, print a CSV
  riskgate eval-bugs    [-out findings.csv] <bugs.csv>             does the LLM catch them?

Environment:
  GITHUB_TOKEN      recommended; without it GitHub's rate limit is very low
  OPENAI_API_KEY    needed unless you pass -no-llm
  RISKGATE_MODEL    model name, needed unless you pass -no-llm
  GITHUB_API_URL    optional, for GitHub Enterprise
  OPENAI_BASE_URL   optional, for any OpenAI-compatible endpoint
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "riskgate:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("missing command\n\n" + usage)
	}
	switch args[0] {
	case "score":
		return runScore(ctx, args[1:], stdout)
	case "collect":
		return runCollect(ctx, args[1:], stdout, stderr)
	case "eval":
		return runEval(ctx, args[1:], stdout, stderr)
	case "collect-bugs":
		return runCollectBugs(ctx, args[1:], stdout, stderr)
	case "eval-bugs":
		return runEvalBugs(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

func newGitHub() *gh.Client {
	client := gh.New(os.Getenv("GITHUB_TOKEN"))
	if base := os.Getenv("GITHUB_API_URL"); base != "" {
		client.BaseURL = strings.TrimRight(base, "/")
	}
	return client
}

func newAnalyzer(noLLM bool) (*risk.Analyzer, error) {
	a := &risk.Analyzer{GitHub: newGitHub()}
	if noLLM {
		return a, nil
	}
	key, model := os.Getenv("OPENAI_API_KEY"), os.Getenv("RISKGATE_MODEL")
	if key == "" || model == "" {
		return nil, errors.New("set OPENAI_API_KEY and RISKGATE_MODEL, or pass -no-llm to use rules only")
	}
	base := os.Getenv("OPENAI_BASE_URL")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	a.Reviewer = review.New(base, key, model)
	a.Reviewer.OnRetry = func(err error, wait time.Duration) {
		msg, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(os.Stderr, "  %.120s; retrying in %s\n", msg, wait)
	}
	return a, nil
}

func oneArg(fs *flag.FlagSet, args []string, what string) (string, error) {
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 1 {
		return "", fmt.Errorf("%s: want exactly one %s, after any flags", fs.Name(), what)
	}
	return fs.Arg(0), nil
}

func runScore(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("score", flag.ContinueOnError)
	noLLM := fs.Bool("no-llm", false, "use rules only")
	asJSON := fs.Bool("json", false, "print the full report as JSON")
	arg, err := oneArg(fs, args, "pull request")
	if err != nil {
		return err
	}
	ref, err := gh.ParseRef(arg)
	if err != nil {
		return err
	}
	a, err := newAnalyzer(*noLLM)
	if err != nil {
		return err
	}
	report, err := a.Analyze(ctx, ref)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	printReport(stdout, report)
	return nil
}

func printReport(w io.Writer, r risk.Report) {
	fmt.Fprintf(w, "%s\n%s\n\nRisk %d/100 (%s)\n", r.Title, r.PR, r.Score, r.Level)
	if len(r.Signals) == 0 {
		fmt.Fprintln(w, "  No risk signals found.")
	}
	for i, s := range risk.Top(r.Signals, 3) {
		where := s.File
		if s.Line > 0 {
			where += ":" + strconv.Itoa(s.Line)
		}
		if where != "" {
			where = "  " + where
		}
		fmt.Fprintf(w, "  %d. [%s/%s] %s%s\n", i+1, s.Source, s.Name, s.Detail, where)
	}
	if extra := len(r.Signals) - 3; extra > 0 {
		fmt.Fprintf(w, "  ...and %d more (use -json)\n", extra)
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "  note: %s\n", warning)
	}
}

func splitRepo(s string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(s, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("want owner/repo, got %q", s)
	}
	return owner, repo, nil
}

func runCollect(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	n := fs.Int("n", 10, "number of reverted PRs to find; each gets one control")
	arg, err := oneArg(fs, args, "owner/repo")
	if err != nil {
		return err
	}
	owner, repo, err := splitRepo(arg)
	if err != nil {
		return err
	}
	cases, err := eval.Collect(ctx, newGitHub(), owner, repo, *n)
	if err != nil {
		return err
	}
	out := csv.NewWriter(stdout)
	rows := [][]string{{"pr", "reverted"}}
	for _, c := range cases {
		rows = append(rows, []string{c.Ref.String(), strconv.FormatBool(c.Reverted)})
	}
	if err := out.WriteAll(rows); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "found %d of %d pairs\n", len(cases)/2, *n)
	return nil
}

func runEval(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	noLLM := fs.Bool("no-llm", false, "use rules only")
	threshold := fs.Int("threshold", 50, "flag scores at or above this")
	outPath := fs.String("out", "", "also write per-PR scores to this CSV")
	arg, err := oneArg(fs, args, "CSV file")
	if err != nil {
		return err
	}
	f, err := os.Open(arg)
	if err != nil {
		return err
	}
	defer f.Close()
	cases, err := eval.ReadCases(f)
	if err != nil {
		return fmt.Errorf("%s: %w", arg, err)
	}
	a, err := newAnalyzer(*noLLM)
	if err != nil {
		return err
	}

	var scored []eval.Case
	var kept, dropped, truncated int
	for i, c := range cases {
		report, err := a.Analyze(ctx, c.Ref)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintf(stderr, "[%d/%d] skipped %s: %v\n", i+1, len(cases), c.Ref, err)
			continue
		}
		c.Score = report.Score
		scored = append(scored, c)
		note := ""
		if !*noLLM {
			kept += report.LLM.Kept
			dropped += report.LLM.Dropped
			note = fmt.Sprintf("  llm: %d kept, %d dropped", report.LLM.Kept, report.LLM.Dropped)
			if report.LLM.Truncated {
				truncated++
				note += ", diff cut"
			}
		}
		fmt.Fprintf(stderr, "[%d/%d] %3d reverted=%-5t %s%s\n", i+1, len(cases), c.Score, c.Reverted, c.Ref, note)
	}

	if *outPath != "" {
		if err := writeScores(*outPath, scored); err != nil {
			return err
		}
	}
	auc, ok := eval.AUC(scored)
	if !ok {
		return errors.New("eval: need at least one scored PR from each group")
	}
	low, high := eval.Interval(scored)
	caught, falseAlarms := eval.Rates(scored, *threshold)
	fmt.Fprintf(stdout, "PRs scored:      %d of %d\n", len(scored), len(cases))
	fmt.Fprintf(stdout, "AUC:             %.2f (95%% interval %.2f to %.2f; 0.50 is a coin flip)\n", auc, low, high)
	fmt.Fprintf(stdout, "At score >= %d:  caught %.0f%% of reverted PRs, flagged %.0f%% of the others\n", *threshold, 100*caught, 100*falseAlarms)
	if !*noLLM {
		fmt.Fprintf(stdout, "LLM findings:    %d kept, %d dropped by the citation check; %d diffs cut short\n", kept, dropped, truncated)
	}
	return nil
}

func writeScores(path string, cases []eval.Case) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	rows := [][]string{{"pr", "reverted", "score"}}
	for _, c := range cases {
		rows = append(rows, []string{c.Ref.String(), strconv.FormatBool(c.Reverted), strconv.Itoa(c.Score)})
	}
	return errors.Join(csv.NewWriter(f).WriteAll(rows), f.Close())
}
