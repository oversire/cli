package testmap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
	_ "modernc.org/sqlite"
)

var (
	ErrStale      = errors.New("The test map changed. Reload it.")
	ErrNoProposal = errors.New("The test map has no proposal.")
	ErrInvalid    = errors.New("The test map is not valid.")
	ErrNoMap      = errors.New("The repo has no test map.")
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
	Type    wire.ActorType
	Name    string
	Via     string
	Project string
}

// Book keeps the test maps of the group on home (<data>/testmaps.db): the maps, the last 100 revisions of each map,
// the newest graph of each suite, the suspects and the Verify settings of each repo.
//
// The Verify settings (wire.VerifyRepoSettings) live here because they belong to a repo, like its map.
// GET and PUT /v1/verify/settings?repo= read and write them. A repo with no record gives the defaults of DefaultSettings.
type Book struct {
	db  *sql.DB
	now func() time.Time
	// Client reads the old home in TakeHome. nil is a client with a time limit.
	Client *http.Client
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

func getMap(ctx context.Context, q querier, repo string) (wire.TestMap, bool, error) {
	var body string
	err := q.QueryRowContext(ctx, `SELECT body FROM maps WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.TestMap{}, false, nil
	}
	if err != nil {
		return wire.TestMap{}, false, err
	}
	var m wire.TestMap
	return m, true, json.Unmarshal([]byte(body), &m)
}

// Map gives the map of repo.
func (b *Book) Map(repo string) (wire.TestMap, bool, error) {
	return getMap(context.Background(), b.db, repo)
}

// Maps gives the maps of the repos that start with prefix ("owner/" for an org), sorted by repo.
func (b *Book) Maps(prefix string) ([]wire.TestMap, error) {
	rows, err := b.db.Query(`SELECT body FROM maps WHERE substr(repo, 1, length(?)) = ? ORDER BY repo`, prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wire.TestMap
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var m wire.TestMap
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// write runs fn in one transaction with the current map of repo.
func (b *Book) write(repo string, fn func(tx *sql.Tx, cur wire.TestMap, found bool) error) error {
	ctx := context.Background()
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, found, err := getMap(ctx, tx, repo)
	if err != nil {
		return err
	}
	if err := fn(tx, cur, found); err != nil {
		return err
	}
	return tx.Commit()
}

func saveMap(tx *sql.Tx, m wire.TestMap) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO maps (repo, body) VALUES (?, ?) ON CONFLICT(repo) DO UPDATE SET body = excluded.body`, m.Repo, string(body))
	return err
}

// revise writes next as a new revision of the map, and drops the revisions past the last 100.
func (b *Book) revise(tx *sql.Tx, cur, next wire.TestMap, by Actor, action wire.TestMapAction) (wire.TestMap, error) {
	graphs, err := b.graphs(tx, next.Repo)
	if err != nil {
		return wire.TestMap{}, err
	}
	if err := Check(next, graphs...); err != nil {
		return wire.TestMap{}, fmt.Errorf("%w %v", ErrInvalid, err)
	}
	now := b.now().UTC()
	next.Revision, next.UpdatedAt, next.UpdatedBy = cur.Revision+1, now, by.Name
	summary := fmt.Sprintf("Test map of %s: %s (rev %d)", next.Repo, Diff(cur, next).Summary(), next.Revision)
	if action == wire.MapCreated {
		summary = fmt.Sprintf("Test map of %s made (rev %d)", next.Repo, next.Revision)
	}
	rev := wire.TestMapRevision{Repo: next.Repo, Revision: next.Revision, At: now, ActorType: by.Type, Actor: by.Name, Via: by.Via,
		Action: action, Summary: summary, Map: next}
	body, err := json.Marshal(rev)
	if err != nil {
		return wire.TestMap{}, err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO revisions (repo, rev, body) VALUES (?, ?, ?)`, next.Repo, next.Revision, string(body)); err != nil {
		return wire.TestMap{}, err
	}
	if _, err := tx.Exec(`DELETE FROM revisions WHERE repo = ? AND rev <= ?`, next.Repo, next.Revision-keepRevisions); err != nil {
		return wire.TestMap{}, err
	}
	return next, saveMap(tx, next)
}

// Put writes next as revision base+1. A new map has base 0.
func (b *Book) Put(repo string, base int, next wire.TestMap, by Actor, action wire.TestMapAction) (wire.TestMap, error) {
	var out wire.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur wire.TestMap, found bool) error {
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
func (b *Book) History(repo string, limit int) ([]wire.TestMapRevision, error) {
	if limit <= 0 || limit > keepRevisions {
		limit = keepRevisions
	}
	rows, err := b.db.Query(`SELECT body FROM revisions WHERE repo = ? ORDER BY rev DESC LIMIT ?`, repo, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []wire.TestMapRevision{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var r wire.TestMapRevision
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Revision gives one revision of repo.
func (b *Book) Revision(repo string, rev int) (wire.TestMapRevision, bool, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM revisions WHERE repo = ? AND rev = ?`, repo, rev).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.TestMapRevision{}, false, nil
	}
	if err != nil {
		return wire.TestMapRevision{}, false, err
	}
	var r wire.TestMapRevision
	return r, true, json.Unmarshal([]byte(body), &r)
}

