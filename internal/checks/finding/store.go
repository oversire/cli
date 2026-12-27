package finding

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

const (
	fixedKeep = 90 * 24 * time.Hour
	// backAfter is the time after the end of the fix run. Evidence from a later run opens the finding again.
	backAfter = 24 * time.Hour
	// fixWait is the time that a finding with no known end of the fix stays in progress.
	fixWait      = 14 * 24 * time.Hour
	defaultLimit = 100
	maxLimit     = 500
)

var (
	ErrNotFound = errors.New("finding: not found")
	ErrBadState = errors.New("finding: bad state change")
	ErrBadAI    = errors.New("finding: bad AI write")
)

// refusal is a refused change with the text for the caller.
type refusal struct {
	kind error
	text string
}

func (e refusal) Error() string        { return e.text }
func (e refusal) Is(target error) bool { return target == e.kind }

func badState(text string) error { return refusal{ErrBadState, text} }
func badAI(text string) error    { return refusal{ErrBadAI, text} }

var weekPattern = regexp.MustCompile(`^[0-9]{4}-W[0-9]{2}$`)

// RunEnds gives the end time of a runbook run. ok is false when the run is not known or did not end.
type RunEnds interface {
	RunEnd(id string) (end time.Time, ok bool)
}

// Query picks findings. Empty fields match all.
type Query struct {
	Repos  []string
	Orgs   []string
	States []checks.VerifyFindingState
	Limit  int
	// After is the Next of the last page.
	After string
}

// Store keeps the findings in core.db (finding_*).
type Store struct {
	// RunEnds gives the end of the fix run of a finding in progress. nil: the end is never known.
	RunEnds RunEnds

	db  *store.DB
	now func() time.Time
}

const schema = `
	CREATE TABLE finding_findings (id TEXT PRIMARY KEY, key TEXT NOT NULL UNIQUE, detector TEXT NOT NULL, repo TEXT NOT NULL,
		subject TEXT NOT NULL, state TEXT NOT NULL, changed INTEGER NOT NULL, body TEXT NOT NULL);
	CREATE INDEX finding_findings_detector ON finding_findings(detector, repo, state);
	CREATE TABLE finding_meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
	CREATE TABLE finding_notes (week TEXT PRIMARY KEY, text TEXT NOT NULL, at INTEGER NOT NULL, model TEXT NOT NULL,
		since INTEGER, until INTEGER);`

// MoveState makes the tables of the findings in db and copies the old findings.db of the folder data one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	if err := db.Migrate(ctx, "checks.finding", []store.Step{{Name: "tables", SQL: schema}}); err != nil {
		return err
	}
	return db.ImportOnce(ctx, data, "findings.db", func(tx *store.Tx) error {
		for _, table := range []string{"findings", "meta", "notes"} {
			if err := tx.CopyTable("finding_"+table, table); err != nil {
				return err
			}
		}
		return nil
	})
}

