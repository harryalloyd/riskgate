# riskgate

Scores how risky a GitHub pull request is to ship, from 0 to 100, and says why.

It combines simple rules, Go static checks and an LLM review. Every LLM finding must quote an added line from the diff. Findings that don't match are thrown away.

Inspired by [PRism](https://github.com/soni-ishan/PRism), a Microsoft AI Dev Days Hackathon winner. This is a separate implementation.

## Quick start

```sh
go build ./cmd/riskgate
export GITHUB_TOKEN=...      # a token with public read access is enough

# Rules only, no LLM key needed
./riskgate score -no-llm https://github.com/OWNER/REPO/pull/123

# With the LLM review
export OPENAI_API_KEY=...
export RISKGATE_MODEL=...    # any chat model on your account that supports JSON output
./riskgate score https://github.com/OWNER/REPO/pull/123
```

Flags go before the URL. Set `OPENAI_BASE_URL` to use another OpenAI-compatible provider. The LLM review sends the diff to that provider, so check you're allowed to before using it on private code.

## How it works

| Step | Code | What it does |
|---|---|---|
| Fetch | `internal/gh` | Gets the PR, its diff and the changed Go files |
| Rules | `internal/risk/rules.go` | Size, missing tests, sensitive paths |
| Go checks | `internal/risk/gocheck.go` | Unreleased locks, dropped cancel functions, endless goroutines, disabled TLS checks, insecure gRPC |
| LLM review | `internal/review` | Finds risky lines, then verifies each citation |
| Score | `internal/risk/signal.go` | Adds up points on a curve that levels off at 100 |

The model picks a severity for each finding, never the final score. This limits how far a wrong answer, or an instruction hidden in a diff, can move the result.

## Does it work?

### Test 1: can it predict reverts? No.

`collect` finds PRs that were later reverted and pairs each with a nearby merged PR. `eval` checks whether reverted PRs score higher. AUC 0.50 is a coin flip.

| Version | PRs (grpc-go) | AUC (95% interval) |
|---|---|---|
| Rules only | 50 | 0.52 (0.38 to 0.65) |
| Rules + Gemini 3.5 Flash-Lite, earlier and smaller set | 20 | 0.51 (0.30 to 0.71) |

Reverts turned out to be a weak label. PRs get reverted for reasons that aren't in the diff, such as flaky tests.

### Test 2: does the LLM catch real bugs?

```sh
./riskgate collect-bugs -n 10 grpc/grpc-go > evals/bugs.csv
./riskgate eval-bugs -out evals/results-bugs.csv evals/bugs.csv
```

`collect-bugs` finds small, recent bug fixes that came with a test. `eval-bugs` reverses each fix so the diff puts the bug back, then reviews both versions. A good reviewer flags the buggy one and stays quiet on the fixed one. Test files are hidden from the model, because a deleted regression test would give the answer away.

| Model | PRs | Buggy flagged | Fixed flagged |
|---|---|---|---|
| _run it_ | | | |

Always report both numbers. A reviewer that flags everything catches 100% of bugs. A flag also doesn't prove the model understood the bug, so read the reasons in the findings CSV.

## Known limits

- The point values are starting guesses. Tune them on one set of PRs and report results on a different set.
- A revert isn't always a bug, and a PR that wasn't reverted may still have caused one. Read the PRs in your test set.
- The model may remember public PRs from training. Prefer PRs merged after its training cutoff.
- The Go checks read syntax only. They have no type information and look at one function at a time.
- Very long diffs are cut before the LLM sees them. The report says when this happens.
