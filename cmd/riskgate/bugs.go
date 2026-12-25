package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"riskgate/internal/bugs"
	"riskgate/internal/gh"
	"riskgate/internal/review"
)

func runCollectBugs(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("collect-bugs", flag.ContinueOnError)
	n := fs.Int("n", 10, "number of bug fixes to find")
	since := fs.String("since", time.Now().AddDate(-1, 0, 0).Format(time.DateOnly), "only PRs merged on or after this date")
	arg, err := oneArg(fs, args, "owner/repo")
	if err != nil {
		return err
	}
	owner, repo, err := splitRepo(arg)
	if err != nil {
		return err
	}
	if _, err := time.Parse(time.DateOnly, *since); err != nil {
		return fmt.Errorf("-since: want YYYY-MM-DD, got %q", *since)
	}
	refs, err := bugs.Collect(ctx, newGitHub(), owner, repo, *since, *n)
	if err != nil {
		return err
	}
	rows := [][]string{{"pr"}}
	for _, r := range refs {
		rows = append(rows, []string{r.String()})
	}
	if err := csv.NewWriter(stdout).WriteAll(rows); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "found %d of %d bug fixes\n", len(refs), *n)
	return nil
}

func readBugs(path string) ([]gh.Ref, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(rows) == 0 || len(rows[0]) != 1 || rows[0][0] != "pr" {
		return nil, fmt.Errorf("%s: want a CSV made by collect-bugs, with the header pr", path)
	}
	var refs []gh.Ref
	for i, row := range rows[1:] {
		ref, err := gh.ParseRef(row[0])
		if err != nil {
			return nil, fmt.Errorf("%s: row %d: %w", path, i+2, err)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func runEvalBugs(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("eval-bugs", flag.ContinueOnError)
	outPath := fs.String("out", "", "also write every finding to this CSV")
	arg, err := oneArg(fs, args, "CSV file")
	if err != nil {
		return err
	}
	refs, err := readBugs(arg)
	if err != nil {
		return err
	}
	a, err := newAnalyzer(false)
	if err != nil {
		return err
	}

	mark := func(r review.Result) string {
		if len(r.Findings) > 0 {
			return "FLAGGED"
		}
		return "quiet"
	}
	var outcomes []bugs.Outcome
	for i, ref := range refs {
		o, err := bugs.Run(ctx, a.GitHub, a.Reviewer, ref)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintf(stderr, "[%d/%d] skipped %s: %v\n", i+1, len(refs), ref, err)
			continue
		}
		outcomes = append(outcomes, o)
		fmt.Fprintf(stderr, "[%d/%d] buggy: %-7s  fixed: %-7s  %s\n", i+1, len(refs), mark(o.Buggy), mark(o.Fixed), ref)
	}
	if len(outcomes) == 0 {
		return errors.New("eval-bugs: no PRs were reviewed")
	}
	if *outPath != "" {
		if err := writeFindings(*outPath, outcomes); err != nil {
			return err
		}
	}

	s := bugs.Summarize(outcomes)
	line := func(label string, hits int) {
		low, high := bugs.Interval(hits, s.Total)
		fmt.Fprintf(stdout, "%s %d of %d (%.0f%%, 95%% interval %.0f%% to %.0f%%)\n",
			label, hits, s.Total, 100*float64(hits)/float64(s.Total), 100*low, 100*high)
	}
	fmt.Fprintf(stdout, "PRs reviewed:         %d of %d\n", s.Total, len(refs))
	line("Buggy code flagged:  ", s.Caught)
	line("Fixed code flagged:  ", s.FalseAlarm)
	fmt.Fprintf(stdout, "Findings dropped:     %d (bad citations)\n", s.Dropped)
	return nil
}

func writeFindings(path string, outcomes []bugs.Outcome) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	rows := [][]string{{"pr", "version", "severity", "file", "line", "reason"}}
	for _, o := range outcomes {
		for _, v := range []struct {
			name   string
			result review.Result
		}{{"buggy", o.Buggy}, {"fixed", o.Fixed}} {
			for _, x := range v.result.Findings {
				rows = append(rows, []string{o.Ref.String(), v.name, x.Severity, x.File, strconv.Itoa(x.Line), x.Reason})
			}
		}
	}
	return errors.Join(csv.NewWriter(f).WriteAll(rows), f.Close())
}
