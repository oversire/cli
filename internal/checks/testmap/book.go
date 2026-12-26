package testmap

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	_ "modernc.org/sqlite"
)

var (
	ErrStale      = errors.New("The test map changed. Reload it.") //nolint:staticcheck // a person reads the text
	ErrNoProposal = errors.New("The test map has no proposal.")    //nolint:staticcheck // a person reads the text
	ErrInvalid    = errors.New("The test map is not valid.")       //nolint:staticcheck // a person reads the text
	ErrNoMap      = errors.New("The repo has no test map.")        //nolint:staticcheck // a person reads the text
)

const (
	maxJobs       = 50
	maxPins       = 32
	maxWrappers   = 32
	keepRevisions = 100
	keepSuspects  = 35 * 24 * time.Hour
)

// Actor is who changes a map. Via is "app@<machine>" for the app.
type Actor struct {
	Type    event.ActorType
	Name    string
	Via     string
	Project string
}

// Book keeps the test maps of the group on home (<data>/testmaps.db): the maps, the last 100 revisions of each map,
// the newest graph of each suite, the suspects and the Verify settings of each repo.
//
// The Verify settings (checks.VerifyRepoSettings) live here because they belong to a repo, like its map.
// GET and PUT /v1/verify/settings?repo= read and write them. A repo with no record gives the defaults of DefaultSettings.
type Book struct {
	db  *sql.DB
	now func() time.Time
	// Peers reads the old home. TakeHome needs it, and gives it no time limit of its own.
	Peers Peers
	// CachePath is the map cache of the Client of this daemon. TakeHome seeds from it when the old home is offline.
	CachePath string
}

