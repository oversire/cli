package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

var now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

type memStore struct {
	mu    sync.Mutex
	rows  map[string]usage.TokenUsage
	spans map[string]usage.AgentSpan
	n     int
	nSpan int
}

func (m *memStore) AppendSpans(_ context.Context, rows []usage.AgentSpan) ([]usage.AgentSpan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spans == nil {
		m.spans = map[string]usage.AgentSpan{}
	}
	var out []usage.AgentSpan
	for _, r := range rows {
		r, err := usage.NormalizeSpan(r)
		if err != nil {
			return nil, err
		}
		if _, ok := m.spans[r.ID]; !ok {
			m.spans[r.ID] = r
			out = append(out, r)
		}
	}
	m.nSpan += len(out)
	return out, nil
}

// Spans gives the spans of a session, with the agent filter and the window of f, in start order.
func (m *memStore) Spans(_ context.Context, f usage.SpanFilter) ([]usage.AgentSpan, int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []usage.AgentSpan
	for _, sp := range m.spans {
		switch {
		case f.Session != "" && sp.Session != f.Session,
			f.Agent == usage.AgentMain && sp.Subagent != "",
			f.Agent != "" && f.Agent != usage.AgentMain && sp.Subagent != f.Agent,
			!f.Since.IsZero() && !sp.End.After(f.Since),
			!f.Until.IsZero() && !sp.Start.Before(f.Until):
			continue
		}
		out = append(out, sp)
	}
	slices.SortFunc(out, func(a, b usage.AgentSpan) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, 0, false, nil
}

func (m *memStore) AppendUsage(_ context.Context, rows []usage.TokenUsage) ([]usage.TokenUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]usage.TokenUsage{}
	}
	var out []usage.TokenUsage
	for _, r := range rows {
		r, err := usage.NormalizeUsage(r)
		if err != nil {
			return nil, err
		}
		if _, ok := m.rows[r.ID]; !ok {
			m.rows[r.ID] = r
			out = append(out, r)
		}
	}
	m.n++
	return out, nil
}

func (m *memStore) match(f usage.UsageSumFilter) []usage.TokenUsage {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []usage.TokenUsage
	for _, r := range m.rows {
		switch {
		case r.Session != f.Session:
		case f.Subagent == "" && r.Subagent != "":
		case f.Subagent != "" && f.Subagent != "*" && r.Subagent != f.Subagent:
		case f.Runtime != "" && r.Runtime != f.Runtime:
		case !f.Since.IsZero() && r.At.Before(f.Since):
		case !f.Until.IsZero() && !r.At.Before(f.Until):
		default:
			out = append(out, r)
		}
	}
	return out
}

func (m *memStore) UsageSum(_ context.Context, f usage.UsageSumFilter) (usage.TokenCounts, int, error) {
	var t usage.TokenCounts
	rows := m.match(f)
	for _, r := range rows {
		t.Add(r.Tokens)
	}
	return t, len(rows), nil
}

func (m *memStore) UsageModel(_ context.Context, f usage.UsageSumFilter) (string, error) {
	var last usage.TokenUsage
	for _, r := range m.match(f) {
		if r.At.After(last.At) {
			last = r
		}
	}
	return last.Model, nil
}

type fakeBook map[string]session.DaemonSession

