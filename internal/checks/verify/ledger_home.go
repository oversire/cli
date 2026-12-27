package verify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
)

// The largest page and placement that TakeHome reads.
const (
	maxPage      = 32 << 20
	maxPlacement = 1 << 20
)

// beatTimeout is how long a queued or running run can stay without a heartbeat.
const beatTimeout = 2 * time.Minute

func rank(s checks.VerifyRunState) int {
	switch s {
	case checks.VerifyQueued:
		return 0
	case checks.VerifyRunning:
		return 1
	}
	return 2
}

// queueRun adds the queued run of a claim.
func queueRun(ctx context.Context, tx *store.Tx, c checks.VerifyClaim, now time.Time) (checks.VerifyRun, error) {
	run := checks.VerifyRun{ID: newID("vr_"), Key: c.Key, Repo: c.Repo, Tree: c.Tree, Full: c.Full, Machine: c.Machine, Requester: c.Machine,
		State: checks.VerifyQueued, QueuedAt: now}
	body, err := json.Marshal(run)
	if err != nil {
		return run, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO verify_runs (id, key, repo, state, queued, ended, body, synced, heartbeat, claimed) VALUES (?, ?, ?, ?, ?, NULL, ?, 1, ?, ?)`,
		run.ID, run.Key, run.Repo, string(run.State), now.UnixMilli(), string(body), now.UnixMilli(), c.Machine)
	return run, err
}

// first gives the run of the first row of query. nil: there is no row.
func (l *Ledger) first(ctx context.Context, tx *store.Tx, query string, args ...any) (*checks.VerifyRun, error) {
	var body string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := l.decode(ctx, tx, body)
	return &r, err
}

// Claim answers a request for a key. It runs in one transaction on the home ledger.
// A passed run gives cached, a live run gives running, else it adds a queued run for c.Machine.
func (l *Ledger) Claim(ctx context.Context, c checks.VerifyClaim, now time.Time) (checks.VerifyClaimAnswer, error) {
	var out checks.VerifyClaimAnswer
	if err := l.db.Tx(ctx, func(tx *store.Tx) (err error) {
		out, err = l.claim(ctx, tx, c, now)
		return err
	}); err != nil {
		return checks.VerifyClaimAnswer{}, err
	}
	if out.State != checks.VerifyClaimClaimed {
		return out, nil
	}
	l.poke()
	l.report(ctx, "", *out.Run)
	pl, err := l.Placement(ctx)
	if err != nil {
		pl = DefaultPlacement()
	}
	out.Placement = &pl
	return out, nil
}

// claim is Claim in its transaction.
func (l *Ledger) claim(ctx context.Context, tx *store.Tx, c checks.VerifyClaim, now time.Time) (checks.VerifyClaimAnswer, error) {
	answer := func(run, kind string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO verify_answers (run, answer, at, machine) VALUES (?, ?, ?, ?)`, run, kind, now.UnixMilli(), c.Machine)
		return err
	}
	// reuse records kind for the run that query finds, and gives that run. nil: there is none.
	reuse := func(kind checks.VerifyAnswer, query string, args ...any) (*checks.VerifyRun, error) {
		r, err := l.first(ctx, tx, query, args...)
		if err != nil || r == nil {
			return nil, err
		}
		if err := answer(r.ID, string(kind)); err != nil {
			return nil, err
		}
		return l.first(ctx, tx, `SELECT body FROM verify_runs WHERE id = ?`, r.ID)
	}
	if !c.Fresh {
		r, err := reuse(checks.VerifyCached, `SELECT body FROM verify_runs WHERE key = ? AND state = ? ORDER BY ended DESC, id DESC LIMIT 1`, c.Key, string(checks.VerifyPassed))
		if err != nil {
			return checks.VerifyClaimAnswer{}, err
		}
		if r != nil {
			return checks.VerifyClaimAnswer{State: checks.VerifyClaimCached, Run: r}, nil
		}
	}
	r, err := reuse(checks.VerifyShared, `SELECT body FROM verify_runs WHERE key = ? AND state IN (?, ?) AND heartbeat >= ? ORDER BY queued DESC, id DESC LIMIT 1`,
		c.Key, string(checks.VerifyQueued), string(checks.VerifyRunning), now.Add(-beatTimeout).UnixMilli())
	if err != nil {
		return checks.VerifyClaimAnswer{}, err
	}
	if r != nil {
		return checks.VerifyClaimAnswer{State: checks.VerifyClaimRunning, Run: r}, nil
	}
	run, err := queueRun(ctx, tx, c, now)
	if err != nil {
		return checks.VerifyClaimAnswer{}, err
	}
	if err := answer(run.ID, string(checks.VerifyRan)); err != nil {
		return checks.VerifyClaimAnswer{}, err
	}
	run.Answers = &checks.VerifyAnswers{Ran: 1}
	return checks.VerifyClaimAnswer{State: checks.VerifyClaimClaimed, Run: &run}, nil
}

