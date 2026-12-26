package ci

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestReport(t *testing.T) {
	normal := checks.CIStats{Days: 7, Org: "acme", PreviousDays: 7,
		Current:  checks.CITotals{Runs: 10, Minutes: 120, PassRate: 0.8, FailedRate: 0.2, MedianMinutes: 6, P90Minutes: 9, Reruns: 1},
		Previous: checks.CITotals{Runs: 8, Minutes: 90, PassRate: 0.9, FailedRate: 0.1, MedianMinutes: 5},
		Workflows: []checks.CIWorkflowStats{
			{Repo: "acme/app", Workflow: "ci", Runs: 8, Failed: 1, Minutes: 40, AvgMinutes: 5},
			{Repo: "acme/app", Workflow: "release", Runs: 4, Failed: 2, Minutes: 80, AvgMinutes: 20},
		},
		FailThenPass: []checks.CIFailThenPass{{Repo: "acme/app", Workflow: "ci", SHA: "0123456789abcdef", FailedRun: "1", PassedRun: "2", Minutes: 3}},
		Longest:      []checks.CILongRun{{Repo: "acme/app", Workflow: "release", Number: 12, Minutes: 40, Conclusion: "success", URL: "https://x/1"}},
	}
	short := normal
	short.PreviousDays, short.Previous = 0, checks.CITotals{}
	for _, tc := range []struct {
		name      string
		stats     checks.CIStats
		want, not []string
	}{
		{"a normal period", normal, []string{
			"Organization: acme.", "| Runs | 10 | 8 |", "| Pass rate | 80% | 90% |",
			"Pass rate 80%, down 10 points", "release of acme/app failed 50% of 4 runs", "is the slowest at 20.0 min",
			"10 runs in this period (+2", "Median run time 6.0 min (up 1.0 min", "on `01234567`: failed run 1, passed run 2",
			"release #12: 40 min, success, https://x/1", "Task for the agent",
		}, []string{"The period before has"}},
		{"no runs", checks.CIStats{Days: 30, PreviousDays: 30}, []string{
			"last 30 days", "| Pass rate | — | — |", "No finished runs in this period.",
		}, []string{"## Workflows", "Task for the agent"}},
		{"a short period before", short, []string{
			"The period before has 0 of 7 days.", "| Runs | 10 | — |", "There is no history of the period before.",
		}, []string{"against the period before)", "points against"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := report(tc.stats)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("no %q in:\n%s", w, got)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(got, w) {
					t.Errorf("%q is in:\n%s", w, got)
				}
			}
		})
	}
}
