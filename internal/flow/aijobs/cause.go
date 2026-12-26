// Package aijobs holds the AI jobs of the daemon.
package aijobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

// The limits of the record and of the input.
const (
	causeKind  = "ci-explanation"
	causeKeep  = 100
	fallback   = 40 // log lines when the jobs doc has no tail
	tailLines  = 60
	errorLines = 40
	logBudget  = 12_000
	lineCap    = 400
	maxFiles   = 40
	separator  = "--- last lines ---"
	dateMillis = "2006-01-02T15:04:05.000Z07:00"
)

// Jobs reads the jobs of a run attempt (ci.Reader).
type Jobs interface {
	Jobs(ctx context.Context, repo, run string, attempt int) (checks.CIJobsDoc, error)
}

// Logs reads the last lines of the log of a job (*ci.Logs).
type Logs interface {
	Get(ctx context.Context, repo, jobID string, lines int, fresh bool) (checks.CILogView, error)
}

// Files gives the files that a commit changed.
type Files interface {
	CommitFiles(ctx context.Context, repo, sha string) ([]string, error)
}

// Cause finds why a run failed, and saves the answer for all clients.
type Cause struct {
	ai    *ai.Client
	out   *ai.Outputs
	jobs  Jobs
	logs  Logs
	files Files
}

func NewCause(client *ai.Client, out *ai.Outputs, jobs Jobs, logs Logs, files Files) *Cause {
	return &Cause{ai: client, out: out, jobs: jobs, logs: logs, files: files}
}

// Explain asks the AI for the cause of the failed job: the given one, else the first failure, else the first
// failed job. auto: a job of the daemon asks, not a person.
func (c *Cause) Explain(ctx context.Context, run checks.CIRun, repo, job string, auto bool) (checks.CIExplanation, error) {
	attempt := max(run.Attempt, 1)
	doc, err := c.jobs.Jobs(ctx, repo, run.ID, attempt)
	if err != nil {
		return checks.CIExplanation{}, err
	}
	failed, lines := failedJob(doc, run, job)
	if len(lines.tail) == 0 && failed.ID != "" {
		// A log that does not read leaves the messages of the failure.
		if view, err := c.logs.Get(ctx, repo, failed.ID, fallback, false); err == nil {
			lines.tail = view.Lines
		}
	}
	if len(lines.tail) == 0 {
		lines.tail = lines.messages
	}
	files, err := c.files.CommitFiles(ctx, repo, run.HeadSha)
	if err != nil {
		files = nil // the prompt then says "unknown"
	}
	key := run.URL + "#" + strconv.Itoa(attempt)
	task := ai.AITask{Schema: 1, ID: "failureReason:" + key, Kind: "failureReason", Input: failureInput(run, failed.Name, lines.tail, files)}
	ask := c.ai.Run
	if auto {
		ask = c.ai.RunAuto
	}
	res, err := ask(ctx, task)
	switch {
	case errors.Is(err, ai.ErrNotConfigured):
		if err == ai.ErrNotConfigured {
			return checks.CIExplanation{}, ci.NoEngine("Set an AI engine in Settings › AI.")
		}
		return checks.CIExplanation{}, ci.NoEngine(err.Error())
	case err != nil:
		return checks.CIExplanation{}, ci.AIFailed(err.Error())
	}
	out, ok := parseCause(res.Text)
	if !ok {
		return checks.CIExplanation{}, ci.AIFailed("The AI reply had no cause.")
	}
	out.Repo, out.Run, out.Attempt, out.Job, out.At, out.Source = repo, run.ID, attempt, failed.ID, res.At, "ai"
	body := map[string]string{"cause": out.Cause, "fix": out.Fix, "confidence": out.Confidence, "at": out.At.Format(dateMillis)}
	if err := c.out.Put(causeKind, key, key, body, causeKeep); err != nil {
		slog.WarnContext(ctx, "aijobs: cannot save the cause", "run", run.URL, "err", err)
	}
	return out, nil
}

type jobLines struct{ tail, messages []string }