// Open opens or makes the book at path.
func Open(path string, clock func() time.Time) (*Book, error) {
	if clock == nil {
		clock = time.Now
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
		CREATE TABLE IF NOT EXISTS maps (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS revisions (repo TEXT NOT NULL, rev INTEGER NOT NULL, body TEXT NOT NULL, PRIMARY KEY (repo, rev));
		CREATE TABLE IF NOT EXISTS graphs (repo TEXT NOT NULL, suite TEXT NOT NULL, body TEXT NOT NULL, PRIMARY KEY (repo, suite));
		CREATE TABLE IF NOT EXISTS settings (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS unmapped (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS suspects (repo TEXT NOT NULL, suite TEXT NOT NULL, unit TEXT NOT NULL, run TEXT NOT NULL, at INTEGER NOT NULL,
			PRIMARY KEY (repo, suite, unit, run));`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("testmap: open %s: %w", path, err)
	}
	return &Book{db: db, now: clock}, nil
}

func (b *Book) Close() error { return b.db.Close() }

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

func getMap(ctx context.Context, q querier, repo string) (checks.TestMap, bool, error) {
	var body string
	err := q.QueryRowContext(ctx, `SELECT body FROM maps WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return checks.TestMap{}, false, nil
	}
	if err != nil {
		return checks.TestMap{}, false, err
	}
	var m checks.TestMap
	return m, true, json.Unmarshal([]byte(body), &m)
}

// Map gives the map of repo.
func (b *Book) Map(repo string) (checks.TestMap, bool, error) {
	return getMap(context.Background(), b.db, repo)
}

// Maps gives the maps of the repos that start with prefix ("owner/" for an org), sorted by repo.
func (b *Book) Maps(prefix string) ([]checks.TestMap, error) {
	rows, err := b.db.Query(`SELECT body FROM maps WHERE substr(repo, 1, length(?)) = ? ORDER BY repo`, prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checks.TestMap
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var m checks.TestMap
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// write runs fn in one transaction with the current map of repo.
func (b *Book) write(repo string, fn func(tx *sql.Tx, cur checks.TestMap, found bool) error) error {
	ctx := context.Background()
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // it does nothing after a commit
	cur, found, err := getMap(ctx, tx, repo)
	if err != nil {
		return err
	}
	if err := fn(tx, cur, found); err != nil {
		return err
	}
	return tx.Commit()
}

func saveMap(tx *sql.Tx, m checks.TestMap) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO maps (repo, body) VALUES (?, ?) ON CONFLICT(repo) DO UPDATE SET body = excluded.body`, m.Repo, string(body))
	return err
}

// revise writes next as a new revision of the map, and drops the revisions past the last 100.
func (b *Book) revise(tx *sql.Tx, cur, next checks.TestMap, by Actor, action checks.TestMapAction) (checks.TestMap, error) {
	graphs, err := b.graphs(tx, next.Repo)
	if err != nil {
		return checks.TestMap{}, err
	}
	if err := Check(next, graphs...); err != nil {
		return checks.TestMap{}, fmt.Errorf("%w %v", ErrInvalid, err)
	}
	now := b.now().UTC()
	next.Revision, next.UpdatedAt, next.UpdatedBy = cur.Revision+1, now, by.Name
	summary := fmt.Sprintf("Test map of %s: %s (rev %d)", next.Repo, Diff(cur, next).Summary(), next.Revision)
	if action == checks.MapCreated {
		summary = fmt.Sprintf("Test map of %s made (rev %d)", next.Repo, next.Revision)
	}
	rev := checks.TestMapRevision{Repo: next.Repo, Revision: next.Revision, At: now, ActorType: by.Type, Actor: by.Name, Via: by.Via,
		Action: action, Summary: summary, Map: next}
	body, err := json.Marshal(rev)
	if err != nil {
		return checks.TestMap{}, err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO revisions (repo, rev, body) VALUES (?, ?, ?)`, next.Repo, next.Revision, string(body)); err != nil {
		return checks.TestMap{}, err
	}
	if _, err := tx.Exec(`DELETE FROM revisions WHERE repo = ? AND rev <= ?`, next.Repo, next.Revision-keepRevisions); err != nil {
		return checks.TestMap{}, err
	}
	return next, saveMap(tx, next)
}

// Put writes next as revision base+1. A new map has base 0.
func (b *Book) Put(repo string, base int, next checks.TestMap, by Actor, action checks.TestMapAction) (checks.TestMap, error) {
	var out checks.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur checks.TestMap, found bool) error {
		if base != cur.Revision {
			return ErrStale
		}
		if !found {
			cur.Repo = repo
		}
		next.Repo, next.Pending = repo, cur.Pending
		var err error
		out, err = b.revise(tx, cur, next, by, action)
		return err
	})
	return out, err
}

// History gives the revisions of repo, newest first. limit 0 is all.
func (b *Book) History(repo string, limit int) ([]checks.TestMapRevision, error) {
	if limit <= 0 || limit > keepRevisions {
		limit = keepRevisions
	}
	rows, err := b.db.Query(`SELECT body FROM revisions WHERE repo = ? ORDER BY rev DESC LIMIT ?`, repo, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []checks.TestMapRevision{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var r checks.TestMapRevision
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Revision gives one revision of repo.
func (b *Book) Revision(repo string, rev int) (checks.TestMapRevision, bool, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM revisions WHERE repo = ? AND rev = ?`, repo, rev).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return checks.TestMapRevision{}, false, nil
	}
	if err != nil {
		return checks.TestMapRevision{}, false, err
	}
	var r checks.TestMapRevision
	return r, true, json.Unmarshal([]byte(body), &r)
}

// Restore writes the map of revision rev as a new revision with the action restored. This is undo.
func (b *Book) Restore(repo string, rev, base int, by Actor) (checks.TestMap, error) {
	old, ok, err := b.Revision(repo, rev)
	if err != nil {
		return checks.TestMap{}, err
	}
	if !ok {
		return checks.TestMap{}, fmt.Errorf("%w The revision %d of %s is not kept.", ErrInvalid, rev, repo) //nolint:staticcheck // a person reads the text
	}
	var out checks.TestMap
	err = b.write(repo, func(tx *sql.Tx, cur checks.TestMap, _ bool) error {
		if base != cur.Revision {
			return ErrStale
		}
		next := old.Map
		next.Pending = cur.Pending
		out, err = b.revise(tx, cur, next, by, checks.MapRestored)
		return err
	})
	return out, err
}

// Propose sets the pending proposal with no new revision. With no map, it makes revision 1 in the state off.
func (b *Book) Propose(repo string, p checks.TestMapProposal, by Actor) (checks.TestMap, error) {
	if p.At.IsZero() {
		p.At = b.now().UTC()
	}
	if err := Check(checks.TestMap{Repo: repo, State: checks.TestMapActive, Suites: p.Suites}); err != nil {
		return checks.TestMap{}, fmt.Errorf("%w %v", ErrInvalid, err)
	}
	var out checks.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur checks.TestMap, found bool) error {
		if !found {
			var err error
			cur, err = b.revise(tx, checks.TestMap{Repo: repo}, checks.TestMap{Repo: repo, State: checks.TestMapOff, Suites: []checks.TestMapSuite{}}, by, checks.MapCreated)
			if err != nil {
				return err
			}
		}
		cur.Pending = &p
		out = cur
		return saveMap(tx, cur)
	})
	return out, err
}

// Decide approves or rejects the proposal. Approve: the suites (edited, else the proposal) become the map and the map is active.
// Reject: the proposal goes away with no new revision.
func (b *Book) Decide(repo string, base int, approve bool, edited []checks.TestMapSuite, by Actor) (checks.TestMap, error) {
	var out checks.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur checks.TestMap, found bool) error {
		if !found || cur.Pending == nil {
			return ErrNoProposal
		}
		if base != cur.Revision {
			return ErrStale
		}
		if !approve {
			cur.Pending = nil
			out = cur
			return saveMap(tx, cur)
		}
		suites := edited
		if suites == nil {
			suites = cur.Pending.Suites
		}
		var err error
		out, err = b.revise(tx, cur, checks.TestMap{Repo: repo, State: checks.TestMapActive, Suites: suites}, by, checks.MapApproved)
		return err
	})
	return out, err
}

func (b *Book) graphs(q querier, repo string) ([]checks.TestGraph, error) {
	rows, err := q.QueryContext(context.Background(), `SELECT body FROM graphs WHERE repo = ? ORDER BY suite`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checks.TestGraph
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var g checks.TestGraph
		if err := json.Unmarshal([]byte(body), &g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Graphs gives the newest graph of each suite of repo.
func (b *Book) Graphs(repo string) ([]checks.TestGraph, error) { return b.graphs(b.db, repo) }

// PutGraph keeps g when it is newer than the graph of its suite, and gives the unit change.
func (b *Book) PutGraph(g checks.TestGraph) (Change, error) {
	if g.Repo == "" || g.Suite == "" {
		return Change{}, fmt.Errorf("%w The graph needs a repo and a suite.", ErrInvalid) //nolint:staticcheck // a person reads the text
	}
	var ch Change
	err := b.write(g.Repo, func(tx *sql.Tx, _ checks.TestMap, _ bool) error {
		var body string
		var old checks.TestGraph
		err := tx.QueryRow(`SELECT body FROM graphs WHERE repo = ? AND suite = ?`, g.Repo, g.Suite).Scan(&body)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			if err := json.Unmarshal([]byte(body), &old); err != nil {
				return err
			}
			if old.BuiltAt.After(g.BuiltAt) {
				return nil
			}
		}
		ch = GraphDiff(old, g)
		data, err := json.Marshal(g)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO graphs (repo, suite, body) VALUES (?, ?, ?)`, g.Repo, g.Suite, string(data))
		return err
	})
	return ch, err
}

// PutUnmapped keeps the newest unmapped count of repo. A refresh on a checkout sends it.
func (b *Book) PutUnmapped(repo string, u checks.TestUnmapped) error {
	body, err := json.Marshal(u)
	if err != nil {
		return err
	}
	_, err = b.db.Exec(`INSERT OR REPLACE INTO unmapped (repo, body) VALUES (?, ?)`, repo, string(body))
	return err
}

// Unmapped gives the newest unmapped count of repo, or nil.
func (b *Book) Unmapped(repo string) (*checks.TestUnmapped, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM unmapped WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u checks.TestUnmapped
	return &u, json.Unmarshal([]byte(body), &u)
}

// View gives the map of repo with its graphs, its unmapped count and its suspects.
func (b *Book) View(m checks.TestMap) (checks.TestMapView, error) {
	v := checks.TestMapView{TestMap: m}
	var err error
	if v.Graphs, err = b.Graphs(m.Repo); err != nil {
		return v, err
	}
	if v.Unmapped, err = b.Unmapped(m.Repo); err != nil {
		return v, err
	}
	v.Suspects, err = b.Suspects(m.Repo)
	return v, err
}

// AddSuspect keeps a suspect for 35 days.
func (b *Book) AddSuspect(s checks.TestSuspect, repo string) error {
	if s.At.IsZero() {
		s.At = b.now()
	}
	if _, err := b.db.Exec(`INSERT OR REPLACE INTO suspects (repo, suite, unit, run, at) VALUES (?, ?, ?, ?, ?)`,
		repo, s.Suite, s.Unit, s.Run, s.At.UnixMilli()); err != nil {
		return err
	}
	_, err := b.db.Exec(`DELETE FROM suspects WHERE at < ?`, b.now().Add(-keepSuspects).UnixMilli())
	return err
}

// Suspects gives the suspects of the last 35 days of repo, newest first.
func (b *Book) Suspects(repo string) ([]checks.TestSuspect, error) {
	rows, err := b.db.Query(`SELECT suite, unit, run, at FROM suspects WHERE repo = ? AND at >= ? ORDER BY at DESC`,
		repo, b.now().Add(-keepSuspects).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []checks.TestSuspect
	for rows.Next() {
		var s checks.TestSuspect
		var at int64
		if err := rows.Scan(&s.Suite, &s.Unit, &s.Run, &at); err != nil {
			return nil, err
		}
		s.At = time.UnixMilli(at).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// DefaultSettings are the Verify settings of a repo with no record: warn before a push, no CI jobs.
func DefaultSettings(repo string) checks.VerifyRepoSettings {
	return checks.VerifyRepoSettings{Repo: repo, PushCheck: checks.PushCheckWarn, Jobs: []checks.VerifyJobCover{}}
}

// Settings gives the Verify settings of repo.
func (b *Book) Settings(repo string) (checks.VerifyRepoSettings, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM settings WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(repo), nil
	}
	if err != nil {
		return checks.VerifyRepoSettings{}, err
	}
	var s checks.VerifyRepoSettings
	return s, json.Unmarshal([]byte(body), &s)
}

// PutSettings writes the Verify settings of s.Repo.
func (b *Book) PutSettings(s checks.VerifyRepoSettings, _ Actor) (checks.VerifyRepoSettings, error) {
	if !strings.Contains(s.Repo, "/") {
		return s, fmt.Errorf("%w Give the repo as owner/name.", ErrInvalid) //nolint:staticcheck // a person reads the text
	}
	switch s.PushCheck {
	case checks.PushCheckWarn, checks.PushCheckBlock, checks.PushCheckOff:
	case "":
		s.PushCheck = checks.PushCheckWarn
	default:
		return s, fmt.Errorf("%w The push check %q is not known.", ErrInvalid, s.PushCheck) //nolint:staticcheck // a person reads the text
	}
	if err := checkJobs(s.Jobs); err != nil {
		return s, err
	}
	oses, err := checks.ParseVerifyOS(s.OS)
	if err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	s.OS = oses
	for _, l := range s.Links {
		if !validLink(l) {
			return s, fmt.Errorf("%w The link %q is not owner/name or a path such as ../name.", ErrInvalid, l) //nolint:staticcheck // a person reads the text
		}
	}
	if s.Pins, err = normalizePins(s.Pins); err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	if s.Wrappers, err = normalizeWrappers(s.Wrappers); err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	if s.Jobs == nil {
		s.Jobs = []checks.VerifyJobCover{}
	}
	now := b.now().UTC()
	s.UpdatedAt = &now
	return s, b.saveSettings(s)
}

// checkJobs refuses CI jobs that the settings cannot hold.
func checkJobs(jobs []checks.VerifyJobCover) error {
	if len(jobs) > maxJobs {
		return fmt.Errorf("%w Give at most %d CI jobs.", ErrInvalid, maxJobs) //nolint:staticcheck // a person reads the text
	}
	for _, j := range jobs {
		if j.Job == "" || j.Job == "*" && j.Workflow == "" {
			return fmt.Errorf("%w Each CI job needs a name. The job * needs a workflow.", ErrInvalid) //nolint:staticcheck // a person reads the text
		}
		for _, c := range j.Commands {
			if strings.TrimSpace(c) == "" {
				return fmt.Errorf("%w The CI job %s has an empty command.", ErrInvalid, j.Name()) //nolint:staticcheck // a person reads the text
			}
		}
	}
	return nil
}

// normalizeWrappers cleans each path and gives the list sorted with no duplicates. An empty list is nil.
func normalizeWrappers(paths []string) ([]string, error) {
	if len(paths) > maxWrappers {
		return nil, fmt.Errorf("Give at most %d test scripts.", maxWrappers) //nolint:staticcheck // a person reads the text
	}
	var out []string
	for _, p := range paths {
		c := path.Clean(strings.TrimSpace(p))
		switch {
		case strings.TrimSpace(p) == "":
			return nil, errors.New("A test script has an empty path.") //nolint:staticcheck // a person reads the text
		case path.IsAbs(c) || c == "." || c == ".." || strings.HasPrefix(c, "../"):
			return nil, fmt.Errorf("The test script %q must be a path from the repo root.", p) //nolint:staticcheck // a person reads the text
		}
		out = append(out, c)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// normalizePins checks each pin and gives the list as name@version, sorted by tool. An empty list is nil.
func normalizePins(pins []string) ([]string, error) {
	if len(pins) > maxPins {
		return nil, fmt.Errorf("Give at most %d pins.", maxPins) //nolint:staticcheck // a person reads the text
	}
	var parsed []checks.VerifyToolchain
	for _, p := range pins {
		t, err := checks.ParseVerifyPin(p)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(parsed, func(x checks.VerifyToolchain) bool { return x.Name == t.Name }) {
			return nil, fmt.Errorf("The tool %s has two pins.", t.Name) //nolint:staticcheck // a person reads the text
		}
		parsed = append(parsed, t)
	}
	slices.SortFunc(parsed, func(a, b checks.VerifyToolchain) int { return strings.Compare(a.Name, b.Name) })
	var out []string
	for _, t := range parsed {
		out = append(out, t.Name+"@"+t.Version)
	}
	return out, nil
}

var linkSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// validLink is true for owner/name, or for a clean path that goes up one or two folders, such as ../name.
func validLink(l string) bool {
	if strings.HasPrefix(l, "../") {
		rest, up := l, 0
		for strings.HasPrefix(rest, "../") {
			rest, up = rest[3:], up+1
		}
		return up <= 2 && rest != "" && rest != ".." && path.Clean(l) == l
	}
	owner, name, ok := strings.Cut(l, "/")
	return ok && linkSegment.MatchString(owner) && linkSegment.MatchString(name)
}

func (b *Book) saveSettings(s checks.VerifyRepoSettings) error {
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = b.db.Exec(`INSERT OR REPLACE INTO settings (repo, body) VALUES (?, ?)`, s.Repo, string(body))
	return err
}

// Export gives all maps, revisions and settings, for a new home.
func (b *Book) Export() (checks.TestMapExport, error) {
	out := checks.TestMapExport{Maps: []checks.TestMap{}, Revisions: []checks.TestMapRevision{}, Settings: []checks.VerifyRepoSettings{}}
	var err error
	if out.Maps, err = b.Maps(""); err != nil {
		return out, err
	}
	if out.Maps == nil {
		out.Maps = []checks.TestMap{}
	}
	for _, m := range out.Maps {
		revs, err := b.History(m.Repo, 0)
		if err != nil {
			return out, err
		}
		out.Revisions = append(out.Revisions, revs...)
	}
	rows, err := b.db.Query(`SELECT body FROM settings ORDER BY repo`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		var s checks.VerifyRepoSettings
		if err := rows.Scan(&body); err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			return out, err
		}
		out.Settings = append(out.Settings, s)
	}
	return out, rows.Err()
}

// Import adds the maps, revisions and settings of an export. A map with a lower revision than the one here stays out.
func (b *Book) Import(e checks.TestMapExport) (int, error) {
	n := 0
	for _, m := range e.Maps {
		err := b.write(m.Repo, func(tx *sql.Tx, cur checks.TestMap, found bool) error {
			if found && cur.Revision > m.Revision {
				return nil
			}
			n++
			return saveMap(tx, m)
		})
		if err != nil {
			return n, err
		}
	}
	for _, r := range e.Revisions {
		body, err := json.Marshal(r)
		if err != nil {
			return n, err
		}
		if _, err := b.db.Exec(`INSERT OR IGNORE INTO revisions (repo, rev, body) VALUES (?, ?, ?)`, r.Repo, r.Revision, string(body)); err != nil {
			return n, err
		}
		n++
	}
	for _, s := range e.Settings {
		if err := b.saveSettings(s); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// TakeHome implements fleet.HomeTaker. It copies GET /v1/test-maps/export of the old home.
// When the old home is offline, it seeds the maps from the map cache of this daemon.
func (b *Book) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	seed := func() (int, bool, error) {
		c := readCache(b.CachePath)
		n, err := b.Import(checks.TestMapExport{Maps: c.maps()})
		return n, true, err
	}
	var data []byte
	err = b.Peers.Do(ctx, "GET", base+"/v1/test-maps/export", token, nil, &data)
	switch {
	case errors.Is(err, app.ErrDown) && errors.Is(ctx.Err(), context.Canceled):
		return 0, false, ctx.Err()
	case err != nil && !errors.Is(err, app.ErrBadAnswer):
		return seed() // also at the time limit of a recovery, and for an answer that is not 2xx
	}
	// The decoder reads the first value, so a cut answer that holds all of it is good.
	var e checks.TestMapExport
	if json.NewDecoder(bytes.NewReader(data)).Decode(&e) != nil {
		return seed()
	}
	n, err := b.Import(e)
	return n, false, err
}
