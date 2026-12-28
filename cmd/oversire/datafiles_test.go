package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/usage"
)

// A real daemon starts with the events.db of an old daemon. The old rows keep their seqs.
func TestDaemonMovesTheOldEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	// A child of the daemon can still write in dir after the kill.
	dir, err := os.MkdirTemp("", "move-events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "oversire")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "internal", "usage", "testdata", "old-events.sql"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", "file:"+filepath.Join(data, "events.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UnixMilli()
	for _, q := range []string{
		string(schema),
		fmt.Sprintf(`INSERT INTO events (seq, id, at, seen_at, kind, actor_type, actor, via, summary)
			VALUES (41, 'old:event', %[1]d, %[1]d, 'turn.ended', 'agent', 'claude', 'hook', 'an old row')`, at),
		fmt.Sprintf(`INSERT INTO usage (seq, id, at, seen_at, machine, harness, model, session, phase, input, output, cache_read,
			cache_write_5m, cache_write_1h, reasoning) VALUES (7, 'claude:old', %[1]d, %[1]d, 'mbp', 'claude', 'm', 's1', 'work', 1, 2, 0, 0, 0, 0)`, at),
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := fmt.Sprintf(`{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	env := append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir, "SHELL=")
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	get := func(path string, out any) {
		t.Helper()
		for {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
			if err == nil {
				defer resp.Body.Close()
				if err := json.NewDecoder(resp.Body).Decode(out); err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s: %s %v", path, resp.Status, err)
				}
				return
			}
			if ctx.Err() != nil {
				t.Fatalf("the daemon did not answer: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	var events event.EventPage
	get("/v1/events/rows?limit=1", &events)
	if len(events.Events) != 1 || events.Events[0].ID != "old:event" || events.Events[0].Seq != 41 {
		t.Errorf("events: %+v", events.Events)
	}
	var usage usage.TokenUsageRowsPage
	get("/v1/usage/rows", &usage)
	if len(usage.Rows) != 1 || usage.Rows[0].ID != "claude:old" || usage.Next != 7 {
		t.Errorf("usage: %+v", usage)
	}

	t.Run("a command, its row and its log line have one trace", func(t *testing.T) {
		run := func(args ...string) []byte {
			t.Helper()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, out)
			}
			return out
		}
		file := filepath.Join(dir, "applied.json")
		if err := os.WriteFile(file, []byte(`[{"item":"TREBI-12","summary":"Merged into TREBI-10"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		run("ticket", "applied", "groom", "--file", file, "--session", "s1")
		var row event.Record
		var page event.EventPage
		get("/v1/events/rows?limit=100", &page)
		for _, e := range page.Events {
			if e.Kind == groom.KindGroomApplied {
				row = e
			}
		}
		if len(row.Trace) != 32 {
			t.Fatalf("the row has the trace %q", row.Trace)
		}
		if out := run("logs", "--trace", row.Trace); !strings.Contains(string(out), "/v1/events") {
			t.Errorf("the log of the trace has no line of the call:\n%s", out)
		}
	})
}

// releaseHome is the data folder and the config folder of the release before, with fake data.
type releaseHome struct {
	t            *testing.T
	data, config string
	log          bytes.Buffer
	logger       *slog.Logger
}

// oldDatabases is the content of each old database. The keys are names in the data folder.
var oldDatabases = map[string]string{
	"store.db": `CREATE TABLE ops (seq INTEGER PRIMARY KEY AUTOINCREMENT, collection TEXT, id TEXT, hlc TEXT, device TEXT,
			op TEXT, record TEXT, at INTEGER);
		CREATE TABLE records (collection TEXT, id TEXT, seq INTEGER, hlc TEXT, device TEXT, op TEXT, record TEXT, at INTEGER,
			schema INTEGER);
		CREATE TABLE store_meta (key TEXT PRIMARY KEY, value INTEGER);
		INSERT INTO ops VALUES (1, 'pins', 'a', '1', 'old', 'put', '{"id":"a"}', 1);
		INSERT INTO records VALUES ('pins', 'a', 1, '1', 'old', 'put', '{"id":"a"}', 1, 2);
		INSERT INTO store_meta VALUES ('head', 1)`,
	"mirror.db": `CREATE TABLE docs (kind TEXT, id TEXT, body TEXT, deleted INTEGER);
		INSERT INTO docs VALUES ('item', 'acme/1', '{}', 0)`,
	"verify.db": "CREATE TABLE other (a)", "findings.db": "CREATE TABLE other (a)", "testmaps.db": "CREATE TABLE other (a)",
	"ci.db": "CREATE TABLE other (a)", "artifacts/comments.db": "CREATE TABLE other (a)", "artifacts/pagedata.db": "CREATE TABLE other (a)",
}

// oldTexts is the content of each other old file. Each one gets a mark.
var oldTexts = map[string]string{
	"leases.json": `{"automations":{"name":"automations","holder":"daemon","epoch":4}}`, "owner.json": `{"by":"start"}`,
	"cloud-sync.json": `{"v":1,"sent":1}`, "vendor-accounts.json": `{"accounts":[]}`, "cloud.json": `{}`,
	"poll-cursors.json": `{"acme/app":{}}`, "agent-accounts.json": `{}`, "agent-secrets.json": `{}`, "ai.json": `{}`,
	"sessions.json": `{"sessions":[{"id":"orca:s1"}]}`, "session-accounts.json": `{"records":[{"session":"orca:s1"}]}`,
	"testmaps-cache.json": `{"maps":{"acme/app":{}}}`, "ci/notify.json": `{"jobs":[]}`,
	"usage-state.json": `{"transcripts":{"mbp:s1":{}}}`, "retie.json": `{}`,
	"artifacts/records.json": `{"v":2,"records":{"page-1":{"id":"page-1","name":"page"}}}`, "artifacts/targets.json": `{}`,
	"artifacts/shares.json": `{"shares":[{"id":"sh1"}]}`, "artifacts/comments.json": `{}`, "gitwatch.json": `{}`,
	"worktree-bindings.json": `{"bindings":[{"key":"ABC-1"}]}`, "enhance.json": `{}`, "groom/abc.jsonl": `{"type":"begin"}`,
	"reviews/code-ABC-1.json": `{"key":"ABC-1","kind":"code"}`, "reviews/roots.json": `[]`, "worker-sessions/s1.json": `{}`,
	"pace-state.json": `{}`, "pace/registry.json": `{}`, "runbooks/r1.json": `{"id":"r1"}`, "snaps/basket-1/basket.json": `{}`,
	"automation/writeback.json": `{}`, "conduct/c1.json": `{"id":"c1"}`, "alerts.json": `{}`, "adopted.json": `{}`,
	"relations.json": `{"ABC-1":{}}`,
}

// otherFiles stay: they have no mark.
var otherFiles = []string{"app-backups/OverSire.zip", "artifacts/link.key", "catalog.json", "conduct-files/c1/brief.md",
	"pace/gate.json", "ship-abc/notes.md", "snaps/basket-1/shot.png"}

func newReleaseHome(t *testing.T) *releaseHome {
	t.Helper()
	h := &releaseHome{t: t, data: t.TempDir(), config: t.TempDir()}
	h.logger = slog.New(slog.NewTextHandler(&h.log, nil))
	for name, body := range oldTexts {
		h.write(name, body)
	}
	for _, name := range otherFiles {
		h.write(name, "{}")
	}
	for name, script := range oldDatabases {
		h.write(name, "")
		db, err := sql.Open("sqlite", filepath.Join(h.data, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("PRAGMA journal_mode=WAL; " + script); err != nil {
			t.Fatal(name, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h.config, "pace.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *releaseHome) write(name, body string) {
	h.t.Helper()
	file := filepath.Join(h.data, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// start is a start of the daemon.
func (h *releaseHome) start() *dataFiles {
	h.t.Helper()
	dbs, err := openDataFiles(h.t.Context(), h.data, h.config, h.logger)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = dbs.close() })
	h.log.Reset()
	return dbs
}

// backUp makes a backup in folder and gives its state. A folder that is not there gives a failed backup.
func (h *releaseHome) backUp(dbs *dataFiles, folder string) backup.Status {
	var s settings.Settings
	s.Backup.Folder = folder
	b := openBackup(h.data, "mbp", dbs.core, nil, func() settings.Settings { return s }, h.logger)
	if folder != "" {
		_, _ = b.Run(h.t.Context()) // the status has the fault
	}
	return b.Status()
}

// files gives the files of dir, without the databases of the daemon and the files that SQLite makes.
func (h *releaseHome) files(dir string) []string {
	h.t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		name = filepath.ToSlash(name)
		switch {
		case strings.HasSuffix(name, "-wal"), strings.HasSuffix(name, "-shm"), name == "core.db", name == "telemetry.db":
		default:
			out = append(out, name)
		}
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// counts gives the count of the rows of each table, and of the documents of each kind. The times of the moves are not
// content.
func (h *releaseHome) counts(dbs *dataFiles) map[string]int {
	h.t.Helper()
	out := map[string]int{}
	for file, db := range map[string]*corestore.DB{"core": dbs.core, "telemetry": dbs.telemetry} {
		rows, err := db.Read(h.t.Context()).QueryContext(h.t.Context(), `SELECT name FROM sqlite_master
			WHERE type = 'table' AND name NOT IN ('docs', 'sqlite_sequence')`)
		if err != nil {
			h.t.Fatal(err)
		}
		var tables []string
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				h.t.Fatal(err)
			}
			tables = append(tables, table)
		}
		rows.Close()
		for _, table := range tables {
			var n int
			if err := db.Read(h.t.Context()).QueryRowContext(h.t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
				h.t.Fatal(err)
			}
			out[file+" "+table] = n
		}
		kinds, err := db.Read(h.t.Context()).QueryContext(h.t.Context(),
			"SELECT kind, COUNT(*) FROM docs WHERE kind != 'store.moved' GROUP BY kind")
		if err != nil {
			h.t.Fatal(err)
		}
		for kinds.Next() {
			var kind string
			var n int
			if err := kinds.Scan(&kind, &n); err != nil {
				h.t.Fatal(err)
			}
			out[file+" docs "+kind] = n
		}
		kinds.Close()
	}
	pins, err := fleet.NewRecords(dbs.core, webserver.RecordShapes(), time.Now).Records("pins")
	if err != nil {
		h.t.Fatal(err)
	}
	lease, _ := fleet.NewLeaseBook(dbs.core, time.Now).Last("automations")
	out["pins"], out["lease epoch"] = len(pins), int(lease.Epoch)
	return out
}

// The files of the release before go to <data>/old, and they are deleted 14 days later. The state stays.
func TestOldFiles(t *testing.T) {
	t.Parallel()
	h := newReleaseHome(t)
	const day = 24 * time.Hour
	now := time.Now()
	copied := slices.Sorted(maps.Keys(oldTexts))
	for name := range oldDatabases {
		copied = append(copied, name)
	}
	slices.Sort(copied)
	before := h.files(h.data)

	dbs := h.start()
	good := h.backUp(dbs, t.TempDir())
	want := h.counts(dbs)
	for _, key := range []string{"pins", "lease epoch", "telemetry docs usage.transcripts", "telemetry docs tracker.relations", "core docs artifact.records"} {
		if want[key] == 0 {
			t.Fatalf("no %s in the copy: %v", key, want)
		}
	}
	same := func(step string, dbs *dataFiles) {
		t.Helper()
		if got := h.counts(dbs); !maps.Equal(got, want) {
			t.Fatalf("%s: counts %v, want %v", step, got, want)
		}
	}
	// expect compares the files of the data folder: those that stay, and in old those that moved.
	expect := func(step string, stay, old []string) {
		t.Helper()
		all := append(slices.Clone(stay), "backup.json")
		for _, name := range old {
			all = append(all, "old/"+name)
		}
		slices.Sort(all)
		if got := h.files(h.data); !slices.Equal(got, all) {
			t.Fatalf("%s: files\n%q\nwant\n%q", step, got, all)
		}
	}

	dbs.moveOld(t.Context(), good, now.Add(day))
	before = append(before, "backup.json")
	slices.Sort(before)
	if got := h.files(h.data); !slices.Equal(got, before) {
		t.Fatalf("day 1: files %q, want %q", got, before)
	}
	same("day 1", dbs)

	dbs.moveOld(t.Context(), good, now.Add(3*day+time.Minute))
	moved := append(slices.Clone(copied), "pace.json")
	expect("day 3", otherFiles, moved)
	same("day 3", dbs)
	if _, err := os.Stat(filepath.Join(h.config, "pace.json")); !os.IsNotExist(err) {
		t.Errorf("pace.json stays in the config folder: %v", err)
	}
	for _, dir := range []string{"automation", "ci", "conduct", "groom", "reviews", "runbooks", "worker-sessions"} {
		if _, err := os.Stat(filepath.Join(h.data, dir)); !os.IsNotExist(err) {
			t.Errorf("the empty folder %s stays: %v", dir, err)
		}
	}
	if !strings.Contains(h.log.String(), fmt.Sprintf(`msg="old files: moved to the folder old" files=%d`, len(moved))) {
		t.Errorf("log %s", h.log.String())
	}
	if err := dbs.close(); err != nil {
		t.Fatal(err)
	}

	dbs = h.start()
	dbs.moveOld(t.Context(), h.backUp(dbs, good.Folder), now.Add(4*day))
	expect("a second start", otherFiles, moved)
	if h.log.Len() != 0 {
		t.Errorf("a second start: log %s", h.log.String())
	}
	want = h.counts(dbs) // the backup of the second start has its event

	if err := dbs.deleteOld(t.Context(), now.Add(16*day)); err != nil {
		t.Fatal(err)
	}
	expect("day 16", otherFiles, moved)
	h.log.Reset()
	if err := dbs.deleteOld(t.Context(), now.Add(17*day+2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	expect("day 17", otherFiles, nil)
	same("day 17", dbs)
	if _, err := os.Stat(filepath.Join(h.data, "old")); !os.IsNotExist(err) {
		t.Errorf("the folder old stays: %v", err)
	}
	if !strings.Contains(h.log.String(), fmt.Sprintf(`msg="old files: deleted" files=%d`, len(moved))) {
		t.Errorf("log %s", h.log.String())
	}
	if err := dbs.close(); err != nil {
		t.Fatal(err)
	}

	// A new telemetry.db has no mark, and no old offsets to copy.
	if err := os.Remove(filepath.Join(h.data, "telemetry.db")); err != nil {
		t.Fatal(err)
	}
	if got := h.counts(h.start()); got["telemetry docs usage.transcripts"] != 0 {
		t.Errorf("old offsets came back: %v", got)
	}
}

// A file stays when no backup has its content, when a process has it open, and when it came back after its move.
func TestOldFilesStay(t *testing.T) {
	t.Parallel()
	later := time.Now().Add(30 * 24 * time.Hour)
	stays := func(t *testing.T, h *releaseHome, dbs *dataFiles, status backup.Status, reason string) {
		t.Helper()
		before := h.files(h.data)
		dbs.moveOld(t.Context(), status, later)
		if got := h.files(h.data); !slices.Equal(got, before) {
			t.Fatalf("files %q, want %q", got, before)
		}
		if got := h.log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, reason) {
			t.Errorf("log %q, want one line with %q", got, reason)
		}
	}
	for name, run := range map[string]func(t *testing.T, h *releaseHome){
		"no backup folder": func(t *testing.T, h *releaseHome) {
			dbs := h.start()
			stays(t, h, dbs, h.backUp(dbs, ""), `reason="no backup folder is set"`)
		},
		"a failed backup": func(t *testing.T, h *releaseHome) {
			dbs := h.start()
			stays(t, h, dbs, h.backUp(dbs, filepath.Join(t.TempDir(), "away")), `reason="no good backup after the copy"`)
		},
		"a backup from before the copy": func(t *testing.T, h *releaseHome) {
			if err := os.Remove(filepath.Join(h.data, "alerts.json")); err != nil {
				t.Fatal(err)
			}
			dbs := h.start()
			status := h.backUp(dbs, t.TempDir())
			if err := dbs.close(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond) // the mark has milliseconds
			h.write("alerts.json", "{}")
			dbs = h.start()
			dbs.moveOld(t.Context(), status, later)
			if got := h.files(h.data); !slices.Contains(got, "alerts.json") || !slices.Contains(got, "old/ai.json") {
				t.Errorf("files %q", got)
			}
			if !strings.Contains(h.log.String(), `files=1 reason="no good backup after the copy"`) {
				t.Errorf("log %s", h.log.String())
			}
		},
		"a database that a process has open": func(t *testing.T, h *releaseHome) {
			dbs := h.start()
			status := h.backUp(dbs, t.TempDir())
			other, err := sql.Open("sqlite", filepath.Join(h.data, "verify.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if _, err := other.Exec("SELECT * FROM other"); err != nil {
				t.Fatal(err)
			}
			dbs.moveOld(t.Context(), status, later)
			if got := h.files(h.data); !slices.Contains(got, "verify.db") || !slices.Contains(got, "old/store.db") {
				t.Errorf("files %q", got)
			}
			if got := h.log.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "verify.db") {
				t.Errorf("log %s", got)
			}
		},
		"a file that comes back": func(t *testing.T, h *releaseHome) {
			dbs := h.start()
			status := h.backUp(dbs, t.TempDir())
			dbs.moveOld(t.Context(), status, later)
			if err := dbs.close(); err != nil {
				t.Fatal(err)
			}
			h.write("alerts.json", `{"of":"an older daemon"}`)
			dbs = h.start()
			want := h.counts(dbs)
			dbs.moveOld(t.Context(), status, later)
			if got := h.counts(dbs); !maps.Equal(got, want) {
				t.Errorf("counts %v, want %v", got, want)
			}
			for name, text := range map[string]string{"alerts.json": `{"of":"an older daemon"}`, "old/alerts.json": `{}`} {
				if got, err := os.ReadFile(filepath.Join(h.data, name)); err != nil || string(got) != text {
					t.Errorf("%s: %s %v", name, got, err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newReleaseHome(t))
		})
	}
}