// Merge adds a run or updates it by id. A later state wins: queued, running, then a done state. A done run never changes.
// A record of a run that is not over also gives a heartbeat.
func (l *Ledger) Merge(ctx context.Context, r checks.VerifyRun) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var was string
	written, changes := false, true
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		var old string
		err := tx.QueryRowContext(ctx, `SELECT state, body FROM verify_runs WHERE id = ?`, r.ID).Scan(&old, &was)
		var had struct{ Machine, EnvFault string }
		_ = json.Unmarshal([]byte(was), &had) // no row: the zero value
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `INSERT INTO verify_runs (id, key, repo, state, queued, ended, body, synced, heartbeat, claimed) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
				r.ID, r.Key, r.Repo, string(r.State), r.QueuedAt.UnixMilli(), ms(r.EndedAt), string(body), l.beat(r), r.Requester)
		case err != nil:
			return err
		case checks.VerifyRunState(old).Done():
			return nil
		case rank(r.State) < rank(checks.VerifyRunState(old)),
			// The requester can send the start of a run after the target gave it back.
			r.State == checks.VerifyRunning && had.EnvFault != "" && r.Machine == had.Machine:
			changes = false
			_, err = tx.ExecContext(ctx, `UPDATE verify_runs SET heartbeat = ? WHERE id = ?`, l.beat(r), r.ID)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE verify_runs SET state = ?, ended = ?, body = ?, synced = 1, heartbeat = ? WHERE id = ?`,
				string(r.State), ms(r.EndedAt), string(body), l.beat(r), r.ID)
		}
		written = err == nil
		return err
	})
	if err != nil || !written {
		return err
	}
	l.poke()
	if changes {
		l.report(ctx, was, r)
	}
	return nil
}

// Owners gives the machine of a run and the machine that claimed it. found is false for an unknown run.
func (l *Ledger) Owners(ctx context.Context, id string) (machine, claimed string, found bool, err error) {
	var body string
	err = l.db.Read(ctx).QueryRowContext(ctx, `SELECT body, claimed FROM verify_runs WHERE id = ?`, id).Scan(&body, &claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	var r struct {
		Machine string `json:"machine"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return "", "", false, err
	}
	return r.Machine, claimed, true, nil
}

// Beat refreshes the heartbeat of a run that is not over.
func (l *Ledger) Beat(ctx context.Context, id string) error {
	_, err := l.db.ExecContext(ctx, `UPDATE verify_runs SET heartbeat = ? WHERE id = ? AND state IN (?, ?)`,
		l.now().UnixMilli(), id, string(checks.VerifyQueued), string(checks.VerifyRunning))
	return err
}

// Expire sets each queued or running run with no heartbeat for two minutes to error. It gives the number of runs.
func (l *Ledger) Expire(ctx context.Context, now time.Time) (int, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT body FROM verify_runs WHERE state IN (?, ?) AND heartbeat < ?`,
		string(checks.VerifyQueued), string(checks.VerifyRunning), now.Add(-beatTimeout).UnixMilli())
	if err != nil {
		return 0, err
	}
	var bodies []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return 0, err
		}
		bodies = append(bodies, b)
	}
	rows.Close()
	for _, b := range bodies {
		var r checks.VerifyRun
		if err := json.Unmarshal([]byte(b), &r); err != nil {
			return 0, err
		}
		r.State, r.Reason, r.EndedAt, r.Waiters = checks.VerifyError, fmt.Sprintf("No answer from %s.", r.Machine), &now, 0
		body, err := json.Marshal(r)
		if err != nil {
			return 0, err
		}
		if _, err := l.db.ExecContext(ctx, `UPDATE verify_runs SET state = ?, ended = ?, body = ?, heartbeat = 0 WHERE id = ?`,
			string(r.State), now.UnixMilli(), string(body), r.ID); err != nil {
			return 0, err
		}
		l.report(ctx, b, r)
	}
	if len(bodies) > 0 {
		l.poke()
	}
	return len(bodies), nil
}

