package verify

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/shellcmd"
)

// The repo settings live in the test map book (testmap.Book.Settings). The ledger answers which CI jobs a tree covers
// and keeps the commit statuses that the daemons posted.

const statusesSchema = `CREATE TABLE IF NOT EXISTS statuses (repo TEXT NOT NULL, sha TEXT NOT NULL, job TEXT NOT NULL, body TEXT NOT NULL,
	at INTEGER NOT NULL, PRIMARY KEY (repo, sha, job));`

// coverEntry is one command of a job cover: [<path>:]<command line>.
type coverEntry struct{ path, command string }

func parseCover(e string) coverEntry {
	e = strings.TrimSpace(e)
	colon, space := strings.Index(e, ":"), strings.IndexAny(e, " \t")
	var out coverEntry
	if colon > 0 && (space < 0 || colon < space) {
		out.path, e = cleanPath(e[:colon]), e[colon+1:]
	}
	out.command = normCommand(e)
	return out
}

func cleanPath(p string) string {
	p = path.Clean(strings.Trim(p, "/"))
	if p == "." {
		return ""
	}
	return p
}

// normCommand gives the words of a command line joined with shellcmd.Quote, as the broker stores them.
func normCommand(s string) string {
	cmds, ok := shellcmd.Split(s)
	if !ok || len(cmds) != 1 {
		return strings.TrimSpace(s)
	}
	q := make([]string, len(cmds[0]))
	for i, w := range cmds[0] {
		q[i] = shellcmd.Quote(w.Text)
	}
	return strings.Join(q, " ")
}

func (c coverEntry) matches(r checks.VerifyRun) bool {
	return cleanPath(r.Path) == c.path && normCommand(r.Command) == c.command
}

// fullPasses gives the passed full runs of repo on tree, newest first.
func (l *Ledger) fullPasses(ctx context.Context, repo, tree string) ([]checks.VerifyRun, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT body FROM runs WHERE repo = ? AND state = ? AND json_extract(body, '$.tree') = ?
		ORDER BY ended DESC, id DESC`, repo, string(checks.VerifyPassed), tree)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checks.VerifyRun
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var r checks.VerifyRun
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			return nil, err
		}
		if r.Full {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// Covered gives the jobs of s that passed full runs of repo on tree cover, by job name (checks.VerifyJobCover.Name),
// and the names of the other jobs. A job is covered when each of its commands has a pass with the same path and command line.
// A job with no command needs one full pass.
func (l *Ledger) Covered(ctx context.Context, repo, tree string, s checks.VerifyRepoSettings) (covered map[string][]checks.VerifyRun, missing []string, err error) {
	passes, err := l.fullPasses(ctx, repo, tree)
	if err != nil {
		return nil, nil, err
	}
	covered = map[string][]checks.VerifyRun{}
	for _, j := range s.Jobs {
		runs, ok := cover(j, passes)
		if ok {
			covered[j.Name()] = runs
		} else {
			missing = append(missing, j.Name())
		}
	}
	return covered, missing, nil
}

// cover gives the newest pass for each command of j. ok is false when a command has no pass.
func cover(j checks.VerifyJobCover, passes []checks.VerifyRun) (runs []checks.VerifyRun, ok bool) {
	if len(j.Commands) == 0 {
		if len(passes) == 0 {
			return nil, false
		}
		return passes[:1], true
	}
	for _, c := range j.Commands {
		e := parseCover(c)
		found := false
		for _, r := range passes {
			if e.matches(r) {
				runs, found = append(runs, r), true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return runs, true
}

// PushCheck is the answer to the pre-push hook. With no job, the tree needs one full pass.
func (l *Ledger) PushCheck(ctx context.Context, tree string, s checks.VerifyRepoSettings) (checks.VerifyPushCheckAnswer, error) {
	a := checks.VerifyPushCheckAnswer{Mode: s.PushCheck}
	jobs := s
	if len(s.Jobs) == 0 {
		jobs.Jobs = []checks.VerifyJobCover{{}}
	}
	covered, missing, err := l.Covered(ctx, s.Repo, tree, jobs)
	if err != nil {
		return a, err
	}
	seen := map[string]bool{}
	for _, runs := range covered {
		for _, r := range runs {
			if !seen[r.ID] {
				seen[r.ID] = true
				a.Runs = append(a.Runs, r.ID)
			}
		}
	}
	a.Covered = len(missing) == 0
	if len(s.Jobs) > 0 {
		a.Missing = missing
	}
	return a, nil
}

// AddStatus keeps one record for each repo, commit and job. added is false when the record is there.
func (l *Ledger) AddStatus(ctx context.Context, s checks.VerifyStatus) (added bool, err error) {
	body, err := json.Marshal(s)
	if err != nil {
		return false, err
	}
	res, err := l.db.ExecContext(ctx, `INSERT OR IGNORE INTO statuses (repo, sha, job, body, at) VALUES (?, ?, ?, ?, ?)`,
		s.Repo, s.SHA, s.Job, string(body), s.At.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Statuses gives the records of a commit, by job.
func (l *Ledger) Statuses(ctx context.Context, repo, sha string) ([]checks.VerifyStatus, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT body FROM statuses WHERE repo = ? AND sha = ? ORDER BY job`, repo, sha)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []checks.VerifyStatus{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var s checks.VerifyStatus
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (l *Ledger) pruneStatuses(ctx context.Context, before time.Time) error {
	_, err := l.db.ExecContext(ctx, `DELETE FROM statuses WHERE at < ?`, before.UnixMilli())
	return err
}
