// Package eval measures whether risk scores separate reverted pull requests
// from ones that stuck.
package eval

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"riskgate/internal/gh"
	"riskgate/internal/risk"
)

// Case is one labeled pull request.
type Case struct {
	Ref      gh.Ref
	Reverted bool
	Score    int
}

// ReadCases reads a CSV with the header pr,reverted.
func ReadCases(r io.Reader) ([]Case, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows[0]) != 2 || rows[0][0] != "pr" || rows[0][1] != "reverted" {
		return nil, errors.New("want a CSV with the header pr,reverted")
	}
	var cases []Case
	for i, row := range rows[1:] {
		ref, err := gh.ParseRef(row[0])
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i+2, err)
		}
		reverted, err := strconv.ParseBool(row[1])
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i+2, err)
		}
		cases = append(cases, Case{Ref: ref, Reverted: reverted})
	}
	return cases, nil
}

// AUC is the chance that a random reverted PR outscores a random kept one.
// 0.5 is a coin flip and 1.0 is perfect. ok is false if a class is missing.
func AUC(cases []Case) (auc float64, ok bool) {
	var wins, pairs float64
	for _, bad := range cases {
		if !bad.Reverted {
			continue
		}
		for _, good := range cases {
			if good.Reverted {
				continue
			}
			pairs++
			switch {
			case bad.Score > good.Score:
				wins++
			case bad.Score == good.Score:
				wins += 0.5
			}
		}
	}
	if pairs == 0 {
		return 0, false
	}
	return wins / pairs, true
}

// Interval is a 95% bootstrap interval for AUC. Expect it to be wide on small
// test sets. It resamples within each class and uses a fixed seed.
func Interval(cases []Case) (low, high float64) {
	var bad, good []Case
	for _, c := range cases {
		if c.Reverted {
			bad = append(bad, c)
		} else {
			good = append(good, c)
		}
	}
	if len(bad) == 0 || len(good) == 0 {
		return 0, 1
	}
	rng := rand.New(rand.NewPCG(1, 2))
	const rounds = 2000
	aucs := make([]float64, rounds)
	sample := make([]Case, 0, len(cases))
	for i := range aucs {
		sample = sample[:0]
		for range bad {
			sample = append(sample, bad[rng.IntN(len(bad))])
		}
		for range good {
			sample = append(sample, good[rng.IntN(len(good))])
		}
		aucs[i], _ = AUC(sample)
	}
	sort.Float64s(aucs)
	return aucs[rounds*25/1000], aucs[rounds*975/1000]
}

// Rates returns the share of reverted PRs caught, and the share of kept PRs
// wrongly flagged, when every score at or above threshold is flagged.
func Rates(cases []Case, threshold int) (caught, falseAlarms float64) {
	var bad, good, badHit, goodHit float64
	for _, c := range cases {
		hit := c.Score >= threshold
		if c.Reverted {
			bad++
			if hit {
				badHit++
			}
		} else {
			good++
			if hit {
				goodHit++
			}
		}
	}
	if bad > 0 {
		caught = badHit / bad
	}
	if good > 0 {
		falseAlarms = goodHit / good
	}
	return caught, falseAlarms
}

// GitHub's Revert button writes "Reverts owner/repo#123" in the new PR's body.
var revertsPattern = regexp.MustCompile(`(?i)\breverts\s+(?:([\w.-]+/[\w.-]+))?#(\d+)`)

func revertedNumber(body, owner, repo string) (int, bool) {
	m := revertsPattern.FindStringSubmatch(body)
	if m == nil || (m[1] != "" && !strings.EqualFold(m[1], owner+"/"+repo)) {
		return 0, false
	}
	n, err := strconv.Atoi(m[2])
	return n, err == nil && n > 0
}

func usable(pr gh.PR) bool {
	return pr.MergedAt != nil && pr.User.Type != "Bot" && !strings.HasPrefix(strings.ToLower(pr.Title), "revert")
}

// Collect finds up to n reverted PRs and pairs each with a nearby merged PR
// that has no known revert, so both groups come from the same period.
func Collect(ctx context.Context, client *gh.Client, owner, repo string, n int) ([]Case, error) {
	reverts, err := client.MergedReverts(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	used := map[int]bool{} // every reverted PR we know of, plus chosen controls
	var candidates []int
	for _, r := range reverts {
		if num, ok := revertedNumber(r.Body, owner, repo); ok && !used[num] {
			used[num] = true
			candidates = append(candidates, num)
		}
	}

	fetch := func(num int) (gh.PR, bool, error) {
		pr, err := client.PullRequest(ctx, gh.Ref{Owner: owner, Repo: repo, Number: num})
		var status *gh.StatusError
		if errors.As(err, &status) && status.Code == 404 {
			return pr, false, nil // the number belongs to an issue
		}
		if err != nil || !usable(pr) {
			return pr, false, err
		}
		files, err := client.Files(ctx, gh.Ref{Owner: owner, Repo: repo, Number: num})
		if err != nil {
			return pr, false, err
		}
		for _, f := range files {
			if risk.IsCode(f.Filename) {
				return pr, true, nil
			}
		}
		return pr, false, nil // only tests, docs, scripts or config
	}

	var cases []Case
	for _, num := range candidates {
		if len(cases) >= 2*n {
			break
		}
		_, ok, err := fetch(num)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		const maxTries = 25
		for c := num - 1; c > 0 && c >= num-maxTries; c-- {
			if used[c] {
				continue
			}
			_, ok, err := fetch(c)
			if err != nil {
				return nil, err
			}
			if ok {
				used[c] = true
				cases = append(cases,
					Case{Ref: gh.Ref{Owner: owner, Repo: repo, Number: num}, Reverted: true},
					Case{Ref: gh.Ref{Owner: owner, Repo: repo, Number: c}})
				break
			}
		}
	}
	return cases, nil
}
