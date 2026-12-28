package artifact_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

// fakeApp takes the ticket links of the service in a test. fail is the number of calls that fail.
type fakeApp struct {
	mu    sync.Mutex
	calls []ticketCall
	fail  int
}

type ticketCall struct {
	Args  json.RawMessage
	Agent string
}

func (a *fakeApp) link(_ context.Context, agent, key, url, title string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	args, err := json.Marshal(map[string]string{"key": key, "url": url, "title": title})
	a.calls = append(a.calls, ticketCall{Args: args, Agent: agent})
	if a.fail > 0 {
		a.fail--
		return errors.New("the tracker does not answer")
	}
	return err
}

func (a *fakeApp) links() []ticketCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

// fakeEvents is the event writer of the daemon in a test.
type fakeEvents struct {
	db   *store.DB
	mu   sync.Mutex
	rows []event.Draft
	bad  []error
}

// newEventDB opens a new event database, to check the rows of fakeEvents.
func newEventDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := event.New(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

// AddSession keeps the row, and keeps the error when the daemon would drop the row.
func (e *fakeEvents) AddSession(_ context.Context, _ string, d event.Draft) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.write(d); err != nil {
		e.bad = append(e.bad, fmt.Errorf("%s: %w", d.Kind, err))
	}
	e.rows = append(e.rows, d)
}

// write writes the row with event.EmitNew, as the daemon does. The daemon also drops a row with no time or with
// a null payload, which EmitNew takes.
func (e *fakeEvents) write(d event.Draft) error {
	if d.At.IsZero() || string(d.Payload) == "null" {
		return fmt.Errorf("%s: no at, or a null payload", d.ID)
	}
	return e.db.Tx(context.Background(), func(tx *store.Tx) error {
		ctx := event.WithActor(tx.Context(), event.Actor{Type: d.ActorType, Name: d.Actor, Via: d.Via})
		_, err := event.EmitNew(tx.With(ctx), fakeKind{d.Kind, d.Payload},
			event.Subject{ID: d.ID, At: d.At, Item: d.Item, Parent: d.ParentItem, Summary: d.Summary})
		return err
	})
}

// fakeKind gives the kind and the payload of a draft to event.EmitNew.
type fakeKind struct {
	kind    string
	payload json.RawMessage
}

func (k fakeKind) Kind() string { return k.kind }

func (k fakeKind) MarshalJSON() ([]byte, error) { return json.Marshal(k.payload) }

// badRows gives the errors of the rows that the daemon would drop.
func (e *fakeEvents) badRows() []error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.bad)
}

