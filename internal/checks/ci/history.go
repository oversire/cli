package ci

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

// HistoryQuery picks runs by the time they were created. Empty fields match all.
type HistoryQuery struct {
	Repos        []string
	Since, Until time.Time // Since is included, Until is not. A zero time is open.
	Workflow     string    // the workflow name
	Events       []string
	WithJobs     bool
}

// AttemptSummary is one attempt of a run. Minutes is the sum of the job times, or the run time when the Book has no jobs.
type AttemptSummary struct {
	Attempt    int
	Conclusion string
	Minutes    float64
}

// HistoryRun is a run with its jobs of all attempts. Jobs is empty unless the query asks for jobs.
type HistoryRun struct {
	Repo     string
	Run      checks.CIRun
	Jobs     []checks.CIJob
	Attempts []AttemptSummary
	// JobsKnown is true when the Book holds jobs of the run. Else Attempts has one entry made from the run.
	JobsKnown bool
}

// Created gives the time the run entered the queue.
func (h HistoryRun) Created() time.Time { return parseTime(h.Run.CreatedAt) }

// Minutes gives the wall time of the run from its start to its last update. An open run gives 0.
func (h HistoryRun) Minutes() float64 {
	if h.Run.Status != "completed" {
		return 0
	}
	start := parseTime(h.Run.StartedAt)
	if start.IsZero() {
		start = parseTime(h.Run.CreatedAt)
	}
	end := parseTime(h.Run.UpdatedAt)
	if start.IsZero() || end.Before(start) {
		return 0
	}
	return end.Sub(start).Minutes()
}

// Cost gives the run minutes of all attempts: the job times when the Book has them, else the wall time.
func (h HistoryRun) Cost() float64 {
	var sum float64
	for _, a := range h.Attempts {
		sum += a.Minutes
	}
	if sum == 0 {
		return h.Minutes()
	}
	return sum
}

// JobMinutes gives the wall time of a job. A job that did not end gives 0.
func JobMinutes(j checks.CIJob) float64 {
	start, end := parseTime(j.StartedAt), parseTime(j.CompletedAt)
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return 0
	}
	return end.Sub(start).Minutes()
}

// PutJobs replaces the jobs of one attempt of a run. A job with no attempt gets this one.
func (b *Book) PutJobs(repo, run string, attempt int, jobs []checks.CIJob) error {
	return b.write(func(tx *store.Tx) error { return b.putJobs(tx, repo, run, attempt, jobs) })
}

