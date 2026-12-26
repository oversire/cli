package ci

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

// report gives the stats as Markdown for an agent: the text of "Copy report for AI".
func report(s checks.CIStats) string {
	t := &reportText{}
	t.line("# OverSire CI report\n\nWindow: last %d days against the %d days before.", s.Days, s.Days)
	if s.Org != "" {
		t.line("Organization: %s.", s.Org)
	}
	if s.PreviousDays < s.Days {
		t.line("The period before has %d of %d days.", s.PreviousDays, s.Days)
	}
	t.summary(s)
	if s.Current.Runs == 0 {
		t.line("\nNo finished runs in this period.")
		return t.String()
	}
	t.workflows(s.Workflows)
	t.insights(s)
	t.lists(s)
	t.line("\n---\nTask for the agent: analyze the data above and propose concrete changes to the CI config, the tooling or the code " +
		"that cut failures and make runs faster. Give them in the order of priority. Prefer fixes with a large effect and a small effort.")
	return t.String()
}

// reportText collects the lines of a report.
type reportText struct{ strings.Builder }

func (t *reportText) line(format string, a ...any) { fmt.Fprintf(t, format+"\n", a...) }

func (b *reportText) summary(s checks.CIStats) {
	cur, prev := s.Current, s.Previous
	before := s.PreviousDays > 0
	b.line("\n## Summary\n\n| Metric | This period | Period before |\n|---|---|---|")
	row := func(name string, f func(checks.CITotals) string) {
		old := "—"
		if before {
			old = f(prev)
		}
		b.line("| %s | %s | %s |", name, f(cur), old)
	}
	row("Runs", func(t checks.CITotals) string { return fmt.Sprint(t.Runs) })
	row("Run-minutes", func(t checks.CITotals) string { return fmt.Sprintf("%.0f", t.Minutes) })
	row("Pass rate", func(t checks.CITotals) string { return cell(judged(t), "%.0f%%", t.PassRate*100) })
	row("Median run", func(t checks.CITotals) string { return cell(t.Runs > 0, "%.1f min", t.MedianMinutes) })
	row("p90 run", func(t checks.CITotals) string { return cell(t.Runs > 0, "%.1f min", t.P90Minutes) })
	row("Reruns", func(t checks.CITotals) string { return fmt.Sprint(t.Reruns) })
	row("Hung runs", func(t checks.CITotals) string { return fmt.Sprint(t.Hung) })
}

func (b *reportText) workflows(list []checks.CIWorkflowStats) {
	b.line("\n## Workflows by run-minutes\n\n| Repository | Workflow | Runs | Failures | Fail %% | Minutes | Avg minutes |\n|---|---|---|---|---|---|---|")
	for _, w := range list {
		b.line("| %s | %s | %d | %d | %.0f%% | %.0f | %.1f |", w.Repo, w.Workflow, w.Runs, w.Failed, failShare(w)*100, w.Minutes, w.AvgMinutes)
	}
}

func (b *reportText) insights(s checks.CIStats) {
	cur, prev := s.Current, s.Previous
	before := s.PreviousDays > 0
	b.line("\n## Insights\n")
	if judged(cur) {
		text := fmt.Sprintf("Pass rate %.0f%%", cur.PassRate*100)
		if d := (cur.PassRate - prev.PassRate) * 100; before && judged(prev) && math.Abs(d) >= 1 {
			text += fmt.Sprintf(", %s %.0f points against the period before", upDown(d), math.Abs(d))
		}
		b.line("- %s.", text)
	}
	failing := slices.DeleteFunc(slices.Clone(s.Workflows), func(w checks.CIWorkflowStats) bool { return w.Runs < 3 || failShare(w) < 0.2 })
	if len(failing) > 0 {
		w := slices.MaxFunc(failing, func(a, b checks.CIWorkflowStats) int { return int(math.Copysign(1, failShare(a)-failShare(b))) })
		b.line("- %s of %s failed %.0f%% of %d runs. It is the top source of failures. Look for flaky steps.", w.Workflow, w.Repo, failShare(w)*100, w.Runs)
	}
	if len(s.Workflows) > 0 {
		w := slices.MaxFunc(s.Workflows, func(a, b checks.CIWorkflowStats) int { return int(math.Copysign(1, a.AvgMinutes-b.AvgMinutes)) })
		if w.AvgMinutes > 5 {
			b.line("- %s of %s is the slowest at %.1f min on average. Think about a cache or smaller jobs.", w.Workflow, w.Repo, w.AvgMinutes)
		}
	}
	if before {
		b.line("- %d runs in this period (%+d against the period before).", cur.Runs, cur.Runs-prev.Runs)
		if d := cur.MedianMinutes - prev.MedianMinutes; prev.Runs > 0 && math.Abs(d)*60 >= 5 {
			b.line("- Median run time %.1f min (%s %.1f min against the period before).", cur.MedianMinutes, upDown(d), math.Abs(d))
		}
	} else {
		b.line("- %d runs in this period. There is no history of the period before.", cur.Runs)
	}
}

// lists writes the commits that failed and then passed, and the longest runs.
func (b *reportText) lists(s checks.CIStats) {
	if len(s.FailThenPass) > 0 {
		b.line("\n## Fail, then pass on the same commit\n")
		for _, f := range s.FailThenPass {
			b.line("- %s · %s on `%.8s`: failed run %s, passed run %s, %.0f min lost", f.Repo, f.Workflow, f.SHA, f.FailedRun, f.PassedRun, f.Minutes)
		}
	}
	if len(s.Longest) > 0 {
		b.line("\n## Longest runs\n")
		for _, r := range s.Longest {
			b.line("- %s · %s #%d: %.0f min, %s, %s", r.Repo, r.Workflow, r.Number, r.Minutes, r.Conclusion, r.URL)
		}
	}
}

// cell is "—" when the period has no runs to compute it from.
func cell(ok bool, format string, a ...any) string {
	if !ok {
		return "—"
	}
	return fmt.Sprintf(format, a...)
}

// judged tells that the period has runs that passed or failed.
func judged(t checks.CITotals) bool { return t.PassRate+t.FailedRate > 0 }

func failShare(w checks.CIWorkflowStats) float64 {
	if w.Runs == 0 {
		return 0
	}
	return float64(w.Failed) / float64(w.Runs)
}

func upDown(d float64) string {
	if d < 0 {
		return "down"
	}
	return "up"
}