func (e *fakeEvents) of(kind string) []event.Draft {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []event.Draft
	for _, r := range e.rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// catalogProblems tells why a row does not follow contract/schema/event-kinds.json. Empty when it does.
func catalogProblems(t *testing.T, d event.Draft) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Private    bool              `json:"private"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	i := 0
	for i < len(cat.Kinds) && cat.Kinds[i].Kind != d.Kind {
		i++
	}
	if i == len(cat.Kinds) {
		return []string{d.Kind + " is not in event-kinds.json"}
	}
	k := cat.Kinds[i]
	var out []string
	if !slices.Contains(k.ActorTypes, d.ActorType) || k.Private != d.Private || utf8.RuneCountInString(d.Summary) > event.MaxSummary {
		out = append(out, fmt.Sprintf("actor type %s, private %v, summary %q", d.ActorType, d.Private, d.Summary))
	}
	var payload map[string]json.RawMessage
	if len(d.Payload) > 4096 || len(d.Payload) > 0 && json.Unmarshal(d.Payload, &payload) != nil {
		out = append(out, fmt.Sprintf("the payload is not an object of 4096 bytes at most: %.100s", d.Payload))
	}
	for f := range payload {
		if _, ok := k.Payload.Properties[f]; !ok {
			out = append(out, "payload field "+f)
		}
	}
	for _, f := range k.Payload.Required {
		if _, ok := payload[f]; !ok {
			out = append(out, "payload needs "+f)
		}
	}
	return out
}

// fakeChanges counts the changes that the service tells.
type fakeChanges struct{ n atomic.Int64 }

func (f *fakeChanges) add()       { f.n.Add(1) }
func (f *fakeChanges) count() int { return int(f.n.Load()) }

// env is a service with its store, its host, its session book and the fakes.
type env struct {
	t        *testing.T
	root     string
	svc      *artifact.Service
	book     *session.Book
	app      *fakeApp
	events   *fakeEvents
	changes  *fakeChanges
	comments *artifact.CommentStore
	db       *store.DB
	sender   *fakeSender
	// now and onChange are the clock and the change function of the comment store.
	now      func() time.Time
	onChange func(artifact.CommentChange)
}

const webBase = "http://127.0.0.1:7690"

func ptr[T any](v T) *T { return &v }

// fakeSender types into a session that the asker can type into: an Orca pane with a terminal, or a session of the
// oversire runtime. It keeps each send. deliver does the send; nil does nothing.
type fakeSender struct {
	mu      sync.Mutex
	sent    []sentText
	deliver func(ctx context.Context, s session.DaemonSession, text string) error
}

// sentText is one text that the fake sender typed, and the session that got it.
type sentText struct {
	session session.DaemonSession
	text    string
}

func (f *fakeSender) CanSend(s session.DaemonSession) bool {
	return s.Runtime == agentdef.RuntimeOversire || s.Runtime == agentdef.RuntimeOrca && s.Terminal != ""
}

func (f *fakeSender) Deliver(ctx context.Context, s session.DaemonSession, text string) error {
	f.mu.Lock()
	f.sent = append(f.sent, sentText{s, text})
	f.mu.Unlock()
	if f.deliver != nil {
		return f.deliver(ctx, s, text)
	}
	return nil
}

// texts gives the texts that the sender typed, after n sends came in (5 s at most).
func (e *env) texts(n int) []string {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.sender.mu.Lock()
		out := make([]string, 0, len(e.sender.sent))
		for _, s := range e.sender.sent {
			out = append(out, s.text)
		}
		e.sender.mu.Unlock()
		if len(out) >= n {
			return out
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%d sends came in, want %d", len(out), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// await waits for cond to hold, for 5 s at most.
func await(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// clock gives the service and its store one clock that starts at t0. A goroutine can read it while the test moves it.
func (e *env) clock(t0 time.Time) *fakeClock {
	c := &fakeClock{}
	c.at.Store(t0.UnixNano())
	now := func() time.Time { return time.Unix(0, c.at.Load()).UTC() }
	e.svc.SetNow(now)
	e.svc.SetSnapshotNow(now)
	e.now = now
	return c
}

// fakeClock is the clock of a test.
type fakeClock struct{ at atomic.Int64 }

// advance moves the clock by d.
func (c *fakeClock) advance(d time.Duration) { c.at.Add(int64(d)) }

// openState opens a new core.db and copies the old files of <data>/artifacts into it, as a daemon does at its start.
func openState(t *testing.T, data string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := artifact.MoveState(context.Background(), data, db); err != nil {
		t.Fatal(err)
	}
	return db
}

// newService gives a service on root and db with no other part.
func newService(t *testing.T, root string, db *store.DB) *artifact.Service {
	t.Helper()
	comments := artifact.NewCommentStore(db, nil, nil)
	host, drafts, err := artifact.NewHost(root, artifact.HostParts{Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := artifact.NewService(artifact.Deps{DB: db, Root: root, Machine: "mbp", Store: drafts, Host: host, Web: func() string { return webBase }, Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func newEnv(t *testing.T, maxBytes int64) *env {
	t.Helper()
	root := t.TempDir()
	e := &env{t: t, root: root, app: &fakeApp{}, events: &fakeEvents{db: newEventDB(t)}, changes: &fakeChanges{}, book: session.NewBook("mbp", "", nil, nil), sender: &fakeSender{}, now: time.Now}
	e.onChange = func(ch artifact.CommentChange) { e.svc.CommentChanged(ch) }
	// The daemon drops a row that the event database refuses, so each test fails on such a row.
	t.Cleanup(func() {
		if bad := e.events.badRows(); len(bad) != 0 {
			t.Errorf("the daemon would drop these rows: %v", bad)
		}
	})
	e.db = openState(t, t.TempDir())
	e.comments = artifact.NewCommentStore(e.db, func() time.Time { return e.now() }, func(ch artifact.CommentChange) { e.onChange(ch) })
	pageData, err := artifact.NewPageData(e.db, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	host, store, err := artifact.NewHost(root, artifact.HostParts{Comments: e.comments,
		Handlers: map[artifacts.Capability]artifacts.Handler{artifacts.CapDB: pageData, artifacts.CapAssets: pageData.Assets(), artifacts.CapUser: artifact.User{Name: "Fritz"}},
		Allow: func(ctx context.Context, c artifacts.Cap) error {
			if e.svc == nil {
				return nil
			}
			return e.svc.AllowCap(ctx, c)
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.svc, err = artifact.NewService(artifact.Deps{DB: e.db, Root: root, Machine: "mbp", Store: store, Host: host, Web: func() string { return webBase }, Loopback: webBase,
		Link: e.app.link, Events: e.events, Changed: e.changes.add, MaxBytes: maxBytes, Sessions: e.book, Sender: e.sender, Comments: e.comments})
	if err != nil {
		t.Fatal(err)
	}
	// A test that needs a renderer gives a fake one. No test starts Chrome.
	e.svc.SetFindBrowser(func() (string, error) { return "", artifacts.ErrNoRenderer })
	return e
}

// bundle writes a bundle folder and gives its path.
func bundle(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const plainHTML = `<!doctype html><html><body><h1>Preview</h1></body></html>`
const claudeHTML = `<!doctype html><html><body><script>window.claude.ask("hi")</script></body></html>`
const trebiHTML = `<!doctype html><html><body><script src="/_t/trebi.js"></script></body></html>`

func (e *env) put(in artifact.ArtifactPut) artifact.ArtifactAnswer {
	e.t.Helper()
	ans, err := e.svc.Put(context.Background(), in)
	if err != nil {
		e.t.Fatal(err)
	}
	return ans
}

func TestPutAnswersStableLink(t *testing.T) {
	e := newEnv(t, 0)
	ans := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	rec, _ := e.svc.Book().ByName("ui-preview")
	stable := webBase + "/artifacts/" + rec.LinkToken
	if ans.Artifact.Copy == nil {
		t.Fatalf("the answer has no copy: %+v", ans.Artifact)
	}
	for _, c := range []artifact.ArtifactCopy{*ans.Artifact.Copy, rec.Copies["mac"]} {
		if c.URL != stable || c.State != artifact.ArtifactPublished {
			t.Fatalf("copy %+v", c)
		}
	}
	if ans.Next.Link != stable {
		t.Fatalf("next %+v", ans.Next)
	}
	for _, u := range []string{ans.Next.Link, ans.Artifact.Copy.URL, rec.Copies["mac"].URL} {
		if strings.Contains(u, "/h/") {
			t.Fatalf("a cap went out: %q", u)
		}
	}
}

func TestPublishMacWithNoTokenFails(t *testing.T) {
	rec := artifact.Record{ID: "no-token-7k2q", Name: "no-token", Target: "mac", UpdatedAt: time.Now().UTC()}
	copy := newEnv(t, 0).svc.PublishMac(&rec, 1)
	if copy.State != artifact.ArtifactFailed || copy.URL != "" || !strings.Contains(copy.Reason, "link token") {
		t.Fatalf("copy %+v", copy)
	}
}

func TestRowGivesStableMacLinkForStoredCap(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	rec, _ := e.svc.Book().ByName("ui-preview")
	// A record of an old daemon: a stored cap in the copy of This Mac and in the version.
	capURL := webBase + "/h/eyJhbGciOi.x.y/"
	rec.Copies["mac"] = artifact.ArtifactCopy{Target: "mac", State: artifact.ArtifactPublished, Version: 1, URL: capURL, At: rec.UpdatedAt}
	rec.Copies["claude:btd"] = artifact.ArtifactCopy{Target: "claude:btd", State: artifact.ArtifactPublished, Version: 1, URL: "https://claude.ai/public/artifacts/9f2c", At: rec.UpdatedAt}
	rec.Versions[0].Local = capURL
	if err := e.svc.Book().Put(rec); err != nil {
		t.Fatal(err)
	}
	stable := webBase + "/artifacts/" + rec.LinkToken
	page := e.svc.List(artifact.Filter{})
	if len(page.Artifacts) != 1 || page.Artifacts[0].Copy == nil || page.Artifacts[0].Copy.URL != stable {
		t.Fatalf("row %+v", page.Artifacts)
	}
	det, err := e.svc.Detail("ui-preview")
	if err != nil {
		t.Fatal(err)
	}
	if len(det.Versions) != 1 || det.Versions[0].Local != stable+"/v/1" {
		t.Fatalf("versions %+v", det.Versions)
	}
	copies := map[string]artifact.ArtifactCopy{}
	for _, c := range det.Copies {
		copies[c.Target] = c
	}
	if copies["mac"].URL != stable || copies["claude:btd"].URL != "https://claude.ai/public/artifacts/9f2c" {
		t.Fatalf("copies %+v", det.Copies)
	}
	// The record keeps its stored cap: the daemon makes the stable link at read time.
	got, _ := e.svc.Book().ByName("ui-preview")
	if got.Copies["mac"].URL != capURL || got.Versions[0].Local != capURL {
		t.Fatalf("the record changed: %+v", got)
	}
}

func TestExpiredContentLinkStaysStrict(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	rec, _ := e.svc.Book().ByName("ui-preview")
	// A cap of one nanosecond is past its expiry when the page reads it.
	l, err := e.svc.Host().Link(context.Background(), rec.ID, 1, "owner", time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, l.URL+"index.html", nil))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "link_expired") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPutStoresVersionsInOrder(t *testing.T) {
	e := newEnv(t, 0)
	one := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "claude s1"})
	two := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>v2</p>"}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "codex s2"})
	if one.Version != 1 || two.Version != 2 || two.Artifact.Latest != 2 || two.Artifact.Kind != "html" || two.Artifact.Tier != "A" {
		t.Fatalf("%+v %+v", one, two)
	}
	if one.Next.Next != "done" || one.Next.Link == "" || one.Next.Link != one.Artifact.Local {
		t.Fatalf("next %+v", one.Next)
	}
	if two.Artifact.Copy.State != artifact.ArtifactPublished || two.Artifact.Copy.Version != 2 {
		t.Fatalf("copy %+v", two.Artifact.Copy)
	}
	det, err := e.svc.Detail("ui-preview")
	if err != nil || len(det.Versions) != 2 || det.Versions[0].N != 2 || det.Versions[1].N != 1 || det.Versions[0].By != "codex s2" {
		t.Fatalf("%v %+v", err, det.Versions)
	}
	if det.Artifact.Path != filepath.Join(e.root, "store", det.Artifact.ID, "2") || det.Artifact.Machine != "mbp" {
		t.Fatalf("row %+v", det.Artifact)
	}
	book, err := artifact.OpenBook(e.db)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := book.ByName("ui-preview")
	if !ok || len(rec.Versions) != 2 || rec.LinkToken == "" || len(rec.LinkToken) != 32 {
		t.Fatalf("book %+v %v", rec, ok)
	}
	if page := e.svc.List(artifact.Filter{Ticket: "ACME-142"}); len(page.Artifacts) != 1 || page.Artifacts[0].Local != webBase+"/artifacts/"+rec.LinkToken {
		t.Fatalf("page %+v", page)
	}
}

func TestPutWithNoChangeMakesNoVersion(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "same-draft")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	first := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude", Tickets: []string{"ACME-142"}})
	before := len(e.events.rows)
	second := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude", Tickets: []string{"ACME-142"}})
	if first.Version != 1 || first.Unchanged || second.Version != 1 || !second.Unchanged {
		t.Fatalf("%+v %+v", first, second)
	}
	if second.Next.Next != "done" || second.Next.Link != first.Next.Link || second.Artifact.Latest != 1 || second.Artifact.Copy.Version != 1 {
		t.Fatalf("second %+v", second)
	}
	if got, _ := e.svc.Detail(out.Artifact.ID); len(got.Versions) != 1 {
		t.Fatalf("versions %+v", got.Versions)
	}
	if len(e.events.of("artifact.saved")) != 1 || len(e.events.rows) != before {
		t.Fatalf("the second put wrote an event: %+v", e.events.rows)
	}
	// An edit makes v2 as before.
	draftWrite(t, out.Draft, "index.html", plainHTML+"<p>An edit.</p>")
	if third := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"}); third.Version != 2 || third.Unchanged {
		t.Fatalf("third %+v", third)
	}
}

// TestPutDirWithNoChangeMakesNoVersion: the same with a folder. The draft still gets the files
// of the newest version.
func TestPutDirWithNoChangeMakesNoVersion(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "same-folder")
	dir := bundle(t, map[string]string{"index.html": plainHTML})
	if first := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Dir: dir, Agent: "claude"}); first.Version != 1 {
		t.Fatalf("first %+v", first)
	}
	if err := os.RemoveAll(out.Draft); err != nil {
		t.Fatal(err)
	}
	second := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Dir: dir, Agent: "claude"})
	if second.Version != 1 || !second.Unchanged || second.Next.Next != "done" {
		t.Fatalf("second %+v", second)
	}
	if raw, err := os.ReadFile(filepath.Join(out.Draft, "index.html")); err != nil || string(raw) != plainHTML {
		t.Fatalf("the draft lost the files of the newest version: %q %v", raw, err)
	}
	if rows := e.events.of("artifact.saved"); len(rows) != 1 {
		t.Fatalf("saved rows %+v", rows)
	}
}

// TestUnchangedPutKeepsPublishedCopy: a put with no change writes no publish event when the copy
// is published and holds the newest version. A refused copy is published again, so a retry
// still works.
func TestUnchangedPutKeepsPublishedCopy(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{"index.html": plainHTML})
	e.put(artifact.ArtifactPut{Dir: dir, Name: "plain", Tickets: []string{"ACME-142"}})
	before := len(e.events.rows)
	again := e.put(artifact.ArtifactPut{Dir: dir, Name: "plain", Tickets: []string{"ACME-142"}})
	if !again.Unchanged || again.Next.Next != "done" || again.Next.Link != again.Artifact.Local || again.Artifact.Copy.State != artifact.ArtifactPublished {
		t.Fatalf("again %+v", again)
	}
	if len(e.events.rows) != before {
		t.Fatalf("the plain repeat wrote an event: %+v", e.events.rows)
	}
	if links := e.app.links(); len(links) != 1 {
		t.Fatalf("the plain repeat wrote the link of the ticket again: %+v", links)
	}
	// A refused copy is published again: the retry answers refused and writes artifact.refused.
	bad := bundle(t, map[string]string{"index.html": claudeHTML})
	e.put(artifact.ArtifactPut{Dir: bad, Name: "refused-page"})
	retry := e.put(artifact.ArtifactPut{Dir: bad, Name: "refused-page"})
	if !retry.Unchanged || retry.Version != 1 || retry.Next.Next != "refused" || retry.Artifact.Copy.State != artifact.ArtifactRefused {
		t.Fatalf("retry %+v", retry)
	}
	if n := len(e.events.of("artifact.refused")); n != 2 {
		t.Fatalf("refused rows %d", n)
	}
	if got, err := e.svc.Detail("refused-page"); err != nil || len(got.Versions) != 1 {
		t.Fatalf("%v versions %+v", err, got.Versions)
	}
}

func TestPutRefusedKeepsTheVersion(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, To: "mac"})
	ans := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": claudeHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	if ans.Next.Next != "refused" || !strings.Contains(ans.Next.Reason, "claude.use") {
		t.Fatalf("next %+v", ans.Next)
	}
	if ans.Artifact.Copy.State != artifact.ArtifactRefused || ans.Artifact.Copy.Version != 2 || ans.Artifact.Target != "mac" || ans.Artifact.Latest != 2 {
		t.Fatalf("row %+v", ans.Artifact)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Target != "mac" || len(rec.Versions) != 2 || rec.Copies["mac"].State != artifact.ArtifactRefused {
		t.Fatalf("record %+v", rec)
	}
	if got := len(e.events.of("artifact.refused")); got != 1 {
		t.Fatalf("refused rows %d", got)
	}
	// The next plain version publishes again, and the target is still This Mac.
	again := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	if again.Next.Next != "done" || again.Artifact.Target != "mac" || again.Artifact.Copy.State != artifact.ArtifactPublished {
		t.Fatalf("again %+v", again)
	}
}

func TestPutNotABundleStoresNothing(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	_, err := e.svc.Put(context.Background(), artifact.ArtifactPut{Dir: dir, Tickets: []string{"ACME-142"}})
	var r *app.Refusal
	if err == nil || errors.As(err, &r) || !strings.Contains(err.Error(), "index.html") {
		t.Fatalf("err %v", err)
	}
	if _, err := e.svc.Detail("a"); err == nil {
		t.Fatal("a record exists")
	}
	if _, err := e.svc.Detail("b.txt"); err == nil {
		t.Fatal("the folder was stored")
	}
	if len(e.events.rows) != 0 || e.changes.count() != 0 || len(e.app.links()) != 0 {
		t.Fatal("a failed put wrote something")
	}
}

// TestPutReturnsCheckWarnings: the answer of a put has the warnings of the check of the bundle. They do
// not refuse the put: the version is saved. A bundle with no warning has no warnings in its answer.
func TestPutReturnsCheckWarnings(t *testing.T) {
	e := newEnv(t, 0)
	canvas := map[string]string{
		"trebi.json":  `{"type":"canvas"}`,
		"canvas.json": `{"v":3,"title":"Flow","boards":{"b.html":{"x":0,"y":0,"w":400,"h":300}},"order":["b.html"],"notes":{"p":{"x":10,"y":10,"kind":"pen","points":[[0,0],[1,1]]}}}`,
		"b.html":      plainHTML,
	}
	ans := e.put(artifact.ArtifactPut{Dir: bundle(t, canvas), Name: "flow", Tickets: []string{"ACME-142"}})
	// No board has a data-oid, so the check says that a comment cannot follow an element to the next version.
	noOID := "canvas.boards: no element has data-oid; a comment cannot follow an element to the next version"
	if len(ans.Warnings) != 2 || ans.Warnings[0] != "canvas.notes.p: a pen note is not drawn" || ans.Warnings[1] != noOID {
		t.Fatalf("warnings %q", ans.Warnings)
	}
	if ans.Version != 1 || ans.Next.Next != "done" || ans.Artifact.Kind != "canvas" || ans.Artifact.Copy.State != artifact.ArtifactPublished {
		t.Fatalf("answer %+v", ans)
	}
	det, err := e.svc.Detail("flow")
	if err != nil || len(det.Versions) != 1 || det.Versions[0].N != 1 || det.Artifact.Path != filepath.Join(e.root, "store", det.Artifact.ID, "1") {
		t.Fatalf("%v versions %+v path %q", err, det.Versions, det.Artifact.Path)
	}
	if _, err := os.Stat(filepath.Join(det.Artifact.Path, "canvas.json")); err != nil {
		t.Fatalf("the version is not in the store: %v", err)
	}
	raw, err := json.Marshal(ans)
	if err != nil || !strings.Contains(string(raw), `"warnings":["canvas.notes.p: a pen note is not drawn","`+noOID+`"]`) {
		t.Fatalf("%v %s", err, raw)
	}
	plain := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	raw, err = json.Marshal(plain)
	if err != nil || plain.Warnings != nil || strings.Contains(string(raw), "warnings") {
		t.Fatalf("%v warnings %q %s", err, plain.Warnings, raw)
	}
	// A board that runs a script and does not say that it is interactive gets the warning of the board.
	scripted := map[string]string{
		"trebi.json":  `{"type":"canvas"}`,
		"canvas.json": `{"v":3,"title":"Try","boards":{"t.html":{"x":0,"y":0,"w":400,"h":300}},"order":["t.html"]}`,
		"t.html":      `<!doctype html><html><body><button data-oid="go">Go</button><script>document.querySelector("button").onclick = () => {};</script></body></html>`,
	}
	ans = e.put(artifact.ArtifactPut{Dir: bundle(t, scripted), Name: "try", Tickets: []string{"ACME-142"}})
	want := `t.html: the board has a script and no is_interactive. Set "is_interactive": true when its controls work.`
	if len(ans.Warnings) != 1 || ans.Warnings[0] != want || ans.Version != 1 {
		t.Fatalf("warnings %q, version %d", ans.Warnings, ans.Version)
	}
	// The same board with the flag gives no warning.
	scripted["canvas.json"] = `{"v":3,"title":"Try","boards":{"t.html":{"x":0,"y":0,"w":400,"h":300,"is_interactive":true}},"order":["t.html"]}`
	if ans = e.put(artifact.ArtifactPut{Dir: bundle(t, scripted), Name: "try"}); ans.Version != 2 || len(ans.Warnings) != 0 {
		t.Fatalf("warnings %q, version %d", ans.Warnings, ans.Version)
	}
}

func TestPutMacWritesTheTrackerLinkOnce(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "claude s1"})
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "claude s1"})
	links := e.app.links()
	if len(links) != 1 || links[0].Agent != "claude s1" {
		t.Fatalf("links %+v", links)
	}
	var args struct {
		Key   string `json:"key"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(links[0].Args, &args); err != nil || args.Key != "ACME-142" || args.Title != "Artifact ui-preview · This Mac" {
		t.Fatalf("%v %s", err, links[0].Args)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if args.URL != webBase+"/artifacts/"+rec.LinkToken || rec.Tracker["ACME-142"]["mac"] != args.URL {
		t.Fatalf("url %q record %+v", args.URL, rec.Tracker)
	}
}

func TestPutWithoutAppRetriesTheLink(t *testing.T) {
	e := newEnv(t, 0)
	e.app.fail = 1
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	rec, _ := e.svc.Book().ByName("ui-preview")
	if len(rec.Tracker["ACME-142"]) != 0 {
		t.Fatalf("a failed call kept the link %+v", rec.Tracker)
	}
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	rec, _ = e.svc.Book().ByName("ui-preview")
	if len(rec.Tracker["ACME-142"]) != 1 || len(e.app.links()) != 2 {
		t.Fatalf("tracker %+v calls %d", rec.Tracker, len(e.app.links()))
	}
}

func TestPutWritesEventsAndFrame(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Session: "s1", Harness: "claude", Agent: "claude s1"})
	saved := e.events.of("artifact.saved")
	published := e.events.of("artifact.published")
	if len(saved) != 1 || saved[0].ActorType != event.ActorAgent || saved[0].Actor != "claude s1" || saved[0].Session != "s1" || saved[0].Item != "ACME-142" || saved[0].Project != "ACME" || saved[0].Via != "cli" {
		t.Fatalf("saved %+v", saved)
	}
	if !strings.Contains(string(saved[0].Payload), `"tier":"A"`) || !strings.Contains(string(saved[0].Payload), `"version":1`) {
		t.Fatalf("payload %s", saved[0].Payload)
	}
	if len(published) != 1 || published[0].ActorType != event.ActorSystem || published[0].Actor != "mbp" || published[0].Via != "daemon" || published[0].Machine != "mbp" {
		t.Fatalf("published %+v", published)
	}
	if e.changes.count() != 1 {
		t.Fatalf("changes %d", e.changes.count())
	}
}

