package finding

import (
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
	_ "modernc.org/sqlite"
)

const (
	fixedKeep    = 90 * 24 * time.Hour
	defaultLimit = 100
	maxLimit     = 500
)

var (
	ErrNotFound = errors.New("finding: not found")
	ErrBadState = errors.New("finding: bad state change")
)

// badState is a refused state change with the text for the caller.
type badState string

func (e badState) Error() string        { return string(e) }
func (e badState) Is(target error) bool { return target == ErrBadState }

// Query picks findings. Empty fields match all.
type Query struct {
	Repos  []string
	Orgs   []string
	States []wire.VerifyFindingState
	Limit  int
	// After is the Next of the last page.
	After string
}

// Store keeps the findings in <data>/findings.db.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// OpenStore opens or makes the store at path.
func OpenStore(path string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS findings (id TEXT PRIMARY KEY, key TEXT NOT NULL UNIQUE, detector TEXT NOT NULL, repo TEXT NOT NULL,
			subject TEXT NOT NULL, state TEXT NOT NULL, changed INTEGER NOT NULL, body TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS findings_detector ON findings(detector, repo, state);
		CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("finding: open %s: %w", path, err)
	}
	return &Store{db: db, now: now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// FindingID is the id of the finding for a key. The same key always gives the same id.
func FindingID(detector, repo, subject string) string {
	sum := sha256.Sum256([]byte(Key(detector, repo, subject)))
	return "vf_" + hex.EncodeToString(sum[:8])
}

func active(st wire.VerifyFindingState) bool {
	return st == wire.FindingNew || st == wire.FindingOpen || st == wire.FindingInProgress
}

type row interface{ Scan(dest ...any) error }

func scan(r row) (wire.VerifyFinding, error) {
	var body string
	if err := r.Scan(&body); err != nil {
		return wire.VerifyFinding{}, err
	}
	var f wire.VerifyFinding
	return f, json.Unmarshal([]byte(body), &f)
}

type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

func get(q querier, id string) (wire.VerifyFinding, bool, error) {
	f, err := scan(q.QueryRow("SELECT body FROM findings WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return wire.VerifyFinding{}, false, nil
	}
	return f, err == nil, err
}

func put(q querier, f wire.VerifyFinding) error {
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	changed := f.OpenedAt
	if f.ChangedAt != nil {
		changed = *f.ChangedAt
	}
	_, err = q.Exec(`INSERT INTO findings (id, key, detector, repo, subject, state, changed, body) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET state = excluded.state, changed = excluded.changed, body = excluded.body`,
		f.ID, Key(f.Detector, f.Repo, f.Subject), f.Detector, f.Repo, f.Subject, string(f.State), changed.UnixMilli(), string(body))
	return err
}

// Get gives one finding.
func (s *Store) Get(id string) (wire.VerifyFinding, bool, error) { return get(s.db, id) }

// Upsert writes the finding of a candidate. A new key makes a `new` finding and opened is true. A `fixed` finding opens again.
// An `ignored` finding stays ignored until its `until` time. The evidence of each finding is the newest.
func (s *Store) Upsert(c Candidate) (f wire.VerifyFinding, opened bool, err error) {
	id, now := FindingID(c.Detector, c.Repo, c.Subject), s.now().UTC()
	old, ok, err := get(s.db, id)
	if err != nil {
		return f, false, err
	}
	f = old
	if !ok {
		f = wire.VerifyFinding{ID: id, Repo: c.Repo, Detector: c.Detector, Subject: c.Subject, State: wire.FindingNew, OpenedAt: now, ChangedBy: wire.ByDetector}
	}
	f.Severity, f.Title, f.Evidence, f.Minutes30d, f.Fix, f.Rule, f.Workflow = c.Severity, c.Title, c.Evidence, c.Minutes30d, c.Fix, c.Rule, c.Workflow
	f.LastSeen = &now
	switch {
	case ok && f.State == wire.FindingFixed, ok && f.State == wire.FindingIgnored && f.Until != nil && !now.Before(*f.Until):
		f.State, f.ChangedAt, f.ChangedBy, f.Reason, f.Until = wire.FindingOpen, &now, wire.ByDetector, "", nil
	}
	return f, !ok, put(s.db, f)
}

// Resolve marks the active findings of the detector in the repo as fixed, unless their subject is in seen.
func (s *Store) Resolve(detector, repo string, seen []string, at time.Time) ([]wire.VerifyFinding, error) {
	all, err := s.Active(detector, repo)
	if err != nil {
		return nil, err
	}
	var out []wire.VerifyFinding
	for _, f := range all {
		if slices.Contains(seen, f.Subject) {
			continue
		}
		at := at.UTC()
		f.State, f.ChangedAt, f.ChangedBy = wire.FindingFixed, &at, wire.ByDetector
		if err := put(s.db, f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// Active gives the new, open and in-progress findings of the detector in the repo.
func (s *Store) Active(detector, repo string) ([]wire.VerifyFinding, error) {
	return s.read("SELECT body FROM findings WHERE detector = ? AND repo = ? AND state IN ('new', 'open', 'inProgress') ORDER BY id", detector, repo)
}

// ActiveCount gives the number of new, open and in-progress findings of the repo. An error gives 0.
func (s *Store) ActiveCount(repo string) int {
	var n int
	s.db.QueryRow("SELECT COUNT(*) FROM findings WHERE repo = ? COLLATE NOCASE AND state IN ('new', 'open', 'inProgress')", repo).Scan(&n)
	return n
}

// ActiveRepos gives the repos that have an active finding of the detector.
func (s *Store) ActiveRepos(detector string) ([]string, error) {
	rows, err := s.db.Query("SELECT DISTINCT repo FROM findings WHERE detector = ? AND state IN ('new', 'open', 'inProgress') ORDER BY repo", detector)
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

func (s *Store) read(query string, args ...any) ([]wire.VerifyFinding, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wire.VerifyFinding
	for rows.Next() {
		f, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (q Query) matches(f wire.VerifyFinding) bool {
	if len(q.Repos) > 0 && !slices.ContainsFunc(q.Repos, func(r string) bool { return strings.EqualFold(r, f.Repo) }) {
		return false
	}
	if len(q.Orgs) > 0 && !slices.ContainsFunc(q.Orgs, func(o string) bool { return strings.HasPrefix(strings.ToLower(f.Repo), strings.ToLower(o)+"/") }) {
		return false
	}
	return true
}

func rank(s wire.VerifySeverity) int {
	switch s {
	case wire.SeverityHigh:
		return 0
	case wire.SeverityMedium:
		return 1
	}
	return 2
}

// List gives a page of the findings that match q: high severity first, then the most minutes. Counts cover all states of the
// findings that match the repos and orgs of q.
func (s *Store) List(q Query) (wire.VerifyFindingsPage, error) {
	all, err := s.read("SELECT body FROM findings ORDER BY id")
	if err != nil {
		return wire.VerifyFindingsPage{}, err
	}
	page := wire.VerifyFindingsPage{Findings: []wire.VerifyFinding{}, Counts: map[wire.VerifyFindingState]int{}}
	var hits []wire.VerifyFinding
	for _, f := range all {
		if !q.matches(f) {
			continue
		}
		page.Counts[f.State]++
		if len(q.States) == 0 || slices.Contains(q.States, f.State) {
			hits = append(hits, f)
		}
	}
	slices.SortStableFunc(hits, func(a, b wire.VerifyFinding) int {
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

// SetState changes the state of a finding. by is "human", "agent" or "detector". Only the detector sets `fixed`.
// `ignored` needs a reason. It stays until patch.Until, or for ever when Until is nil.
func (s *Store) SetState(id string, ch wire.VerifyFindingPatch, by string) (wire.VerifyFinding, error) {
	f, ok, err := get(s.db, id)
	if err != nil {
		return f, err
	}
	if !ok {
		return f, ErrNotFound
	}
	switch ch.State {
	case wire.FindingNew, wire.FindingOpen, wire.FindingInProgress:
	case wire.FindingFixed:
		if by != string(wire.ByDetector) {
			return f, badState("Only the detector sets a finding to fixed.")
		}
	case wire.FindingIgnored:
		if strings.TrimSpace(ch.Reason) == "" {
			return f, badState("Give a reason to ignore a finding.")
		}
	default:
		return f, badState(fmt.Sprintf("Unknown state %q.", ch.State))
	}
	now := s.now().UTC()
	f.State, f.ChangedAt, f.ChangedBy = ch.State, &now, wire.FindingBy(by)
	f.Reason, f.Until = "", nil
	if ch.State == wire.FindingIgnored {
		f.Reason, f.Until = strings.TrimSpace(ch.Reason), ch.Until
	}
	if ch.Item != "" {
		f.Item = ch.Item
	}
	if ch.Run != "" {
		f.Run = ch.Run
	}
	return f, put(s.db, f)
}

// Prune drops the fixed findings that are 90 days old.
func (s *Store) Prune(now time.Time) error {
	_, err := s.db.Exec("DELETE FROM findings WHERE state = 'fixed' AND changed < ?", now.Add(-fixedKeep).UnixMilli())
	return err
}

// SetLastRun notes the time of the last run of the detectors.
func (s *Store) SetLastRun(t time.Time) error {
	_, err := s.db.Exec("INSERT INTO meta (k, v) VALUES ('lastRun', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", t.UTC().Format(time.RFC3339))
	return err
}

// LastRun gives the time of the last run, or nil.
func (s *Store) LastRun() *time.Time {
	var v string
	if s.db.QueryRow("SELECT v FROM meta WHERE k = 'lastRun'").Scan(&v) != nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	return &t
}