func (b *Book) putJobs(tx *store.Tx, repo, run string, attempt int, jobs []checks.CIJob) error {
	attempt = max(attempt, 1)
	if _, err := tx.ExecContext(tx.Context(), "DELETE FROM ci_jobs WHERE repo = ? AND run = ? AND attempt = ?", repo, run, attempt); err != nil {
		return err
	}
	seen := b.now().UnixMilli()
	for _, j := range jobs {
		labels, err := json.Marshal(slices.Clone(j.Labels))
		if err != nil {
			return err
		}
		steps, err := json.Marshal(slices.Clone(j.Steps))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(tx.Context(), `INSERT OR REPLACE INTO ci_jobs (repo, id, run, attempt, name, status, conclusion, created, started, completed, runner, labels, steps_json, seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, repo, j.ID, run, attempt, j.Name, j.Status, j.Conclusion,
			millis(parseTime(j.CreatedAt)), millis(parseTime(j.StartedAt)), millis(parseTime(j.CompletedAt)), j.RunnerName,
			string(labels), string(steps), seen); err != nil {
			return err
		}
	}
	return nil
}

// PutHistoryDay notes that a `checks.history` doc of the day exists. A day is final when all its docs are final.
func (b *Book) PutHistoryDay(repo, day string, final bool, part int) error {
	return b.write(func(tx *store.Tx) error { return b.putHistoryDay(tx, repo, day, final, part) })
}

func (b *Book) putHistoryDay(tx *store.Tx, repo, day string, final bool, part int) error {
	if part > 0 {
		_, err := tx.ExecContext(tx.Context(), `UPDATE ci_history_days SET final = final AND ? WHERE repo = ? AND day = ?`, final, repo, day)
		return err
	}
	_, err := tx.ExecContext(tx.Context(), `INSERT INTO ci_history_days (repo, day, final) VALUES (?, ?, ?)
		ON CONFLICT(repo, day) DO UPDATE SET final = excluded.final`, repo, day, final)
	return err
}

// Covered gives the first day with a final history doc of the repo. ok is false when the repo has none.
func (b *Book) Covered(repo string) (since time.Time, ok bool) {
	var day sql.NullString
	if err := b.read().QueryRow("SELECT MIN(day) FROM ci_history_days WHERE repo = ? AND final = 1", repo).Scan(&day); err != nil || !day.Valid {
		return time.Time{}, false
	}
	t, err := time.Parse(time.DateOnly, day.String)
	return t, err == nil
}

// History gives the runs that match q, oldest first by creation time, with their attempts.
func (b *Book) History(q HistoryQuery) ([]HistoryRun, error) {
	var (
		where []string
		args  []any
	)
	created := "COALESCE(NULLIF(created, 0), updated)"
	if len(q.Repos) > 0 {
		where = append(where, "repo IN ("+placeholders(len(q.Repos))+")")
		for _, r := range q.Repos {
			args = append(args, r)
		}
	}
	if !q.Since.IsZero() {
		where = append(where, created+" >= ?")
		args = append(args, q.Since.UnixMilli())
	}
	if !q.Until.IsZero() {
		where = append(where, created+" < ?")
		args = append(args, q.Until.UnixMilli())
	}
	if q.Workflow != "" {
		where = append(where, "workflow = ? COLLATE NOCASE")
		args = append(args, q.Workflow)
	}
	if len(q.Events) > 0 {
		where = append(where, "event IN ("+placeholders(len(q.Events))+")")
		for _, e := range q.Events {
			args = append(args, e)
		}
	}
	sel := "SELECT repo, body FROM ci_runs"
	if len(where) > 0 {
		sel += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := b.read().Query(sel+" ORDER BY "+created+", repo, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryRun
	for rows.Next() {
		var repo, body string
		if err := rows.Scan(&repo, &body); err != nil {
			return nil, err
		}
		h := HistoryRun{Repo: repo}
		if err := json.Unmarshal([]byte(body), &h.Run); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, b.attach(out, q)
}

// attach adds the jobs and the attempts to the runs.
func (b *Book) attach(runs []HistoryRun, q HistoryQuery) error {
	if len(runs) == 0 {
		return nil
	}
	at := map[string]int{}
	for i, r := range runs {
		at[r.Repo+"\x00"+r.Run.ID] = i
	}
	repos := map[string]bool{}
	for _, r := range runs {
		repos[r.Repo] = true
	}
	cols := "repo, run, attempt, id, name, status, conclusion, created, started, completed, runner, labels"
	if q.WithJobs {
		cols += ", steps_json"
	} else {
		cols += ", ''"
	}
	for repo := range repos {
		rows, err := b.read().Query("SELECT "+cols+" FROM ci_jobs WHERE repo = ? ORDER BY run, attempt, started, id", repo)
		if err != nil {
			return err
		}
		for rows.Next() {
			var run, labels, steps string
			var created, started, completed int64
			j := checks.CIJob{}
			var rr string
			if err := rows.Scan(&rr, &run, &j.Attempt, &j.ID, &j.Name, &j.Status, &j.Conclusion, &created, &started, &completed, &j.RunnerName, &labels, &steps); err != nil {
				rows.Close()
				return err
			}
			i, ok := at[repo+"\x00"+run]
			if !ok {
				continue
			}
			j.CreatedAt, j.StartedAt, j.CompletedAt = isoMillis(created), isoMillis(started), isoMillis(completed)
			_ = json.Unmarshal([]byte(labels), &j.Labels)
			if steps != "" {
				_ = json.Unmarshal([]byte(steps), &j.Steps)
			}
			runs[i].addJob(j, q.WithJobs)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	for i := range runs {
		runs[i].finishAttempts()
	}
	return nil
}

func (h *HistoryRun) addJob(j checks.CIJob, keep bool) {
	h.JobsKnown = true
	if keep {
		h.Jobs = append(h.Jobs, j)
	}
	n := slices.IndexFunc(h.Attempts, func(a AttemptSummary) bool { return a.Attempt == j.Attempt })
	if n < 0 {
		h.Attempts = append(h.Attempts, AttemptSummary{Attempt: j.Attempt})
		n = len(h.Attempts) - 1
	}
	a := &h.Attempts[n]
	a.Minutes += JobMinutes(j)
	a.Conclusion = worse(a.Conclusion, j.Conclusion)
}

// finishAttempts gives a run without jobs one attempt from the run itself.
func (h *HistoryRun) finishAttempts() {
	if len(h.Attempts) == 0 {
		h.Attempts = []AttemptSummary{{Attempt: max(h.Run.Attempt, 1), Conclusion: h.Run.Conclusion, Minutes: h.Minutes()}}
		return
	}
	slices.SortFunc(h.Attempts, func(a, b AttemptSummary) int { return a.Attempt - b.Attempt })
}

// worse gives the conclusion that counts more for an attempt: failure, then cancelled, then the others.
func worse(a, b string) string {
	rank := func(c string) int {
		switch c {
		case "failure", "timed_out", "startup_failure":
			return 3
		case "cancelled":
			return 2
		case "success":
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func isoMillis(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
