package risk

import (
	"math"
	"sort"
)

// Signal is one piece of evidence that a pull request is risky.
type Signal struct {
	Source string  `json:"source"` // "rule", "go" or "llm"
	Name   string  `json:"name"`
	File   string  `json:"file,omitempty"`
	Line   int     `json:"line,omitempty"`
	Points float64 `json:"points"`
	Detail string  `json:"detail"`
}

// scale controls how fast points saturate: 50 points gives a score of 63.
const scale = 50

// Score turns signals into 0-100. It saturates, so a long tail of small
// findings can't drown out one serious finding, and it never exceeds 100.
func Score(signals []Signal) int {
	var total float64
	for _, s := range signals {
		total += s.Points
	}
	return int(math.Round(100 * (1 - math.Exp(-total/scale))))
}

// Level is a readable band for a score. Tune the cutoffs from eval results.
func Level(score int) string {
	switch {
	case score >= 60:
		return "HIGH"
	case score >= 30:
		return "MEDIUM"
	default:
		return "LOW"
	}
}

// Top returns the n heaviest signals.
func Top(signals []Signal, n int) []Signal {
	sorted := append([]Signal(nil), signals...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Points > sorted[j].Points })
	return sorted[:min(n, len(sorted))]
}
