package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// beforeTheMove is the schema of events.db as the daemon before the move made it. usage gets tie later.
const beforeTheMove = `
CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL, seen_at INTEGER NOT NULL, kind TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT,
	repo TEXT, machine TEXT, provider TEXT, session TEXT, corr TEXT, actor_type TEXT NOT NULL, actor TEXT NOT NULL,
	on_behalf TEXT, via TEXT NOT NULL, summary TEXT NOT NULL, payload TEXT, private INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS events_item ON events(item, at);
CREATE INDEX IF NOT EXISTS events_parent ON events(parent_item, at);
CREATE INDEX IF NOT EXISTS events_session ON events(session, at);
CREATE INDEX IF NOT EXISTS events_kind ON events(kind, at);
CREATE INDEX IF NOT EXISTS events_actor ON events(actor, at);
CREATE TABLE IF NOT EXISTS item_links (item TEXT PRIMARY KEY, parent TEXT, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS item_links_parent ON item_links(parent);
CREATE TABLE IF NOT EXISTS outbox (seq INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS hints (seq INTEGER PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS usage (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at INTEGER NOT NULL,
	seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, runtime TEXT, model TEXT NOT NULL, account TEXT,
	observed_account TEXT, agent TEXT, session TEXT NOT NULL, subagent TEXT, subagent_type TEXT, subagent_task TEXT, role TEXT,
	phase TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT, repo TEXT, input INTEGER NOT NULL, output INTEGER NOT NULL,
	cache_read INTEGER NOT NULL, cache_write_5m INTEGER NOT NULL, cache_write_1h INTEGER NOT NULL, reasoning INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS usage_at ON usage(at);
CREATE INDEX IF NOT EXISTS usage_item ON usage(item, at);
CREATE INDEX IF NOT EXISTS usage_parent ON usage(parent_item, at);
CREATE INDEX IF NOT EXISTS usage_session ON usage(session, at);
CREATE TABLE IF NOT EXISTS usage_outbox (seq INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS spans (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, start_ms INTEGER NOT NULL,
	end_ms INTEGER NOT NULL, seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, session TEXT NOT NULL,
	subagent TEXT, subagent_type TEXT, model TEXT, kind TEXT NOT NULL, sub TEXT, name TEXT, host TEXT,
	approx INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL, turn INTEGER, parent TEXT, waits_on TEXT, output_tokens INTEGER,
	phase TEXT, runtime TEXT, agent TEXT, item TEXT, parent_item TEXT, project TEXT, repo TEXT, tie TEXT);
CREATE INDEX IF NOT EXISTS spans_item ON spans(item, start_ms);
CREATE INDEX IF NOT EXISTS spans_parent ON spans(parent_item, start_ms);
CREATE INDEX IF NOT EXISTS spans_session ON spans(session, subagent, start_ms);
CREATE TABLE IF NOT EXISTS spans_outbox (seq INTEGER PRIMARY KEY);`

// oldDaemon writes events.db in dir as a daemon before the move does.
type oldDaemon struct {
	t  *testing.T
	db *sql.DB
}

func openOld(t *testing.T, dir string) oldDaemon {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "events.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	o := oldDaemon{t, db}
	o.exec(beforeTheMove)
	return o
}

func (o oldDaemon) exec(q string, args ...any) {
	o.t.Helper()
	if _, err := o.db.Exec(q, args...); err != nil {
		o.t.Fatal(err)
	}
}

func (o oldDaemon) close() {
	if err := o.db.Close(); err != nil {
		o.t.Fatal(err)
	}
}

// write adds one event, one usage row and one span with the name. wait puts the three in the outboxes.
func (o oldDaemon) write(name string, wait bool) {
	o.t.Helper()
	o.exec(`INSERT INTO events (id, at, seen_at, kind, item, actor_type, actor, via, summary)
		VALUES (?, 1000, 1000, 'turn.ended', 'X-2', 'agent', 'claude', 'hook', ?)`, "t:"+name, name)
	if wait {
		o.exec("INSERT INTO outbox SELECT seq FROM events WHERE id = ?", "t:"+name)
	}
	o.exec(`INSERT INTO usage (id, at, seen_at, machine, harness, model, session, phase, item, input, output, cache_read, cache_write_5m,
		cache_write_1h, reasoning) VALUES (?, 1000, 1000, 'mbp', 'claude', 'm', 's1', 'work', 'X-2', 1, 1, 0, 0, 0, 0)`, "claude:"+name)
	o.exec(`INSERT INTO spans (id, start_ms, end_ms, seen_at, machine, harness, session, kind, source)
		VALUES (?, 1000, 2000, 1000, 'mbp', 'claude', 's1', 'model', 'transcript')`, "claude:"+name)
	if wait {
		o.exec("INSERT INTO usage_outbox SELECT seq FROM usage WHERE id = ?", "claude:"+name)
		o.exec("INSERT INTO spans_outbox SELECT seq FROM spans WHERE id = ?", "claude:"+name)
	}
}