// Restore writes the map of revision rev as a new revision with the action restored. This is undo.
func (b *Book) Restore(repo string, rev, base int, by Actor) (wire.TestMap, error) {
	old, ok, err := b.Revision(repo, rev)
	if err != nil {
		return wire.TestMap{}, err
	}
	if !ok {
		return wire.TestMap{}, fmt.Errorf("%w The revision %d of %s is not kept.", ErrInvalid, rev, repo)
	}
	var out wire.TestMap
	err = b.write(repo, func(tx *sql.Tx, cur wire.TestMap, _ bool) error {
		if base != cur.Revision {
			return ErrStale
		}
		next := old.Map
		next.Pending = cur.Pending
		out, err = b.revise(tx, cur, next, by, wire.MapRestored)
		return err
	})
	return out, err
}

// Propose sets the pending proposal with no new revision. With no map, it makes revision 1 in the state off.
func (b *Book) Propose(repo string, p wire.TestMapProposal, by Actor) (wire.TestMap, error) {
	if p.At.IsZero() {
		p.At = b.now().UTC()
	}
	if err := Check(wire.TestMap{Repo: repo, State: wire.TestMapActive, Suites: p.Suites}); err != nil {
		return wire.TestMap{}, fmt.Errorf("%w %v", ErrInvalid, err)
	}
	var out wire.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur wire.TestMap, found bool) error {
		if !found {
			var err error
			cur, err = b.revise(tx, wire.TestMap{Repo: repo}, wire.TestMap{Repo: repo, State: wire.TestMapOff, Suites: []wire.TestMapSuite{}}, by, wire.MapCreated)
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
func (b *Book) Decide(repo string, base int, approve bool, edited []wire.TestMapSuite, by Actor) (wire.TestMap, error) {
	var out wire.TestMap
	err := b.write(repo, func(tx *sql.Tx, cur wire.TestMap, found bool) error {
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
		out, err = b.revise(tx, cur, wire.TestMap{Repo: repo, State: wire.TestMapActive, Suites: suites}, by, wire.MapApproved)
		return err
	})
	return out, err
}

func (b *Book) graphs(q querier, repo string) ([]wire.TestGraph, error) {
	rows, err := q.QueryContext(context.Background(), `SELECT body FROM graphs WHERE repo = ? ORDER BY suite`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wire.TestGraph
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var g wire.TestGraph
		if err := json.Unmarshal([]byte(body), &g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Graphs gives the newest graph of each suite of repo.
func (b *Book) Graphs(repo string) ([]wire.TestGraph, error) { return b.graphs(b.db, repo) }

// PutGraph keeps g when it is newer than the graph of its suite, and gives the unit change.
func (b *Book) PutGraph(g wire.TestGraph) (Change, error) {
	if g.Repo == "" || g.Suite == "" {
		return Change{}, fmt.Errorf("%w The graph needs a repo and a suite.", ErrInvalid)
	}
	var ch Change
	err := b.write(g.Repo, func(tx *sql.Tx, _ wire.TestMap, _ bool) error {
		var body string
		var old wire.TestGraph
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
func (b *Book) PutUnmapped(repo string, u wire.TestUnmapped) error {
	body, err := json.Marshal(u)
	if err != nil {
		return err
	}
	_, err = b.db.Exec(`INSERT OR REPLACE INTO unmapped (repo, body) VALUES (?, ?)`, repo, string(body))
	return err
}

// Unmapped gives the newest unmapped count of repo, or nil.
func (b *Book) Unmapped(repo string) (*wire.TestUnmapped, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM unmapped WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u wire.TestUnmapped
	return &u, json.Unmarshal([]byte(body), &u)
}

// View gives the map of repo with its graphs, its unmapped count and its suspects.
func (b *Book) View(m wire.TestMap) (wire.TestMapView, error) {
	v := wire.TestMapView{TestMap: m}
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
func (b *Book) AddSuspect(s wire.TestSuspect, repo string) error {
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
func (b *Book) Suspects(repo string) ([]wire.TestSuspect, error) {
	rows, err := b.db.Query(`SELECT suite, unit, run, at FROM suspects WHERE repo = ? AND at >= ? ORDER BY at DESC`,
		repo, b.now().Add(-keepSuspects).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wire.TestSuspect
	for rows.Next() {
		var s wire.TestSuspect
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
func DefaultSettings(repo string) wire.VerifyRepoSettings {
	return wire.VerifyRepoSettings{Repo: repo, PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{}}
}

// Settings gives the Verify settings of repo.
func (b *Book) Settings(repo string) (wire.VerifyRepoSettings, error) {
	var body string
	err := b.db.QueryRow(`SELECT body FROM settings WHERE repo = ?`, repo).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(repo), nil
	}
	if err != nil {
		return wire.VerifyRepoSettings{}, err
	}
	var s wire.VerifyRepoSettings
	return s, json.Unmarshal([]byte(body), &s)
}

// PutSettings writes the Verify settings of s.Repo.
func (b *Book) PutSettings(s wire.VerifyRepoSettings, _ Actor) (wire.VerifyRepoSettings, error) {
	if !strings.Contains(s.Repo, "/") {
		return s, fmt.Errorf("%w Give the repo as owner/name.", ErrInvalid)
	}
	switch s.PushCheck {
	case wire.PushCheckWarn, wire.PushCheckBlock, wire.PushCheckOff:
	case "":
		s.PushCheck = wire.PushCheckWarn
	default:
		return s, fmt.Errorf("%w The push check %q is not known.", ErrInvalid, s.PushCheck)
	}
	if len(s.Jobs) > maxJobs {
		return s, fmt.Errorf("%w Give at most %d CI jobs.", ErrInvalid, maxJobs)
	}
	for _, j := range s.Jobs {
		if j.Job == "" || j.Job == "*" && j.Workflow == "" {
			return s, fmt.Errorf("%w Each CI job needs a name. The job * needs a workflow.", ErrInvalid)
		}
		for _, c := range j.Commands {
			if strings.TrimSpace(c) == "" {
				return s, fmt.Errorf("%w The CI job %s has an empty command.", ErrInvalid, j.Name())
			}
		}
	}
	oses, err := wire.ParseVerifyOS(s.OS)
	if err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	s.OS = oses
	for _, l := range s.Links {
		if !validLink(l) {
			return s, fmt.Errorf("%w The link %q is not owner/name or a path such as ../name.", ErrInvalid, l)
		}
	}
	if s.Pins, err = normalizePins(s.Pins); err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	if s.Wrappers, err = normalizeWrappers(s.Wrappers); err != nil {
		return s, fmt.Errorf("%w %s", ErrInvalid, err)
	}
	if s.Jobs == nil {
		s.Jobs = []wire.VerifyJobCover{}
	}
	now := b.now().UTC()
	s.UpdatedAt = &now
	return s, b.saveSettings(s)
}

// normalizeWrappers cleans each path and gives the list sorted with no duplicates. An empty list is nil.
func normalizeWrappers(paths []string) ([]string, error) {
	if len(paths) > maxWrappers {
		return nil, fmt.Errorf("Give at most %d test scripts.", maxWrappers)
	}
	var out []string
	for _, p := range paths {
		c := path.Clean(strings.TrimSpace(p))
		switch {
		case strings.TrimSpace(p) == "":
			return nil, errors.New("A test script has an empty path.")
		case path.IsAbs(c) || c == "." || c == ".." || strings.HasPrefix(c, "../"):
			return nil, fmt.Errorf("The test script %q must be a path from the repo root.", p)
		}
		out = append(out, c)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// normalizePins checks each pin and gives the list as name@version, sorted by tool. An empty list is nil.
func normalizePins(pins []string) ([]string, error) {
	if len(pins) > maxPins {
		return nil, fmt.Errorf("Give at most %d pins.", maxPins)
	}
	var parsed []wire.VerifyToolchain
	for _, p := range pins {
		t, err := wire.ParseVerifyPin(p)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(parsed, func(x wire.VerifyToolchain) bool { return x.Name == t.Name }) {
			return nil, fmt.Errorf("The tool %s has two pins.", t.Name)
		}
		parsed = append(parsed, t)
	}
	slices.SortFunc(parsed, func(a, b wire.VerifyToolchain) int { return strings.Compare(a.Name, b.Name) })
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

func (b *Book) saveSettings(s wire.VerifyRepoSettings) error {
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = b.db.Exec(`INSERT OR REPLACE INTO settings (repo, body) VALUES (?, ?)`, s.Repo, string(body))
	return err
}

// Export gives all maps, revisions and settings, for a new home.
func (b *Book) Export() (wire.TestMapExport, error) {
	out := wire.TestMapExport{Maps: []wire.TestMap{}, Revisions: []wire.TestMapRevision{}, Settings: []wire.VerifyRepoSettings{}}
	var err error
	if out.Maps, err = b.Maps(""); err != nil {
		return out, err
	}
	if out.Maps == nil {
		out.Maps = []wire.TestMap{}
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
		var s wire.VerifyRepoSettings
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
func (b *Book) Import(e wire.TestMapExport) (int, error) {
	n := 0
	for _, m := range e.Maps {
		err := b.write(m.Repo, func(tx *sql.Tx, cur wire.TestMap, found bool) error {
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

// TakeHome implements group.HomeTaker. It copies GET /v1/test-maps/export of the old home.
// When the old home is offline, it seeds the maps from the map cache of this daemon.
func (b *Book) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	seed := func() (int, bool, error) {
		c := readCache(b.CachePath)
		n, err := b.Import(wire.TestMapExport{Maps: c.maps()})
		return n, true, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/test-maps/export", nil)
	if err != nil {
		return seed()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return 0, false, ctx.Err()
		}
		return seed() // also at the time limit of a recovery
	}
	defer resp.Body.Close()
	var e wire.TestMapExport
	if resp.StatusCode != http.StatusOK || json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 64<<20)).Decode(&e) != nil {
		return seed()
	}
	n, err := b.Import(e)
	return n, false, err
}