func TestPutRefusesBigFolder(t *testing.T) {
	e := newEnv(t, 16)
	_, err := e.svc.Put(context.Background(), artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Tickets: []string{"ACME-142"}})
	var r *app.Refusal
	if !errors.As(err, &r) || r.Kind != app.Invalid || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("err %v", err)
	}
	if _, ok := e.svc.Book().ByName("index-html"); ok {
		t.Fatal("the big folder was stored")
	}
}

func TestPutRefusesBadInput(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{"index.html": plainHTML})
	for name, in := range map[string]artifact.ArtifactPut{
		"ticket":   {Dir: dir, Tickets: []string{"nope"}},
		"target":   {Dir: dir, To: "cloud"},
		"relative": {Dir: "relative/preview"},
		"name":     {Dir: dir, Name: strings.Repeat("a", 65)},
		"missing":  {Dir: filepath.Join(dir, "nope")},
	} {
		_, err := e.svc.Put(context.Background(), in)
		var r *app.Refusal
		if !errors.As(err, &r) || r.Kind != app.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An app and the daemon of the home set the targets.
func TestTargetsPush(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetHome(func() string { return "nas" })
	mux := v1Mux(e)
	cases := []struct {
		name   string
		caller *webserver.Caller
		code   int
	}{
		{"member daemon", &webserver.Caller{DeviceID: "D3", Kind: string(fleet.DeviceDaemon), Machine: "mini"}, http.StatusForbidden},
		{"home daemon", &webserver.Caller{DeviceID: "D4", Kind: string(fleet.DeviceDaemon), Machine: "nas"}, http.StatusOK},
		{"paired cli", &webserver.Caller{DeviceID: "D2", Kind: string(fleet.DeviceCLI), Machine: "mba"}, http.StatusForbidden},
		{"loopback app", &webserver.Caller{DeviceID: "D1", Kind: string(fleet.DeviceApp), Loopback: true}, http.StatusOK},
		{"member app", &webserver.Caller{DeviceID: "D1", Kind: string(fleet.DeviceApp)}, http.StatusOK},
	}
	for _, c := range cases {
		body := `{"projects":{"ACME":"claude:btd"}}`
		r := httptest.NewRequest(http.MethodPut, "/v1/artifact-targets", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if c.caller != nil {
			r = r.WithContext(webserver.WithCaller(r.Context(), *c.caller))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
		if c.code == http.StatusOK {
			got := e.svc.Targets()
			if got.Projects["ACME"] != "claude:btd" {
				t.Errorf("%s: targets %+v", c.name, got)
			}
		}
	}
	// A new start reads the targets.
	if got := newService(t, e.root, e.db).Targets(); got.Projects["ACME"] != "claude:btd" {
		t.Fatalf("the targets after a start: %+v", got)
	}
	got := httptest.NewRecorder()
	v1Mux(e).ServeHTTP(got, httptest.NewRequest(http.MethodGet, "/v1/artifact-targets", nil))
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"claude:btd"`) {
		t.Fatalf("get %d %s", got.Code, got.Body)
	}
}

// A full disk left an empty targets.json, and the daemon did not start.
func TestStartWithDamagedTargets(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "cut": `{"projects":{"AC`} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			root := filepath.Join(data, "artifacts")
			file := filepath.Join(root, "targets.json")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			svc := newService(t, root, openState(t, data))
			if got := svc.Targets().Projects; got == nil || len(got) != 0 {
				t.Fatalf("targets %v", got)
			}
			if kept, err := os.ReadFile(file + ".bad"); err != nil || string(kept) != content {
				t.Fatalf("kept %q %v", kept, err)
			}
		})
	}
}

func TestPublishAgain(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	ans, err := e.svc.Publish(context.Background(), "ui-preview", "claude s1")
	if err != nil || ans.Version != 1 || ans.Next.Next != "done" || ans.Artifact.Copy.State != artifact.ArtifactPublished || len(ans.Artifact.Copy.URL) == 0 {
		t.Fatalf("%v %+v", err, ans)
	}
	if _, err := e.svc.Publish(context.Background(), "nope", ""); err == nil {
		t.Fatal("an unknown artifact published")
	}
}

// v1Mux routes the /v1 routes of the service through a mux, so the path values are set.
func v1Mux(e *env) *http.ServeMux {
	mux := http.NewServeMux()
	for _, rt := range webserver.NewArtifactRoutes(e.svc).Routes() {
		mux.Handle(rt.Pattern, rt.Handle)
	}
	return mux
}

func TestRoutes(t *testing.T) {
	e := newEnv(t, 0)
	routes := webserver.NewArtifactRoutes(e.svc).Routes()
	want := map[string]webserver.Access{
		"POST /v1/artifacts": webserver.HostOnly, "POST /v1/artifacts/put": webserver.HostOnly, "GET /v1/artifacts": webserver.Member, "GET /v1/artifacts/{id}": webserver.Member,
		"POST /v1/artifacts/{id}/publish": webserver.Member, "POST /v1/artifacts/{id}/snapshot": webserver.Member, "POST /v1/artifacts/{id}/export": webserver.Member,
		"POST /v1/artifacts/{id}/shares": webserver.Member, "GET /v1/artifacts/{id}/shares": webserver.Member,
		"POST /v1/artifacts/{id}/shares/{share}/revoke": webserver.Member,
		"GET /v1/artifacts/{id}/comments":               webserver.Member, "POST /v1/artifacts/{id}/comments": webserver.Member,
		"POST /v1/artifact-comments/{comment}/reply": webserver.Member, "POST /v1/artifact-comments/{comment}/resolve": webserver.Member,
		"GET /v1/artifact-comments/{comment}/crop": webserver.Member,
		"GET /v1/artifact-targets":                 webserver.Member, "PUT /v1/artifact-targets": webserver.Member,
		"POST /v1/artifacts/move":      webserver.Member,
		"POST /v1/artifacts/pull":      webserver.HostOnly,
		"POST /v1/artifacts/{id}/link": webserver.LoopbackOnly, "GET /v1/artifacts/pending": webserver.HostOnly,
		"POST /v1/artifacts/{id}/shared": webserver.Member, "POST /v1/artifacts/{id}/tickets": webserver.Member,
		"GET /v1/artifacts/{id}/session": webserver.Member, "POST /v1/artifacts/{id}/session": webserver.Member,
		"POST /v1/artifacts/{id}/systems": webserver.HostOnly, "GET /v1/artifact-settings": webserver.Member, "PUT /v1/artifact-settings": webserver.Member,
		"POST /v1/artifacts/{id}/feedback/wait": webserver.LoopbackOnly, "GET /v1/artifact-feedback": webserver.LoopbackOnly,
		"GET /v1/artifact-feedback/{batch}": webserver.LoopbackOnly,
	}
	if len(routes) != len(want) {
		t.Fatalf("routes %d", len(routes))
	}
	for _, r := range routes {
		if want[r.Pattern] != r.Access {
			t.Errorf("%s: %v", r.Pattern, r.Access)
		}
	}
	dir := bundle(t, map[string]string{"index.html": plainHTML})
	mux := v1Mux(e)
	body, _ := json.Marshal(artifact.ArtifactPut{Dir: dir, Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "cli"})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/artifacts/put", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(w, r)
	var ans artifact.ArtifactAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || w.Code != http.StatusOK || ans.Version != 1 {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	// The stable link serves the host page in place; an unknown token is a 404.
	rec, _ := e.svc.Book().ByName("ui-preview")
	web := webserver.NewArtifactRoutes(e.svc).Web()
	w = httptest.NewRecorder()
	web.ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+rec.LinkToken, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="trebi-host"`) {
		t.Fatalf("stable %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	web.ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/nope", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown token %d", w.Code)
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/v1/artifacts?item=ACME-142", nil)
	mux.ServeHTTP(w, r)
	var page artifact.ArtifactsPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].Name != "ui-preview" {
		t.Fatalf("%v %s", err, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifacts/nope", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("detail %d", w.Code)
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+rec.ID+"/publish", nil)
	r.Header.Set(app.AgentHeader, "cli")
	mux.ServeHTTP(w, r)
	ans = artifact.ArtifactAnswer{}
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || ans.Next.Next != "done" {
		t.Fatalf("%v %s", err, w.Body)
	}
	// Both snapshot routes answer. The draft holds the files of v1, so the snapshot has no change.
	for path, h := range map[string]http.Handler{"/v1/artifacts/" + rec.ID + "/snapshot": mux, "/artifacts/" + rec.LinkToken + "/snapshot": webserver.NewArtifactRoutes(e.svc).Web()} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
		ans = artifact.ArtifactAnswer{}
		if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || w.Code != http.StatusOK || !ans.Unchanged || ans.Version != 1 {
			t.Fatalf("%s: %d %v %s", path, w.Code, err, w.Body)
		}
	}
	// pending answers an empty list; link and shared refuse a copy that is not a Claude offer.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifacts/pending?session=s1", nil))
	var pending artifact.ArtifactPending
	if err := json.Unmarshal(w.Body.Bytes(), &pending); err != nil || w.Code != http.StatusOK || pending.Items == nil || len(pending.Items) != 0 {
		t.Fatalf("pending %d %v %s", w.Code, err, w.Body)
	}
	for path, code := range map[string]int{"/v1/artifacts/" + rec.ID + "/link": http.StatusConflict, "/v1/artifacts/" + rec.ID + "/shared": http.StatusConflict} {
		w = httptest.NewRecorder()
		r = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"claude":"9f2c","version":1}`))
		r.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, r)
		if w.Code != code {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

// TestPageDataThroughTheBridge saves a page that declares db and user: the page fits This Mac,
// the ready frame of the bridge gives db and user, and db.put and db.get work for the version
// and for the live draft, which share the data of the artifact (OVERSIRE-1007).
func TestPageDataThroughTheBridge(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{
		"trebi.json": `{"type":"app","entry":"index.html","capabilities":{"db":{"collections":{"tasks":{}}},"user":{}}}`,
		"index.html": trebiHTML,
	})
	out := e.put(artifact.ArtifactPut{Dir: dir, Name: "checklist"})
	if out.Artifact.Tier != "C" || out.Next.Next != "done" {
		t.Fatalf("the put gave tier %q and %+v", out.Artifact.Tier, out.Next)
	}
	rec, ok := e.svc.Book().Get(out.Artifact.ID)
	if !ok || !slices.Contains(rec.Capabilities, "db") || !slices.Contains(rec.Capabilities, "user") {
		t.Fatalf("the record keeps the capabilities %v", rec.Capabilities)
	}
	ctx := context.Background()
	bridge := e.svc.Host().Bridge()
	token := func(id string) string {
		link, err := e.svc.Host().Link(ctx, id, out.Version, "owner", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(strings.TrimPrefix(link.HostURL, "/h/"), "/")
	}
	cap := token(out.Artifact.ID)
	ready, err := bridge.Hello(ctx, cap, artifacts.Hello{V: artifacts.Protocol, Type: artifacts.FrameHello})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []artifacts.Capability{"db", "user", "downloads"} {
		if !slices.Contains(ready.Capabilities, c) {
			t.Errorf("the ready frame has no %s: %v", c, ready.Capabilities)
		}
	}
	if slices.Contains(ready.Capabilities, artifacts.CapAssets) || slices.Contains(ready.Capabilities, artifacts.CapComments) {
		t.Errorf("the ready frame gives a capability that the page does not declare: %v", ready.Capabilities)
	}
	call := func(tok string, r artifacts.Request) json.RawMessage {
		res, err := bridge.Call(ctx, tok, r)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Capability, r.Method, err)
		}
		return res.Result
	}
	put := call(cap, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "d1", Capability: artifacts.CapDB, Method: "put",
		Args: json.RawMessage(`{"collection":"tasks","key":"milk","doc":{"done":false}}`)})
	var stored artifacts.DBRecord
	if err := json.Unmarshal(put, &stored); err != nil || stored.Revision != 1 || stored.Key != "milk" {
		t.Fatalf("db.put gave %s, %v", put, err)
	}
	got := call(cap, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "d2", Capability: artifacts.CapDB, Method: "get",
		Args: json.RawMessage(`{"collection":"tasks","key":"milk"}`)})
	var res artifacts.DBGetResult
	if err := json.Unmarshal(got, &res); err != nil || res.Record == nil || string(res.Record.Doc) != `{"done":false}` {
		t.Fatalf("db.get gave %s, %v", got, err)
	}
	// The live draft shares the data of the artifact, and a share reader reads it.
	draft := token(out.Artifact.ID + artifact.DraftSuffix)
	got = call(draft, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "d3", Capability: artifacts.CapDB, Method: "get",
		Args: json.RawMessage(`{"collection":"tasks","key":"milk"}`)})
	if err := json.Unmarshal(got, &res); err != nil || res.Record == nil || res.Record.Revision != 1 {
		t.Fatalf("the draft reads %s, %v", got, err)
	}
	who := call(cap, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "u1", Capability: artifacts.CapUser, Method: "get"})
	if string(who) != `{"name":"Fritz","role":"owner"}` {
		t.Fatalf("user.get gave %s", who)
	}
	// A page that asks for a capability that This Mac does not serve fits in part.
	askDir := bundle(t, map[string]string{
		"trebi.json": `{"type":"app","entry":"index.html","capabilities":{"ask":{}}}`,
		"index.html": trebiHTML,
	})
	ask := e.put(artifact.ArtifactPut{Dir: askDir, Name: "asker"})
	if ask.Artifact.Copy.State != artifact.ArtifactPublished || !strings.Contains(ask.Artifact.Copy.Reason, "ask returns null.") {
		t.Fatalf("the ask page gave %+v", ask.Artifact.Copy)
	}
}