// Pending gives the runs that the home does not have yet, oldest first.
func (l *Ledger) Pending(ctx context.Context, limit int) ([]checks.VerifyRun, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT body FROM verify_runs WHERE synced = 0 ORDER BY queued, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	var bodies []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return nil, err
		}
		bodies = append(bodies, b)
	}
	rows.Close()
	out := make([]checks.VerifyRun, 0, len(bodies))
	for _, b := range bodies {
		r, err := l.decode(ctx, l.db.Read(ctx), b)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// MarkSynced marks runs as known to the home. A run that changed its state since the send stays pending.
func (l *Ledger) MarkSynced(ctx context.Context, runs ...checks.VerifyRun) error {
	for _, r := range runs {
		if _, err := l.db.ExecContext(ctx, `UPDATE verify_runs SET synced = 1 WHERE id = ? AND state = ?`, r.ID, string(r.State)); err != nil {
			return err
		}
	}
	return nil
}

// PassDurations gives the run times in ms of the newest passed runs of a repo and tool, newest first.
func (l *Ledger) PassDurations(ctx context.Context, repo, tool string, limit int) ([]int64, error) {
	return l.passDurations(ctx, `json_extract(body, '$.tool') = ?`, repo, tool, limit)
}

// passDurations reads the durations of the passed runs of a repo that match one body field.
func (l *Ledger) passDurations(ctx context.Context, field, repo, value string, limit int) ([]int64, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT json_extract(body, '$.durationMs') FROM verify_runs
		WHERE repo = ? AND state = ? AND `+field+` ORDER BY ended DESC, id DESC LIMIT ?`,
		repo, string(checks.VerifyPassed), value, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var d sql.NullInt64
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d.Int64)
	}
	return out, rows.Err()
}

// PassDurationsFor gives the run times in ms of the newest passed runs of a repo with this command text, newest first.
func (l *Ledger) PassDurationsFor(ctx context.Context, repo, command string, limit int) ([]int64, error) {
	return l.passDurations(ctx, `json_extract(body, '$.command') = ?`, repo, command, limit)
}

// median gives the middle value of d, or 0 for an empty list.
func median(d []int64) int64 {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2]
}

// takeTimeout is the limit of one read of the old home.
const takeTimeout = 30 * time.Second

// TakeHome copies the runs and the placement of the old home to this ledger (group.HomeTaker).
// It reads the pages of the old home and merges them. offline is true when the old home gives no usable answer; the move then goes on.
func (l *Ledger) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	after := ""
	for {
		q := url.Values{"limit": {fmt.Sprint(MaxLimit)}}
		if after != "" {
			q.Set("after", after)
		}
		data, err := l.read(ctx, base+"/v1/verify/ledger/runs?"+q.Encode(), token)
		if errors.Is(err, app.ErrDown) && errors.Is(ctx.Err(), context.Canceled) {
			return records, false, ctx.Err()
		}
		var page checks.VerifyRunsPage
		usable := err == nil || errors.Is(err, app.ErrBadAnswer) // a cut page can hold the whole value
		if !usable || json.NewDecoder(bytes.NewReader(data[:min(len(data), maxPage)])).Decode(&page) != nil {
			return records, true, nil // also at the time limit of a recovery
		}
		for _, r := range page.Runs {
			if err := l.Merge(ctx, r); err != nil {
				return records, false, err
			}
			records++
		}
		if page.Next == "" {
			if l.takePlacement(ctx, base, token) {
				records++
			}
			return records, false, nil
		}
		after = page.Next
	}
}

// read gets one answer of the old home, as it came (see Peers).
func (l *Ledger) read(ctx context.Context, rawURL, token string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, takeTimeout)
	defer cancel()
	var data []byte
	err := l.Peers.Do(ctx, "GET", rawURL, token, nil, &data)
	return data, err
}

// takePlacement copies the placement of the old home. An old home with no such route, or no answer, keeps the local value.
func (l *Ledger) takePlacement(ctx context.Context, base, token string) bool {
	data, err := l.read(ctx, base+"/v1/verify/placement", token)
	var p checks.VerifyPlacement
	if err != nil || app.Decode(data[:min(len(data), maxPlacement)], &p) != nil || p.Place == "" {
		return false
	}
	at := l.now()
	if p.UpdatedAt != nil {
		at = *p.UpdatedAt
	}
	_, err = l.SetPlacement(ctx, p, p.UpdatedBy, at)
	return err == nil
}