// failedJob selects the job as the app does.
func failedJob(doc checks.CIJobsDoc, run checks.CIRun, want string) (checks.CIJob, jobLines) {
	var lines jobLines
	id := want
	if i := slices.IndexFunc(doc.Failures, func(f checks.CIFailureView) bool { return want == "" || f.JobID == want }); i >= 0 {
		f := doc.Failures[i]
		lines, id = jobLines{f.LogTail, f.Messages}, cmp.Or(want, f.JobID)
	}
	i := slices.IndexFunc(doc.Jobs, func(j checks.CIJob) bool { return id != "" && j.ID == id })
	if i < 0 {
		i = slices.IndexFunc(doc.Jobs, func(j checks.CIJob) bool { return checks.CIFailedConclusion(j.Conclusion) })
	}
	if i < 0 {
		return checks.CIJob{ID: want, Name: cmp.Or(run.WorkflowName, run.Name)}, lines
	}
	return doc.Jobs[i], lines
}

func failureInput(run checks.CIRun, job string, lines, files []string) ai.AIInput {
	var errorsOf []string
	for _, line := range lines {
		if isError(line) {
			errorsOf = append(errorsOf, line)
		}
	}
	changed := "unknown"
	if len(files) > 0 {
		changed = strings.Join(files[:min(len(files), maxFiles)], ", ")
	}
	return ai.AIInput{Text: logText(errorsOf, lines), Context: map[string]string{
		"workflow": cmp.Or(run.WorkflowName, run.Name), "number": strconv.Itoa(run.Number), "branch": run.HeadBranch,
		"sha": run.HeadSha[:min(len(run.HeadSha), 7)], "commit": run.DisplayTitle, "job": job, "files": changed}}
}

func isError(line string) bool {
	l := strings.ToLower(line)
	return strings.HasPrefix(line, "##[error]") || strings.Contains(l, "error:") || strings.HasPrefix(l, "fail") ||
		strings.Contains(l, "--- fail") || strings.Contains(l, "panic:") || strings.Contains(l, "exit code 1")
}

// logText gives the error lines and the last lines that fit the budget. The tail keeps at least half of it,
// because the end of a log tells the most.
func logText(errorsOf, tail []string) string {
	last := func(lines []string, n int) []string {
		out := slices.Clone(lines[max(0, len(lines)-n):])
		for i, l := range out {
			out[i] = clip(l, lineCap, "…")
		}
		return out
	}
	size := func(lines []string) (n int) {
		for _, l := range lines {
			n += utf8.RuneCountInString(l) + 1
		}
		return n
	}
	fit := func(lines []string, budget int) []string {
		start, used := len(lines), 0
		for start > 0 && used+utf8.RuneCountInString(lines[start-1])+1 <= budget {
			start--
			used += utf8.RuneCountInString(lines[start]) + 1
		}
		return lines[start:]
	}
	room := logBudget - len(separator) - 1
	t := fit(last(tail, tailLines), room)
	e := fit(last(errorsOf, errorLines), max(logBudget/2, room-size(t)))
	t = fit(t, room-size(e))
	return strings.Join(slices.Concat(e, []string{separator}, t), "\n")
}

// clip cuts s to n characters and then adds mark.
func clip(s string, n int, mark string) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + mark
}

// parseCause reads the reply of the prompt failureReason.
func parseCause(reply string) (checks.CIExplanation, bool) {
	raw, ok := ai.Object(reply)
	var o map[string]any
	if !ok || json.Unmarshal(raw, &o) != nil {
		return checks.CIExplanation{}, false
	}
	cause, _ := o["cause"].(string)
	fix, _ := o["fix"].(string)
	confidence, _ := o["confidence"].(string)
	if !slices.Contains([]string{"low", "medium", "high"}, confidence) {
		confidence = "low"
	}
	cause = strings.TrimSpace(cause)
	return checks.CIExplanation{Cause: clip(cause, 400, ""), Fix: clip(fix, 300, ""), Confidence: confidence}, cause != ""
}