func (b fakeBook) ByHarness(id string) (session.DaemonSession, bool) {
	if s, ok := b[id]; ok {
		return s, true
	}
	for _, s := range b {
		if s.HarnessSession == id {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (b fakeBook) Get(id string) (session.DaemonSession, bool) {
	if s, ok := b[id]; ok {
		return s, true
	}
	for _, s := range b {
		if s.ID == id {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (b fakeBook) Unlinked(harness string, at time.Time, within time.Duration) []session.DaemonSession {
	var out []session.DaemonSession
	for _, s := range b {
		if s.Runtime != agent.RuntimeOrca || s.HarnessSession != "" || s.StartedAt == nil {
			continue
		}
		if !fakeHarnessSame(s.Harness, harness) {
			continue
		}
		d := s.StartedAt.Sub(at)
		if d < 0 {
			d = -d
		}
		if d > within {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(*out[j].StartedAt) {
			return out[i].StartedAt.Before(*out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (b fakeBook) OrcaByHarness(harnessSession string) (session.DaemonSession, bool) {
	if harnessSession == "" {
		return session.DaemonSession{}, false
	}
	var best session.DaemonSession
	found := false
	for _, s := range b {
		if s.Runtime != agent.RuntimeOrca || s.HarnessSession != harnessSession {
			continue
		}
		if !found || s.UpdatedAt.After(best.UpdatedAt) {
			best, found = s, true
		}
	}
	return best, found
}

func (b fakeBook) SetHarnessSession(id, harnessSession string) bool {
	for k, s := range b {
		if (s.ID == id || s.ID == "" && k == id) && s.HarnessSession == "" {
			s.HarnessSession = harnessSession
			b[k] = s
			return true
		}
	}
	return false
}

func fakeHarnessSame(a, b string) bool {
	if a == b {
		return true
	}
	return (a == "opencode" || a == "opencode2") && (b == "opencode" || b == "opencode2")
}

type fakeLedger map[string][]session.TicketSession

func (l fakeLedger) BySession() (map[string][]session.TicketSession, error) { return l, nil }

var (
	placeSession = regexp.MustCompile(`^(?:work|plan|refine|enhance|fix|review):([A-Za-z0-9][A-Za-z0-9_]*-\d+)`)
	placePath    = regexp.MustCompile(`/\.wt/([A-Za-z][A-Za-z0-9_]*-\d+)(?:/|$)`)
	placeBranch  = regexp.MustCompile(`(?:^|[/_])([A-Za-z][A-Za-z0-9]*-\d+)(?:$|[-_/])`)
)

// fakePlaces gives the key of the session key, of the worktree path, then of the branch.
type fakePlaces struct{}

func (fakePlaces) Item(h event.Hint) string {
	for _, c := range []struct {
		re *regexp.Regexp
		in string
	}{{placeSession, h.SessionKey}, {placePath, h.Path}, {placeBranch, h.Branch}} {
		if m := c.re.FindStringSubmatch(c.in); m != nil {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

type fakeLogins map[string]string

func (l fakeLogins) LoginAccount(harness, home string) (string, bool) {
	id, ok := l[harness+"/"+home]
	return id, ok
}

type rig struct {
	t          *testing.T
	root       string
	store      *memStore
	book       fakeBook
	ledger     fakeLedger
	places     *fakePlaces
	logins     fakeLogins
	clock      time.Time
	statePth   string
	codexHome  string
	ompHome    string
	openCodeDb string
}

func newRig(t *testing.T) *rig {
	dir := t.TempDir()
	return &rig{t: t, root: filepath.Join(dir, "projects"), store: &memStore{}, book: fakeBook{}, ledger: fakeLedger{},
		places: &fakePlaces{}, logins: fakeLogins{}, clock: now, statePth: filepath.Join(dir, "usage-state.json"),
		codexHome: filepath.Join(dir, "codex"), ompHome: filepath.Join(dir, "omp"), openCodeDb: filepath.Join(dir, "opencode")}
}

func (r *rig) transcripts() []TranscriptHome {
	return []TranscriptHome{{Harness: agentwire.Codex, Home: r.codexHome}, {Harness: agentwire.OMP, Home: r.ompHome},
		{Harness: agentwire.OpenCode2, Home: r.openCodeDb}}
}

func (r *rig) capture() *Capture { return r.captureWith(r.book) }

func (r *rig) captureWith(sessions SessionLookup) *Capture {
	return NewCapture(CaptureOptions{Store: r.store, Sessions: sessions, Ledger: r.ledger, Places: r.places, Logins: r.logins,
		Machine: "mini", Projects: r.root, StatePath: r.statePth, Transcripts: r.transcripts(), Backfill: 30 * 24 * time.Hour,
		Clock: func() time.Time { return r.clock }})
}

func line(session, id string, out int, at time.Time, cwd string) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "sessionId": session, "cwd": cwd, "gitBranch": "main",
		"timestamp": at.Format(time.RFC3339Nano),
		"message":   map[string]any{"id": id, "model": "claude-opus-4-7", "usage": map[string]any{"input_tokens": 1, "output_tokens": out}}})
	return string(b) + "\n"
}

// write appends lines to a transcript and sets its mtime.
func (r *rig) write(rel string, mtime time.Time, lines ...string) string {
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			r.t.Fatal(err)
		}
	}
	f.Close()
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) scan(c *Capture, backfill bool) {
	r.t.Helper()
	if err := c.scan(context.Background(), backfill, false); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) row(id string) usage.TokenUsage {
	r.t.Helper()
	u, ok := r.store.rows["claude:"+id]
	if !ok {
		r.t.Fatalf("no row %s in %d rows", id, len(r.store.rows))
	}
	return u
}

const sess = "s-1"

func ms(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, "2026-12-10T"+s+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func TestCaptureItemOrder(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	r.ledger[sess] = []session.TicketSession{
		{Key: "L-1", Session: sess, Role: "plan", At: at.Add(-time.Minute)},
		{Key: "L-2", Session: sess, Role: "work", At: at.Add(time.Minute)},
	}
	r.book[sess] = session.DaemonSession{Key: "work:B-3", Runtime: "orca", Profile: "main", Cwd: "/x/.wt/W-4/cli"}
	p := r.write("-p/"+sess+".jsonl", now.Add(-time.Hour),
		line(sess, "m1", 5, at, "/x/.wt/C-5/cli"),
		line(sess, "m2", 5, at.Add(2*time.Minute), "/x/.wt/C-5/cli"))
	c := r.capture()
	r.scan(c, false)
	if u := r.row("m1"); u.Item != "L-1" || u.Role != "plan" {
		t.Fatalf("the ledger record at the message time: %+v", u)
	}
	if u := r.row("m2"); u.Item != "L-2" || u.Role != "work" {
		t.Fatalf("the newer ledger record: %+v", u)
	}

	// The ledger has no record before the message: the book key wins over the cwd.
	r2 := newRig(t)
	r2.ledger[sess] = []session.TicketSession{{Key: "L-9", Session: sess, Role: "work", At: at.Add(time.Hour)}}
	r2.book[sess] = session.DaemonSession{Key: "work:B-3", Cwd: "/x/.wt/W-4/cli"}
	r2.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x/.wt/C-5/cli"))
	r2.scan(r2.capture(), false)
	if u := r2.row("m1"); u.Item != "B-3" || u.Role != "work" {
		t.Fatalf("the book key: %+v", u)
	}

	// No book session: the cwd gives the item.
	r3 := newRig(t)
	r3.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x/.wt/C-5/cli"))
	r3.scan(r3.capture(), false)
	if u := r3.row("m1"); u.Item != "C-5" || u.Project != "c" {
		t.Fatalf("the cwd: %+v", u)
	}
	_ = p
}

func TestCaptureTaskKeyWinsOverLedger(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	r.ledger[sess] = []session.TicketSession{{Key: "L-1", Session: sess, Role: "work", At: at.Add(-time.Minute)}}
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x"))
	sub := "-p/" + sess + "/subagents/agent-a1"
	r.write(sub+".jsonl", now.Add(-time.Hour), line(sess, "sm1", 7, at, "/x"))
	r.write(sub+".meta.json", now.Add(-time.Hour), `{"agentType":"general-purpose","description":"Implement T-77 the parser"}`)
	r.scan(r.capture(), false)
	u := r.row("sm1")
	if u.Item != "T-77" || u.Subagent != "a1" || u.SubagentType != "general-purpose" || u.Phase != usage.UsageWork || u.Role != "work" {
		t.Fatalf("%+v", u)
	}
	m := r.row("m1")
	if m.Item != "L-1" || m.Subagent != "" || m.Phase != usage.UsageOrchestration {
		t.Fatalf("a work session with a work subagent is orchestration: %+v", m)
	}
}

func TestCaptureBatchPlanGivesNoLedgerItem(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	r.ledger[sess] = []session.TicketSession{
		{Key: "A-1", Session: sess, Role: "plan", At: at.Add(-time.Minute)},
		{Key: "A-2", Session: sess, Role: "plan", At: at.Add(-time.Minute + 5*time.Millisecond)},
	}
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x"))
	r.scan(r.capture(), false)
	if u := r.row("m1"); u.Item != "" {
		t.Fatalf("%+v", u)
	}
}

func TestCaptureAccount(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	r.logins["claude/user"] = "acct-login"
	r.book["s-book"] = session.DaemonSession{Account: "acct-book", Runtime: "oversire", Profile: "main"}
	r.write("-p/s-book.jsonl", now.Add(-time.Hour), line("s-book", "b1", 5, at, "/x"))
	r.write("-p/s-free.jsonl", now.Add(-time.Hour), line("s-free", "f1", 5, at, "/x"))
	r.scan(r.capture(), false)
	if u := r.row("b1"); u.ObservedAccount != "acct-book" || u.Account != "" || u.Runtime != "oversire" || u.Agent != "main" {
		t.Fatalf("%+v", u)
	}
	if u := r.row("f1"); u.ObservedAccount != "acct-login" {
		t.Fatalf("a live read uses the login: %+v", u)
	}

	r2 := newRig(t)
	r2.logins["claude/user"] = "acct-login"
	r2.write("-p/s-free.jsonl", now.Add(-time.Hour), line("s-free", "f1", 5, at, "/x"))
	r2.scan(r2.capture(), true)
	if u := r2.row("f1"); u.ObservedAccount != "" {
		t.Fatalf("a backfill read has no account: %+v", u)
	}
}

func TestCaptureIdempotent(t *testing.T) {
	r := newRig(t)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, now.Add(-time.Hour), "/x"))
	r.scan(r.capture(), false)
	os.Remove(r.statePth)
	r.scan(r.capture(), false)
	if len(r.store.rows) != 1 {
		t.Fatal(len(r.store.rows))
	}
}

func TestCaptureResumesFromState(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	p := r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"), line(sess, "m2", 5, at, "/x"))
	r.scan(r.capture(), false)
	if len(r.store.rows) != 1 {
		t.Fatalf("the last message is held: %d rows", len(r.store.rows))
	}
	r.write("-p/"+sess+".jsonl", at.Add(time.Minute), line(sess, "m3", 5, at, "/x"))
	r.store.n = 0
	r.scan(r.capture(), false)
	if len(r.store.rows) != 2 {
		t.Fatalf("m2 is complete and m3 is held: %d rows", len(r.store.rows))
	}
	st, _ := os.Stat(p)
	var s captureState
	b, _ := os.ReadFile(r.statePth)
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	got := s.Transcripts["claude:"+sess]
	if got.Size != st.Size() || got.Cursor.Offset == 0 || got.Cursor.Offset > got.Size || len(got.Cursor.State) == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestCaptureMovesOldOffsets(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	p := r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"), line(sess, "m2", 6, at, "/x"))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	off := int64(len(line(sess, "m1", 5, at, "/x")))
	old := captureState{Files: map[string]fileState{p: {Offset: off, Size: int64(len(b)), ModTime: at}}, Backfilled: now.Add(-time.Hour)}
	oldJSON, _ := json.Marshal(old)
	if err := os.WriteFile(r.statePth, oldJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	r.ledger[sess] = []session.TicketSession{{Key: "L-1", Session: sess, Role: "work", At: at}}
	r.scan(r.capture(), false)
	if len(r.store.rows) != 2 {
		t.Fatalf("old offsets lost or repeated rows: %d", len(r.store.rows))
	}
	if r.store.rows["claude:m1"].Item != "L-1" || r.store.rows["claude:m2"].Item != "L-1" {
		t.Fatalf("rows %+v", r.store.rows)
	}
	var s captureState
	data, _ := os.ReadFile(r.statePth)
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Files) != 0 || len(s.Transcripts) != 1 {
		t.Fatalf("state was not migrated: files=%d transcripts=%d", len(s.Files), len(s.Transcripts))
	}
}

func TestCaptureBackfillSkipsOld(t *testing.T) {
	r := newRig(t)
	old := now.Add(-40 * 24 * time.Hour)
	r.write("-p/old.jsonl", old, line("old", "o1", 5, old, "/x"))
	r.write("-p/new.jsonl", now.Add(-time.Hour), line("new", "n1", 5, now.Add(-time.Hour), "/x"))
	c := r.capture()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- c.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(r.statePth)
		var s captureState
		if json.Unmarshal(b, &s) == nil && !s.Backfilled.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no backfill mark")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if len(r.store.rows) != 1 {
		t.Fatalf("%d rows", len(r.store.rows))
	}
	if _, ok := r.store.rows["claude:o1"]; ok {
		t.Fatal("an old file gives rows")
	}
	n := r.store.n
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { done <- c.Run(ctx2) }()
	time.Sleep(50 * time.Millisecond)
	cancel2()
	<-done
	if r.store.n != n {
		t.Fatal("a second backfill ran")
	}
}

func TestCaptureFinalAfterQuiet(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	r.clock = now
	r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"))
	c := r.capture()
	r.scan(c, false)
	if len(r.store.rows) != 0 {
		t.Fatal("the last message is held")
	}
	r.clock = now.Add(5 * time.Minute)
	r.scan(c, false)
	if len(r.store.rows) != 0 {
		t.Fatal("still not quiet")
	}
	r.clock = now.Add(11 * time.Minute)
	r.scan(c, false)
	if len(r.store.rows) != 1 {
		t.Fatalf("%d rows", len(r.store.rows))
	}
}

func TestCaptureNoItem(t *testing.T) {
	r := newRig(t)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, now.Add(-time.Hour), "/Users/me/misc"))
	r.scan(r.capture(), false)
	u := r.row("m1")
	if u.Item != "" || u.Project != "" || u.Repo != "/Users/me/misc" || u.Phase != usage.UsageOther {
		t.Fatalf("%+v", u)
	}
}

func TestCaptureReplacedFile(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	p := r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"), line(sess, "m2", 5, at, "/x"), line(sess, "m3", 5, at, "/x"))
	c := r.capture()
	r.scan(c, false)
	os.Remove(p)
	r.write("-p/"+sess+".jsonl", at.Add(time.Minute), line(sess, "m1", 5, at, "/x"), line(sess, "m9", 5, at, "/x"))
	r.clock = now.Add(time.Hour)
	r.scan(c, false)
	if len(r.store.rows) != 4 {
		t.Fatalf("%d rows", len(r.store.rows))
	}
	r.row("m9")
}

func TestCaptureSync(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"))
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", at, line(sess, "s1", 5, at, "/x"))
	c := r.capture()
	if err := c.Sync(context.Background(), sess, ""); err != nil {
		t.Fatal(err)
	}
	if len(r.store.rows) != 1 {
		t.Fatalf("only the main file is final: %d rows", len(r.store.rows))
	}
	r.row("m1")
	if err := c.Sync(context.Background(), sess, "*"); err != nil {
		t.Fatal(err)
	}
	if len(r.store.rows) != 2 {
		t.Fatalf("%d rows", len(r.store.rows))
	}
	if err := c.Sync(context.Background(), "no-such", "*"); err == nil {
		t.Fatal("no error for a missing session")
	}
}

func TestRepoOf(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, ".wt", "K-1", "cli", "sub")
	for _, d := range []string{cwd, filepath.Join(root, ".wt", "K-1", "cli", ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := repoOf(cwd), filepath.Join(root, ".wt", "K-1", "cli"); got != want {
		t.Fatal(got, want)
	}
	if got := repoOf(filepath.FromSlash("/plain/dir")); got != filepath.FromSlash("/plain/dir") {
		t.Fatal(got)
	}
}

func copyFixture(t *testing.T, r *rig, name, rel string, mtime time.Time) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "spans", name))
	if err != nil {
		t.Fatal(err)
	}
	return r.write(rel, mtime, string(b))
}

func (r *rig) span(id string) usage.AgentSpan {
	r.t.Helper()
	s, ok := r.store.spans[id]
	if !ok {
		r.t.Fatalf("no span %s in %d spans", id, len(r.store.spans))
	}
	return s
}

func TestSyncWritesTheSpansOfTheSession(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	copyFixture(t, r, "background_agent.jsonl", "-p/"+sess+".jsonl", at)
	copyFixture(t, r, "subagent.jsonl", "-p/"+sess+"/subagents/agent-a7.jsonl", at)
	r.write("-p/"+sess+"/subagents/agent-a7.meta.json", at, `{"agentType":"general-purpose","description":"Review","toolUseId":"toolu_bg"}`)
	plain := strings.NewReplacer("OVERSIRE-862", "the parser", "/w/.wt/oversire-862/", "/w/", "msg_s", "msg_t", "toolu_e1", "toolu_e2").
		Replace(readFixture(t, "subagent.jsonl"))
	r.write("-p/"+sess+"/subagents/agent-a8.jsonl", at, plain)
	c := r.capture()
	if err := c.Sync(context.Background(), sess, "*"); err != nil {
		t.Fatal(err)
	}
	m := r.span("claude:msg_1")
	if m.Machine != "mini" || m.Harness != "claude" || m.Session != sess || m.Source != usage.SpanTranscript || m.Kind != usage.SpanModel ||
		m.Item != "OVERSIRE-862" || m.Tie != usage.TieWorktree || m.Turn != 1 {
		t.Fatalf("%+v", m)
	}
	if w := r.span("claude:wait:n1"); w.Kind != usage.SpanSubagent || w.WaitsOn != "a7" {
		t.Fatalf("the wait names the subagent: %+v", w)
	}
	if s := r.span("claude:msg_s1"); s.Subagent != "a7" || s.SubagentType != "general-purpose" || s.Item != "OVERSIRE-862" || s.Tie != usage.TiePrompt {
		t.Fatalf("the first prompt ties the subagent: %+v", s)
	}
	if s := r.span("claude:toolu_e2"); s.Subagent != "a8" || s.Item != "OVERSIRE-862" || s.Tie != usage.TieParent {
		t.Fatalf("no clue: the item of the main session: %+v", s)
	}
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "spans", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSpanRowsHoldNoText(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	const secret = "hunter2-s3cr3t"
	text := strings.NewReplacer("run the tests", "use the token "+secret, "cd cli && go test ./...", "TOKEN="+secret+" curl -u x:"+secret+" https://a/"+secret).
		Replace(readFixture(t, "model_tool.jsonl"))
	r.write("-p/"+sess+".jsonl", at, text)
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", at, strings.ReplaceAll(readFixture(t, "subagent.jsonl"), "Implement", secret))
	r.scan(r.capture(), true)
	if len(r.store.spans) < 4 {
		t.Fatalf("%d spans", len(r.store.spans))
	}
	if s := r.span("claude:toolu_1"); s.Kind != usage.SpanRemote || s.Name != "curl" {
		t.Fatalf("%+v", s)
	}
	b, _ := json.Marshal(r.store.spans)
	if strings.Contains(string(b), secret) {
		t.Fatalf("a span holds the text: %s", b)
	}
	state, _ := os.ReadFile(r.statePth)
	if strings.Contains(string(state), secret) {
		t.Fatalf("the state file holds the text: %s", state)
	}
}

func TestBackfillSpansOnce(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	p := copyFixture(t, r, "model_tool.jsonl", "-p/"+sess+".jsonl", at)
	r.scan(r.capture(), true)
	rows := len(r.store.rows)
	if rows == 0 || len(r.store.spans) == 0 {
		t.Fatal(rows, len(r.store.spans))
	}
	// The state of a daemon before the spans: the usage backfill ran, and the file has no span state.
	var s captureState
	b, _ := os.ReadFile(r.statePth)
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	_ = p
	s.Transcripts = nil
	s.Backfilled, s.SpansBackfilled = now.Add(-time.Hour), time.Time{}
	b, _ = json.Marshal(s)
	if err := os.WriteFile(r.statePth, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.store.spans = nil

	c := r.capture()
	run := func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- c.Run(ctx) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var st captureState
			b, _ := os.ReadFile(r.statePth)
			if json.Unmarshal(b, &st) == nil && !st.SpansBackfilled.IsZero() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no spans backfill mark")
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-done
	}
	run()
	if len(r.store.spans) != 3 || len(r.store.rows) != rows {
		t.Fatalf("%d spans, %d rows (was %d)", len(r.store.spans), len(r.store.rows), rows)
	}
	n := r.store.nSpan
	run()
	if r.store.nSpan != n {
		t.Fatal("a second run writes spans")
	}
}

func TestCaptureUsageRowGetsTheTie(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Hour)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x"))
	sub := "-p/" + sess + "/subagents/agent-a1"
	r.write(sub+".jsonl", now.Add(-time.Hour), line(sess, "sm1", 7, at, "/x"))
	r.write(sub+".meta.json", now.Add(-time.Hour), `{"agentType":"general-purpose","description":"Implement T-77 the parser"}`)
	r.scan(r.capture(), false)
	if u := r.row("sm1"); u.Item != "T-77" || u.Tie != usage.TieTask {
		t.Fatalf("%+v", u)
	}
	if u := r.row("m1"); u.Item != "" || u.Tie != "" {
		t.Fatalf("no clue gives no tie: %+v", u)
	}
}