// NewStore gives the store on db. MoveState made its tables.
func NewStore(db *store.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

// FindingID is the id of the finding for a key. The same key always gives the same id.
func FindingID(detector, repo, subject string) string {
	sum := sha256.Sum256([]byte(Key(detector, repo, subject)))
	return "vf_" + hex.EncodeToString(sum[:8])
}

type row interface{ Scan(dest ...any) error }

func scan(r row) (checks.VerifyFinding, error) {
	var body string
	if err := r.Scan(&body); err != nil {
		return checks.VerifyFinding{}, err
	}
	var f checks.VerifyFinding
	return f, json.Unmarshal([]byte(body), &f)
}

// querier is the read pool or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// execer is the store or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) read() *sql.DB { return s.db.Read(context.Background()) }

func get(q querier, id string) (checks.VerifyFinding, bool, error) {
	f, err := scan(q.QueryRowContext(context.Background(), "SELECT body FROM finding_findings WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return checks.VerifyFinding{}, false, nil
	}
	return f, err == nil, err
}

func put(q execer, f checks.VerifyFinding) error {
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	changed := f.OpenedAt
	if f.ChangedAt != nil {
		changed = *f.ChangedAt
	}
	_, err = q.ExecContext(context.Background(), `INSERT INTO finding_findings (id, key, detector, repo, subject, state, changed, body) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET state = excluded.state, changed = excluded.changed, body = excluded.body`,
		f.ID, Key(f.Detector, f.Repo, f.Subject), f.Detector, f.Repo, f.Subject, string(f.State), changed.UnixMilli(), string(body))
	return err
}

// Get gives one finding.
func (s *Store) Get(id string) (checks.VerifyFinding, bool, error) { return get(s.read(), id) }

// Upsert writes the finding of a candidate. A new key makes a `new` finding and opened is true. A `fixed` finding opens again.
// An `ignored` finding stays ignored until its `until` time. An `inProgress` finding opens again by the rule of back.
// The evidence of each finding is the newest. The AI fields stay, and the AI fix replaces the fix of the detector.
func (s *Store) Upsert(c Candidate) (f checks.VerifyFinding, opened bool, err error) {
	f, opened, _, err = s.upsert(c)
	return f, opened, err
}

// upsert is Upsert. reason tells why the finding opened again, or is empty.
func (s *Store) upsert(c Candidate) (f checks.VerifyFinding, opened bool, reason string, err error) {
	id, now := FindingID(c.Detector, c.Repo, c.Subject), s.now().UTC()
	old, ok, err := get(s.read(), id)
	if err != nil {
		return f, false, "", err
	}
	f = old
	if !ok {
		f = checks.VerifyFinding{ID: id, Repo: c.Repo, Detector: c.Detector, Subject: c.Subject, State: checks.FindingNew, OpenedAt: now, ChangedBy: checks.ByDetector}
	}
	f.Severity, f.Title, f.Evidence, f.Minutes30d, f.Rule, f.Workflow = c.Severity, c.Title, c.Evidence, c.Minutes30d, c.Rule, c.Workflow
	if f.AIAt == nil {
		f.Fix = c.Fix
	}
	f.LastSeen = &now
	if ok {
		switch {
		case f.State == checks.FindingFixed:
			reason = "The waste came back."
		case f.State == checks.FindingIgnored && f.Until != nil && !now.Before(*f.Until):
			reason = "The time to ignore the finding ended."
		case f.State == checks.FindingInProgress:
			reason = s.back(f, c, now)
		}
	}
	if reason != "" {
		f.State, f.ChangedAt, f.ChangedBy, f.Reason, f.Until = checks.FindingOpen, &now, checks.ByDetector, "", nil
	}
	return f, !ok, reason, put(s.db, f)
}

// back tells why a finding in progress opens again, or gives "". With a known end of the fix run, evidence from a run that
// started more than 24 h after the end opens it. Else it opens 14 days after the change to inProgress.
// The runbook run lives on the daemon that ran it. When that is not this daemon, the end is not known and the 14 days apply.
func (s *Store) back(f checks.VerifyFinding, c Candidate, now time.Time) string {
	if f.Run != "" && s.RunEnds != nil {
		if end, ok := s.RunEnds.RunEnd(f.Run); ok {
			for _, r := range c.Evidence.Runs {
				if r.At != nil && r.At.After(end.Add(backAfter)) {
					return "The waste came back after the fix."
				}
			}
			return ""
		}
	}
	since := f.OpenedAt
	if f.ChangedAt != nil {
		since = *f.ChangedAt
	}
	if !now.Before(since.Add(fixWait)) {
		return "The fix did not end in 14 days."
	}
	return ""
}

// Resolve marks the active findings of the detector in the repo as fixed, unless their subject is in seen.
func (s *Store) Resolve(detector, repo string, seen []string, at time.Time) ([]checks.VerifyFinding, error) {
	all, err := s.Active(detector, repo)
	if err != nil {
		return nil, err
	}
	var out []checks.VerifyFinding
	for _, f := range all {
		if slices.Contains(seen, f.Subject) {
			continue
		}
		at := at.UTC()
		f.State, f.ChangedAt, f.ChangedBy = checks.FindingFixed, &at, checks.ByDetector
		if err := put(s.db, f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// Active gives the new, open and in-progress findings of the detector in the repo.
func (s *Store) Active(detector, repo string) ([]checks.VerifyFinding, error) {
	return read(s.read(), "SELECT body FROM finding_findings WHERE detector = ? AND repo = ? AND state IN ('new', 'open', 'inProgress') ORDER BY id", detector, repo)
}

// ActiveCount gives the number of new, open and in-progress findings of the repo. An error gives 0.
func (s *Store) ActiveCount(repo string) int {
	var n int
	err := s.read().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM finding_findings WHERE repo = ? COLLATE NOCASE AND state IN ('new', 'open', 'inProgress')", repo).Scan(&n)
	if err != nil {
		return 0
	}
	return n
}

// ActiveRepos gives the repos that have an active finding of the detector.
func (s *Store) ActiveRepos(detector string) ([]string, error) {
	rows, err := s.read().QueryContext(context.Background(), "SELECT DISTINCT repo FROM finding_findings WHERE detector = ? AND state IN ('new', 'open', 'inProgress') ORDER BY repo", detector)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func read(q querier, query string, args ...any) ([]checks.VerifyFinding, error) {
	rows, err := q.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checks.VerifyFinding
	for rows.Next() {
		f, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (q Query) matches(f checks.VerifyFinding) bool {
	if len(q.Repos) > 0 && !slices.ContainsFunc(q.Repos, func(r string) bool { return strings.EqualFold(r, f.Repo) }) {
		return false
	}
	if len(q.Orgs) > 0 && !slices.ContainsFunc(q.Orgs, func(o string) bool { return strings.HasPrefix(strings.ToLower(f.Repo), strings.ToLower(o)+"/") }) {
		return false
	}
	return true
}

func rank(s checks.VerifySeverity) int {
	switch s {
	case checks.SeverityHigh:
		return 0
	case checks.SeverityMedium:
		return 1
	}
	return 2
}

// List gives a page of the findings that match q: high severity first, then the most minutes. Counts cover all states of the
// findings that match the repos and orgs of q.
func (s *Store) List(q Query) (checks.VerifyFindingsPage, error) {
	all, err := read(s.read(), "SELECT body FROM finding_findings ORDER BY id")
	if err != nil {
		return checks.VerifyFindingsPage{}, err
	}
	page := checks.VerifyFindingsPage{Findings: []checks.VerifyFinding{}, Counts: map[checks.VerifyFindingState]int{}}
	var hits []checks.VerifyFinding
	for _, f := range all {
		if !q.matches(f) {
			continue
		}
		page.Counts[f.State]++
		if len(q.States) == 0 || slices.Contains(q.States, f.State) {
			hits = append(hits, f)
		}
	}
	slices.SortStableFunc(hits, func(a, b checks.VerifyFinding) int {
		return cmp.Or(rank(a.Severity)-rank(b.Severity), cmp.Compare(b.Minutes30d, a.Minutes30d), b.OpenedAt.Compare(a.OpenedAt), strings.Compare(a.ID, b.ID))
	})
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	from, _ := strconv.Atoi(q.After)
	from = min(max(from, 0), len(hits))
	to := min(from+limit, len(hits))
	page.Findings = append(page.Findings, hits[from:to]...)
	if to < len(hits) {
		page.Next = strconv.Itoa(to)
	}
	page.LastRun = s.LastRun()
	return page, nil
}

// allows refuses a change of the state of f that by cannot make, or that needs a value that it does not have.
func allows(f checks.VerifyFinding, ch checks.VerifyFindingPatch, by string) error {
	switch ch.State {
	case checks.FindingNew, checks.FindingOpen:
	case checks.FindingInProgress:
		if ch.Item == "" && ch.Session == "" && f.Item == "" && f.Session == "" {
			return badState("Give an item or a session for a finding in progress.")
		}
	case checks.FindingFixed:
		if by != string(checks.ByDetector) {
			return badState("Only the detector sets a finding to fixed.")
		}
	case checks.FindingIgnored:
		if strings.TrimSpace(ch.Reason) == "" {
			return badState("Give a reason to ignore a finding.")
		}
	default:
		return badState(fmt.Sprintf("Unknown state %q.", ch.State))
	}
	return nil
}

// SetState changes the state of a finding. by is "human", "agent" or "detector". Only the detector sets `fixed`.
// `ignored` needs a reason. It stays until patch.Until, or for ever when Until is nil.
func (s *Store) SetState(id string, ch checks.VerifyFindingPatch, by string) (checks.VerifyFinding, error) {
	f, ok, err := get(s.read(), id)
	if err != nil {
		return f, err
	}
	if !ok {
		return f, ErrNotFound
	}
	if err := allows(f, ch, by); err != nil {
		return f, err
	}
	now := s.now().UTC()
	f.State, f.ChangedAt, f.ChangedBy = ch.State, &now, checks.FindingBy(by)
	f.Reason, f.Until = "", nil
	if ch.State == checks.FindingIgnored {
		f.Reason, f.Until = strings.TrimSpace(ch.Reason), ch.Until
	}
	if ch.Item != "" {
		f.Item = ch.Item
	}
	if ch.Run != "" {
		f.Run = ch.Run
	}
	if ch.Session != "" {
		f.Session = ch.Session
	}
	if ch.PR != "" {
		f.PR = ch.PR
	}
	return f, put(s.db, f)
}

func validAI(in checks.VerifyFindingsAI) error {
	if !weekPattern.MatchString(in.Week) {
		return badAI(fmt.Sprintf("The week %q is not an ISO week such as 2026-W50.", in.Week))
	}
	for _, a := range in.Findings {
		switch {
		case a.ID == "":
			return badAI("Each finding needs an id.")
		case a.Rank < 1:
			return badAI(fmt.Sprintf("The rank of %s is less than 1.", a.ID))
		case !a.Fix.Valid():
			return badAI(fmt.Sprintf("The fix %q of %s is not workOrder, item or mapChange.", a.Fix, a.ID))
		case a.FixShape != "" && !a.FixShape.Valid():
			return badAI(fmt.Sprintf("The fix shape %q of %s is not timeout, concurrency, cache, guard or other.", a.FixShape, a.ID))
		}
	}
	if in.Note != nil && strings.TrimSpace(in.Note.Text) == "" {
		return badAI("The note has no text.")
	}
	return nil
}

// putRanks writes the AI fields of each known finding that in names. named gives the place of each one in changed.
func putRanks(q *store.Tx, in checks.VerifyFindingsAI, at time.Time) (named map[string]int, changed []checks.VerifyFinding, err error) {
	named = map[string]int{}
	for _, a := range in.Findings {
		f, ok, err := get(q, a.ID)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		f.Rank, f.Why, f.Fix, f.FixShape, f.Diff, f.Steps, f.AIAt, f.AIModel = a.Rank, a.Why, a.Fix, a.FixShape, a.Diff, a.Steps, &at, in.Model
		if err := put(q, f); err != nil {
			return nil, nil, err
		}
		if i, ok := named[f.ID]; ok {
			changed[i] = f
			continue
		}
		named[f.ID] = len(changed)
		changed = append(changed, f)
	}
	return named, changed, nil
}

// dropRanks removes the rank of each active finding that is not in named, and gives those findings.
func dropRanks(q *store.Tx, named map[string]int) ([]checks.VerifyFinding, error) {
	all, err := read(q, "SELECT body FROM finding_findings WHERE state IN ('new', 'open', 'inProgress') ORDER BY id")
	if err != nil {
		return nil, err
	}
	var out []checks.VerifyFinding
	for _, f := range all {
		if _, ok := named[f.ID]; ok || f.Rank == 0 {
			continue
		}
		f.Rank = 0
		if err := put(q, f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// PutAI writes the result of the weekly AI job. It refuses all of in with ErrBadAI when one part is bad. It writes the AI fields
// of each finding that in names and keeps the state. It skips an unknown id. A new rank list removes the rank of the other
// active findings. A missing note keeps the old note. updated counts the named findings. changed holds all findings that
// changed.
func (s *Store) PutAI(in checks.VerifyFindingsAI) (updated int, changed []checks.VerifyFinding, err error) {
	if err := validAI(in); err != nil {
		return 0, nil, err
	}
	err = s.db.Tx(context.Background(), func(tx *store.Tx) error {
		at := in.At.UTC()
		named, ranked, err := putRanks(tx, in, at)
		if err != nil {
			return err
		}
		updated, changed = len(ranked), ranked
		if len(in.Findings) > 0 {
			dropped, err := dropRanks(tx, named)
			if err != nil {
				return err
			}
			changed = append(changed, dropped...)
		}
		if n := in.Note; n != nil {
			_, err = tx.ExecContext(tx.Context(), `INSERT INTO finding_notes (week, text, at, model, since, until) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(week) DO UPDATE SET text = excluded.text, at = excluded.at, model = excluded.model, since = excluded.since, until = excluded.until`,
				in.Week, n.Text, at.UnixMilli(), in.Model, n.Period.Since.UnixMilli(), n.Period.Until.UnixMilli())
		}
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	return updated, changed, nil
}

// Note gives the newest What changed note. ok is false when there is none.
func (s *Store) Note() (n checks.VerifyNote, ok bool, err error) {
	var at int64
	var since, until sql.NullInt64
	err = s.read().QueryRowContext(context.Background(), "SELECT week, text, at, model, since, until FROM finding_notes ORDER BY at DESC, week DESC LIMIT 1").
		Scan(&n.Week, &n.Text, &at, &n.Model, &since, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return n, false, nil
	}
	if err != nil {
		return n, false, err
	}
	n.At = time.UnixMilli(at).UTC()
	if since.Valid {
		t := time.UnixMilli(since.Int64).UTC()
		n.Since = &t
	}
	if until.Valid {
		t := time.UnixMilli(until.Int64).UTC()
		n.Until = &t
	}
	return n, true, nil
}

// Prune drops the fixed findings that are 90 days old.
func (s *Store) Prune(now time.Time) error {
	_, err := s.db.ExecContext(context.Background(), "DELETE FROM finding_findings WHERE state = 'fixed' AND changed < ?", now.Add(-fixedKeep).UnixMilli())
	return err
}

// SetLastRun notes the time of the last run of the detectors.
func (s *Store) SetLastRun(t time.Time) error {
	_, err := s.db.ExecContext(context.Background(), "INSERT INTO finding_meta (k, v) VALUES ('lastRun', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", t.UTC().Format(time.RFC3339))
	return err
}

// LastRun gives the time of the last run, or nil.
func (s *Store) LastRun() *time.Time {
	var v string
	if s.read().QueryRowContext(context.Background(), "SELECT v FROM finding_meta WHERE k = 'lastRun'").Scan(&v) != nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	return &t
}