// seedOld writes the rows a to d. b and d wait for the home. The next seq of each table is above the highest one.
func seedOld(t *testing.T, dir string) {
	t.Helper()
	o := openOld(t, dir)
	defer o.close()
	o.exec("ALTER TABLE usage ADD COLUMN tie TEXT")
	for _, name := range []string{"a", "b", "c", "d", "gone"} {
		o.write(name, name == "b" || name == "d")
	}
	for _, table := range []string{"events", "usage", "spans"} {
		o.exec("DELETE FROM " + table + " WHERE seq = 5")
	}
	o.exec("INSERT INTO item_links VALUES ('X-2', 'X-1', 1)")
	o.exec(`INSERT INTO hints VALUES (7, '{"id":"h7"}')`)
}

// move runs one move on the files of dir.
func move(t *testing.T, dir string, tune ...func(*mover)) error {
	t.Helper()
	core, err := store.Open(context.Background(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	m := newMover(dir, core, slog.New(slog.DiscardHandler))
	for _, f := range tune {
		f(m)
	}
	return m.run(context.Background())
}

func mustMove(t *testing.T, dir string, tune ...func(*mover)) {
	t.Helper()
	if err := move(t, dir, tune...); err != nil {
		t.Fatal(err)
	}
}

func later(days int) func(*mover) {
	return func(m *mover) {
		m.now = func() time.Time { return time.Now().Add(time.Duration(days) * 24 * time.Hour) }
	}
}

// TestMoveStopped is the process that stopMove ends at one point of the move. It does nothing in a normal run.
func TestMoveStopped(t *testing.T) {
	dir, point := os.Getenv("EVENTS_MOVE_DIR"), os.Getenv("EVENTS_MOVE_STOP")
	if dir == "" {
		t.Skip("only as a child of a move test")
	}
	tune := []func(*mover){func(m *mover) {
		m.reached = func(at string) {
			if at == point {
				os.Exit(7)
			}
		}
	}}
	if point == "delete" || point == "deleted" {
		tune = append(tune, later(15))
	}
	mustMove(t, dir, tune...)
}

// stopMove runs a move in another process that ends at point with no close of any file.
func stopMove(t *testing.T, dir, point string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMoveStopped$")
	cmd.Env = append(os.Environ(), "EVENTS_MOVE_DIR="+dir, "EVENTS_MOVE_STOP="+point)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("the move did not stop at %q: %v\n%s", point, err, out)
	}
}

// state opens the moved files and gives all that a reader of the daemon sees.
func state(t *testing.T, dir string) string {
	t.Helper()
	ctx := context.Background()
	file := func(name string) *store.DB {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	s, err := New(ctx, file("core.db"), file("telemetry.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.QueueWhen(func() bool { return true })
	var b strings.Builder
	list := func(name string, rows int, row func(i int) string) {
		b.WriteString(name + ":")
		for i := range rows {
			b.WriteString(" " + row(i))
		}
		b.WriteString("; ")
	}
	name := func(id string) string { _, n, _ := strings.Cut(id, ":"); return n }
	page, err := s.Tail(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	list("events", len(page.Events), func(i int) string { return fmt.Sprintf("%d%s", page.Events[i].Seq, name(page.Events[i].ID)) })
	uplink, err := s.Log().Uplink(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	list("wait", len(uplink), func(i int) string { return name(uplink[i].ID) })
	usage, err := s.UsageTail(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	list("usage", len(usage.Rows), func(i int) string { return name(usage.Rows[i].ID) })
	waiting, _, err := s.pendingUsage(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	list("wait", len(waiting), func(i int) string { return name(waiting[i].ID) })
	spans, err := s.SpansTail(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	list("spans", len(spans.Rows), func(i int) string { return name(spans.Rows[i].ID) })
	spanWaiting, _, err := s.pendingSpans(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	list("wait", len(spanWaiting), func(i int) string { return name(spanWaiting[i].ID) })
	hints, err := s.Hints(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	list("hints", len(hints), func(i int) string { return fmt.Sprintf("%d%s", hints[i].Seq, hints[i].Event.ID) })
	b.WriteString("parent: " + s.Parent(ctx, "X-2"))
	return b.String()
}

const (
	movedState = "events: 1a 2b 3c 4d; wait: b d; usage: a b c d; wait: b d; spans: a b c d; wait: b d; hints: 7h7; parent: X-1"
	// The rows n and m come after the move, so their seqs are new. n waits for the home.
	laterState = "events: 1a 2b 3c 4d 6n 7m; wait: b d n; usage: a b c d n m; wait: b d n; spans: a b c d n m; wait: b d n; hints: 7h7; parent: X-1"
)

func TestMove(t *testing.T) {
	// more writes the rows of an old daemon that runs after a stopped or a done move.
	more := func(t *testing.T, dir string) {
		o := openOld(t, dir)
		defer o.close()
		o.write("n", true)
		o.write("m", false)
	}
	// fresh starts events.db again, as an old daemon does after the move removed it.
	fresh := func(t *testing.T, dir string) {
		if err := removeDB(filepath.Join(dir, "events.db")); err != nil {
			t.Fatal(err)
		}
		o := openOld(t, dir)
		defer o.close()
		o.exec("ALTER TABLE usage ADD COLUMN tie TEXT")
		o.write("n", true)
		o.write("m", false)
	}
	freshState := "events: 1a 2b 3c 4d 6n 7m; wait: b d n; usage: a b c d n m; wait: b d n; spans: a b c d n m; wait: b d n; hints: 7h7; parent: X-1"
	type step = func(t *testing.T, dir string)
	run := func(t *testing.T, dir string) { mustMove(t, dir) }
	after := func(days int) step { return func(t *testing.T, dir string) { mustMove(t, dir, later(days)) } }
	stop := func(point string) step { return func(t *testing.T, dir string) { stopMove(t, dir, point) } }
	remove := func(file string) step {
		return func(t *testing.T, dir string) {
			if err := removeDB(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
		}
	}
	kept := func(want bool) step {
		return func(t *testing.T, dir string) {
			if got, err := exists(filepath.Join(dir, "events.db")); got != want || err != nil {
				t.Fatalf("events.db is there: %v %v", got, err)
			}
		}
	}
	for name, c := range map[string]struct {
		steps []step
		want  string
	}{
		"one move":                  {nil, movedState},
		"a second start":            {[]step{run, run}, movedState},
		"stop in A":                 {[]step{stop("in A")}, movedState},
		"stop after A":              {[]step{stop("A")}, movedState},
		"stop in B with a part":     {[]step{stop("in B")}, movedState},
		"stop before the rename":    {[]step{stop("before the rename")}, movedState},
		"stop after B":              {[]step{stop("B")}, movedState},
		"stop in C":                 {[]step{stop("in C")}, movedState},
		"rows between A and B":      {[]step{stop("A"), more}, laterState},
		"stop between the C files":  {[]step{stop("B"), more, stop("in C")}, laterState},
		"stop after C":              {[]step{stop("B"), more, stop("C")}, laterState},
		"rows after a downgrade":    {[]step{run, more, run, run}, laterState},
		"core.db is gone":           {[]step{run, remove("core.db")}, movedState},
		"the old file stays":        {[]step{run, after(13), kept(true)}, movedState},
		"the old file goes":         {[]step{run, after(15), kept(false), run}, movedState},
		"a new file after the end":  {[]step{run, after(15), fresh, run, run}, freshState},
		"stop before the delete":    {[]step{run, stop("delete"), after(15), kept(false)}, movedState},
		"a new file, marks not yet": {[]step{run, stop("deleted"), fresh}, freshState},
		"a new file with no end":    {[]step{run, fresh}, freshState},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			seedOld(t, dir)
			for _, s := range c.steps {
				s(t, dir)
			}
			mustMove(t, dir)
			if got := state(t, dir); got != c.want {
				t.Fatalf("\n got %s\nwant %s", got, c.want)
			}
		})
	}
}

// The next row gets a seq that no old row had.
func TestMoveKeepsTheNextSeq(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	seedOld(t, dir)
	mustMove(t, dir)
	for _, c := range []struct{ file, table string }{{"core.db", "events"}, {"telemetry.db", "usage"}, {"telemetry.db", "spans"}} {
		db, err := store.Open(ctx, filepath.Join(dir, c.file))
		if err != nil {
			t.Fatal(err)
		}
		var seq int
		err = db.Read(ctx).QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", c.table).Scan(&seq)
		db.Close()
		if err != nil || seq != 5 {
			t.Errorf("%s: sequence %d %v", c.table, seq, err)
		}
	}
}

func TestMoveAFileWithNoTieColumn(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	o := openOld(t, dir)
	o.write("a", false)
	o.close()
	mustMove(t, dir)
	mustMove(t, dir)
	db, err := store.Open(ctx, filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows, ties int
	if err := db.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*), COUNT(tie) FROM usage").Scan(&rows, &ties); err != nil || rows != 1 || ties != 0 {
		t.Fatalf("%d %d %v", rows, ties, err)
	}
}

// A new install has no events.db. A later downgrade makes one, and its rows come with the next update.
func TestMoveOnANewInstall(t *testing.T) {
	dir := t.TempDir()
	mustMove(t, dir)
	state(t, dir) // the daemon makes telemetry.db after the move
	o := openOld(t, dir)
	o.exec("ALTER TABLE usage ADD COLUMN tie TEXT")
	o.write("n", true)
	o.close()
	mustMove(t, dir)
	const want = "events: 1n; wait: n; usage: n; wait: n; spans: n; wait: n; hints:; parent: "
	if got := state(t, dir); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestMoveWithTooLittleSpace(t *testing.T) {
	dir := t.TempDir()
	seedOld(t, dir)
	before, err := os.ReadFile(filepath.Join(dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	err = move(t, dir, func(m *mover) { m.free = func(string) (uint64, error) { return 1, nil } })
	if err == nil || !strings.Contains(err.Error(), "not enough space") || !strings.Contains(err.Error(), "necessary") {
		t.Fatalf("%v", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "events.db"))
	if ok, _ := exists(filepath.Join(dir, "telemetry.db")); err != nil || ok || string(after) != string(before) {
		t.Fatalf("the files changed: %v %v", ok, err)
	}
	mustMove(t, dir)
	if got := state(t, dir); got != movedState {
		t.Fatalf("%s", got)
	}
}

// An idle daemon has no open transaction, and the move must still see it.
func TestMoveRefusesAFileInUse(t *testing.T) {
	dir := t.TempDir()
	seedOld(t, dir)
	o := openOld(t, dir)
	defer o.close()
	var n int
	if err := o.db.QueryRow("SELECT COUNT(*) FROM events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "events.db"))
	err := move(t, dir)
	if err == nil || !strings.Contains(err.Error(), "another process") {
		t.Fatalf("%v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "events.db"))
	if ok, _ := exists(filepath.Join(dir, "telemetry.db")); ok || string(after) != string(before) {
		t.Fatal("the files changed")
	}
}

// TestMoveMeasured moves a copy of a real events.db and prints the time of each step. It does not change the source.
//
//	OVERSIRE_MOVE_FILE=/path/to/events.db go test ./events/ -run 'TestMoveMeasured$' -v -count=1 -timeout 30m
func TestMoveMeasured(t *testing.T) {
	source := os.Getenv("OVERSIRE_MOVE_FILE")
	if source == "" {
		t.Skip("set OVERSIRE_MOVE_FILE to the path of an events.db")
	}
	ctx, dir := context.Background(), t.TempDir()
	old := filepath.Join(dir, "events.db")
	start := time.Now()
	db, err := sql.Open("sqlite", "file:"+source+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", old)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	// VACUUM INTO gives no WAL. The file of a daemon has one.
	wal, err := sql.Open("sqlite", "file:"+old+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	err = wal.PingContext(ctx)
	wal.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("copy: %d MB in %s", size(old)/1e6, time.Since(start).Round(time.Millisecond))
	log := func(m *mover) { m.log = slog.New(slog.NewTextHandler(t.Output(), nil)) }
	for _, name := range []string{"move", "next start"} {
		start = time.Now()
		mustMove(t, dir, log)
		t.Logf("%s: %s", name, time.Since(start).Round(time.Millisecond))
	}
	for _, name := range []string{"events.db", "core.db", "telemetry.db"} {
		t.Logf("%s: %d MB", name, size(filepath.Join(dir, name))/1e6)
	}
	start = time.Now()
	core, err := store.Open(ctx, filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	telemetry, err := store.Open(ctx, filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer telemetry.Close()
	s, err := New(ctx, core, telemetry, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("open the moved files: %s", time.Since(start).Round(time.Millisecond))
	page, err := s.Tail(ctx, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.UsageHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := s.SpansHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("last seqs: events %d, usage %d, spans %d", page.Head, usage, spans)
}
