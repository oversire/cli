package views_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/signedfile"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

// linkedDesk gives the fake tracker for each account that is not the built-in one.
type linkedDesk struct {
	*vendorbook.Desk
	linked vendorbook.Adapter
}

func (d linkedDesk) Provider(ctx context.Context, id vendorbook.AccountID) (vendorbook.Adapter, error) {
	if id == builtintest.Account {
		return d.Desk.Provider(ctx, id)
	}
	return d.linked, nil
}

// builtinRig is a board on the ticket store of the daemon, with the real poller, docs and event store. Its rig.f is a
// linked tracker: rig.load puts its project on the board.
type builtinRig struct {
	*rig
	tracker builtintest.Tracker
	events  *usage.Events
	frames  atomic.Int64
	seen    int64         // the last row that changes gave
	cursor  func() string // of the live feed
	intake  string        // the key of the last intake item
	linked  *stepped      // the tracker of rig.f, as the board has it
	saved   *receipts
	late    atomic.Int64 // the clock of the board is this much ahead
}

func newBuiltinRig(t *testing.T, keys ...string) *builtinRig {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	adapter, registry, db, log := builtintest.Open(t, keys...)
	telemetry, err := corestore.Open(ctx, filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { telemetry.Close() })
	rows, err := usage.NewEvents(ctx, db, telemetry, time.Now)
	must(err)
	accounts, err := vendorbook.NewAccounts(ctx, vendorbook.Options{DB: db, Builtin: registry.Builtin(),
		Plan: func() vendorbook.Plan { return vendorbook.Plan{} }})
	must(err)
	desk := vendorbook.NewDesk(vendorbook.DeskOptions{Accounts: accounts, Providers: registry})
	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), time.Now)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	must(err)

	linked := adaptertest.NewFakeTracker()
	saved := &receipts{Store: tracker.New(db, log, dir, time.Now)}
	r := &builtinRig{rig: &rig{t: t, store: oplog, settings: set, f: linked, receipts: saved}, tracker: adapter, events: rows,
		saved: saved, linked: &stepped{FakeTracker: linked}}
	r.docs = poll.NewBook(poll.BookConfig{DB: telemetry, Changed: func(projects []string) {
		if len(projects) > 0 {
			r.board.Changed(projects...)
		}
		r.frames.Add(1)
	}})
	projects, err := adapter.Projects(ctx)
	must(err)
	plan := poll.Plan{TrackerEvery: 30 * time.Minute, ItemLimit: 100}
	var refs []sessionbook.ProjectRef
	for _, p := range projects {
		plan.Projects, refs = append(plan.Projects, poll.Project{Project: p}), append(refs, p.Ref)
	}
	cursors := vendorbook.OpenCursors(ctx, db)
	poller := poll.NewPoller(poll.PollerConfig{Registry: registry, Accounts: accounts.List, Desk: desk, Plan: func() poll.Plan { return plan },
		Docs: r.docs, Rows: rows, Cursors: cursors, Machine: device})
	refresh := func(ctx context.Context, vr vendorbook.VendorRefresh) (vendorbook.VendorRefreshAnswer, error) {
		vr.Wait = 30
		r.mu.Lock()
		r.reads = append(r.reads, vr)
		r.mu.Unlock()
		return poller.Refresh(ctx, vr)
	}
	r.writer = sessionbook.NewWriter(rows, nil, nil, "mbp", "fritz@example.com", nil)
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: linkedDesk{desk, r.linked}, Settings: set, Store: oplog, Rows: r.writer, Machine: device,
		Refresh: refresh, Now: func() time.Time { return time.Now().Add(time.Duration(r.late.Load())) }, StateChanges: rows.Log().StateChanges})
	r.actions(dir, time.Now)
	r.book.Add(work.NewEpicReads(r.board, r.rel, func() work.Signals { return work.Signals{} }).Actions()...)
	r.cursor = func() string { return string(cursors.Get("oversire/home")) }
	run, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = poller.Run(run) // it gives the error of the context
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	// The poller starts in its goroutine.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		answer, err := refresh(ctx, vendorbook.VendorRefresh{Projects: refs})
		if err == nil && answer.Done && len(answer.Failed) == 0 {
			return r
		}
		if time.Now().After(end) {
			t.Fatal(answer.Failed, err)
		}
	}
}

// do runs an action of a person, or of an agent with a name.
func (r *builtinRig) do(agent, id, args string) map[string]any {
	r.t.Helper()
	res, err := r.run(r.t.Context(), id, args, agent)
	if err != nil || res.Status != app.AppCallOK {
		r.t.Fatalf("%s %s: %s %s %v", id, args, res.Status, res.Summary, err)
	}
	var data map[string]any
	if res.Data != nil {
		if err := json.Unmarshal(res.Data, &data); err != nil {
			r.t.Fatal(err)
		}
	}
	return data
}

// view gives item.get with the full data.
func (r *builtinRig) view(key string) work.ItemView {
	r.t.Helper()
	raw, err := json.Marshal(r.do("", "item.get", fmt.Sprintf(`{"key":%q,"full":true}`, key)))
	var v work.ItemView
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

// changes gives the rows that are new since the last call, as "kind actor".
func (r *builtinRig) changes() []string {
	r.t.Helper()
	r.writer.Flush(r.t.Context())
	page, err := r.events.Log().Page(r.t.Context(), event.Query{After: r.seen, Limit: 500})
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, row := range page.Rows {
		r.seen = row.Seq
		out = append(out, row.Kind+" "+row.Actor.Name)
	}
	return out
}

// relations gives the relations of an item as "kind key done".
func (r *builtinRig) relations(key string) string {
	r.t.Helper()
	var out []string
	for _, x := range r.view(key).Relations {
		out = append(out, fmt.Sprintf("%s %s %v", x.Kind, x.Key, x.Done))
	}
	return strings.Join(out, ", ")
}

// png is the start of a PNG file: enough for the content type.
const png = "\x89PNG\r\n\x1a\n0000"

var builtinWrites = []struct {
	agent, id, args string
	rows            string // the rows of the change
}{
	{"", "item.create", `{"project":"ABC","title":"One"}`, "item.created"},
	{"claude s1", "item.setStatus", `{"key":"ABC-1","status":"In Progress"}`, "item.state_changed"},
	{"", "item.edit", `{"key":"ABC-1","title":"First","body":"Text."}`, "item.updated"},
	{"claude s1", "item.comment", `{"key":"ABC-1","body":"Done."}`, "comment.created"},
	{"", "item.link", `{"key":"ABC-1","url":"https://example.com/pr/1"}`, "item.link_added"},
	{"claude s1", "item.attach", `{"key":"ABC-1","name":"a.txt","data":"Ynl0ZXM="}`, "item.attachment_added"},
	{"", "epic.create", `{"project":"ABC","title":"Big work"}`, "epic.created"},
	{"claude s1", "epic.addItems", `{"epic":"Big work","keys":["ABC-1"]}`, "epic.item_added"},
	{"", "item.create", `{"project":"ABC","title":"Two"}`, "item.created"},
	{"claude s1", "item.relate", `{"key":"ABC-1","kind":"blockedBy","other":"ABC-2"}`, "item.updated"},
	{"", "intake.create", `{"project":"ABC","title":"Report"}`, "intake.created"},
	{"", "intake.accept", `{"project":"ABC","id":"$intake"}`, "intake.accepted"},
}

// write runs a write of builtinWrites. It puts the id of the last intake item into its args.
func (r *builtinRig) write(agent, id, args string) {
	r.t.Helper()
	data := r.do(agent, id, strings.ReplaceAll(args, "$intake", r.intake))
	if id == "intake.create" {
		r.intake = data["key"].(string)
	}
}

func TestOneRowForEachChange(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.changes()
	for _, w := range builtinWrites {
		r.write(w.agent, w.id, w.args)
		actor := "fritz@example.com"
		if w.agent != "" {
			actor = w.agent
		}
		if got := strings.Join(r.changes(), ", "); got != w.rows+" "+actor {
			t.Errorf("%s %s: rows %q, want %q", w.id, w.args, got, w.rows+" "+actor)
		}
	}
}

func TestBuiltinWriteSendsMirrorFrame(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	sent := func(what string, before int64) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); r.frames.Load() == before; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: no frame", what)
			}
		}
	}
	// The first poll of the live feed is the baseline: it has no events.
	for end := time.Now().Add(30 * time.Second); r.cursor() == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the live feed did not start")
		}
	}
	for _, w := range builtinWrites {
		before := r.frames.Load()
		r.write(w.agent, w.id, w.args)
		sent(w.id+" "+w.args, before)
	}
	// A write with no read after it comes by the live feed.
	item, err := r.board.Item("ABC-1")
	if err != nil {
		t.Fatal(err)
	}
	before := r.frames.Load()
	if err := r.tracker.Comment(t.Context(), item.Ref(), "From the store."); err != nil {
		t.Fatal(err)
	}
	sent("a comment with no read", before)
}

// acrossRig has ABC-1 and the free ABC-2 in the epic "Big work". ABC-1 waits on XYZ-1 of another project.
func acrossRig(t *testing.T) *builtinRig {
	r := newBuiltinRig(t, "ABC", "XYZ")
	r.do("", "item.create", `{"project":"ABC","title":"Blocked one"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Free one"}`)
	r.do("", "item.create", `{"project":"XYZ","title":"Blocker"}`)
	r.do("", "epic.create", `{"project":"ABC","title":"Big work"}`)
	r.do("", "epic.addItems", `{"epic":"Big work","keys":["ABC-1","ABC-2"]}`)
	r.do("", "item.relate", `{"key":"ABC-1","kind":"blockedBy","other":"XYZ-1"}`)
	return r
}

// read gives the data of a read as JSON text.
func (r *builtinRig) read(id, args string) string {
	r.t.Helper()
	res, err := r.run(r.t.Context(), id, args, "")
	if err != nil || res.Status != app.AppCallOK {
		r.t.Fatalf("%s %s: %s %s %v", id, args, res.Status, res.Summary, err)
	}
	return string(res.Data)
}

// freed checks a read while XYZ-1 is open, then after it is done.
func (r *builtinRig) freed(id, args, open, done string) {
	r.t.Helper()
	if got := r.read(id, args); !strings.Contains(got, open) {
		r.t.Errorf("%s with an open blocker: %s has no %s", id, got, open)
	}
	r.do("", "item.setStatus", `{"key":"XYZ-1","status":"Done"}`)
	if got := r.read(id, args); !strings.Contains(got, done) {
		r.t.Errorf("%s with a done blocker: %s has no %s", id, got, done)
	}
	r.do("", "item.setStatus", `{"key":"XYZ-1","status":"Todo"}`)
}

func TestRelateRefreshesBothProjects(t *testing.T) {
	r := acrossRig(t)
	if a, b := r.relations("ABC-1"), r.relations("XYZ-1"); a != "blockedBy XYZ-1 false" || b != "blocks ABC-1 false" {
		t.Errorf("relations = %q and %q", a, b)
	}
}

func TestItemViewRelationDoneOtherProject(t *testing.T) {
	r := acrossRig(t)
	r.do("", "item.setStatus", `{"key":"XYZ-1","status":"Done"}`)
	if got := r.relations("ABC-1"); got != "blockedBy XYZ-1 true" {
		t.Errorf("the relation of a done item = %q", got)
	}
}

func TestPlanExternalBlocker(t *testing.T) {
	r := acrossRig(t)
	r.freed("epic.plan", `{"epic":"Big work"}`, `"waitsOn":["XYZ-1"]`, `"critical":["ABC-1","ABC-2"]`)
	r.freed("epic.scope", `{"epic":"Big work"}`, `"external":["XYZ-1"]`, `"external":[]`)
}

func TestEpicNextOtherProject(t *testing.T) {
	r := acrossRig(t)
	// The list takes the relations that are loaded. It reads none itself.
	if err := r.rel.Load(t.Context(), []string{"ABC-1", "ABC-2"}); err != nil {
		t.Fatal(err)
	}
	r.freed("epic.list", `{"project":"ABC"}`, `"next":["ABC-2"]`, `"next":["ABC-1","ABC-2"]`)
}

func TestContextBlockerOtherProject(t *testing.T) {
	r := acrossRig(t)
	addContext(r.rig, contextFacts{})
	r.freed("work.context", `{"key":"ABC-1"}`, `"blockers":["XYZ-1"]`, `"blockers":[]`)
}

func TestBuiltinCategories(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	for word, status := range map[string]string{"review": "Needs Review", "blocked": "Blocked", "done": "Done", "todo": "Todo",
		"progress": "In Progress"} {
		r.do("", "item.setStatus", fmt.Sprintf(`{"key":"ABC-1","status":%q}`, word))
		if got := r.view("ABC-1").Status; got != status {
			t.Errorf("%s gives %q, want %q", word, got, status)
		}
	}
}

func TestItemListOfEpic(t *testing.T) {
	r := acrossRig(t)
	// A closed member, with a link to and from an item out of the epic.
	r.do("", "item.create", `{"project":"ABC","title":"Closed one"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Not a member"}`)
	r.do("", "epic.addItems", `{"epic":"Big work","keys":["ABC-3"]}`)
	for _, args := range []string{`{"key":"ABC-1","kind":"blockedBy","other":"ABC-3"}`, `{"key":"ABC-3","kind":"blocks","other":"ABC-4"}`} {
		r.do("", "item.relate", args)
	}
	r.do("", "item.setStatus", `{"key":"ABC-3","status":"Done"}`)
	r.changes() // the rows of the writes are in the log

	list := func(args string) map[string]work.ItemRow {
		t.Helper()
		var page work.ItemList
		if err := json.Unmarshal([]byte(r.read("item.list", args)), &page); err != nil {
			t.Fatal(err)
		}
		out := map[string]work.ItemRow{}
		for _, row := range page.Items {
			out[row.Key] = row
		}
		return out
	}
	facts := func(row work.ItemRow) string {
		return fmt.Sprint(row.DoneAt != "", row.BlockedBy, row.Blocks)
	}
	r.read("epic.show", `{"epic":"Big work","project":"ABC"}`) // it loads the links, as the page does
	got := list(`{"epic":"Big work","project":"ABC"}`)
	want := map[string]string{
		"ABC-1": "false [ABC-3 XYZ-1] []",
		"ABC-2": "false [] []",
		"ABC-3": "true [] [ABC-1 ABC-4]",
	}
	if len(got) != len(want) {
		t.Errorf("the members = %+v", got)
	}
	for key, w := range want {
		if have := facts(got[key]); have != w {
			t.Errorf("%s = %s, want %s", key, have, w)
		}
	}
	if have := facts(list(`{"project":"ABC"}`)["ABC-3"]); have != "false [] []" {
		t.Errorf("ABC-3 with no epic = %s", have)
	}
}

func TestCloseSubItems(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.do("", "item.create", `{"project":"ABC","title":"Parent"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Child","parent":"ABC-1"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Grandchild","parent":"ABC-2"}`)
	r.do("", "item.closeSubItems", `{"key":"ABC-1"}`)
	for _, key := range []string{"ABC-2", "ABC-3"} {
		if v := r.view(key); v.Status != "Done" || v.CommentCount != 1 {
			t.Errorf("%s: %s, %d comments", key, v.Status, v.CommentCount)
		}
	}
}

func TestCommentAgentKeepsRead(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	r.do("", "item.markRead", `{"key":"ABC-1"}`)
	r.do("claude s1", "item.comment", `{"key":"ABC-1","body":"Done."}`)
	v := r.view("ABC-1")
	if v.Unread || len(v.Comments) != 1 || v.Comments[0].Agent != "claude s1" || v.Comments[0].Author == "claude s1" {
		t.Errorf("unread %v, comments %+v", v.Unread, v.Comments)
	}
}

func TestBuiltinPicture(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	upload := func() string {
		t.Helper()
		data := r.do("", "item.attach", fmt.Sprintf(`{"key":"ABC-1","name":"a.png","mimeType":"image/png","data":%q}`,
			base64.StdEncoding.EncodeToString([]byte(png))))
		return data["id"].(string)
	}
	id := upload()
	mux := http.NewServeMux()
	for _, route := range webserver.NewImageRoutes(r.board, signedfile.New()).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			return fmt.Sprint(w.Code)
		}
		return w.Header().Get("Content-Type")
	}
	r.do("", "item.create", `{"project":"ABC","title":"Copy","body":"![shot](`+id+`)"}`)
	for path, want := range map[string]string{
		"/v1/item-images/" + id + "?key=ABC-1": "image/png", // an attachment
		"/v1/item-images/" + id + "?key=ABC-2": "image/png", // the same picture in the text of another item
		"/v1/item-images/none?key=ABC-1":       "404",
	} {
		if got := get(path); got != want {
			t.Errorf("%s = %s, want %s", path, got, want)
		}
	}
}

func TestShortIDSameID(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	made := r.do("", "epic.create", `{"project":"ABC","title":"Big work"}`)
	id, short := made["id"].(string), made["shortId"].(string)
	r.do("", "epic.update", `{"epic":"`+short+`","title":"Small work"}`)
	shown := r.do("", "epic.show", `{"epic":"`+short+`"}`)
	raw, _ := json.Marshal(shown)
	if !strings.HasSuffix(id, short) || !strings.Contains(string(raw), `"id":"`+id+`"`) || !strings.Contains(string(raw), "Small work") {
		t.Errorf("id %s, short %s, shown %s", id, short, raw)
	}
}

func TestRelateLinkedFromBothSides(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.load(time.Now())
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Two"}`)
	r.do("", "item.relate", `{"key":"FAKE-2","kind":"blocks","other":"ABC-1"}`)
	r.do("", "item.relate", `{"key":"ABC-2","kind":"blockedBy","other":"FAKE-2"}`)
	for key, want := range map[string]string{
		"ABC-1": "blockedBy FAKE-2 false", "ABC-2": "blockedBy FAKE-2 false",
		"FAKE-2": "blocks ABC-1 false, blocks ABC-2 false",
	} {
		if got := r.relations(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	// The linked tracker gets no write.
	item, err := r.board.Item("FAKE-2")
	if err != nil {
		t.Fatal(err)
	}
	if list, err := r.f.Relations(t.Context(), item.Ref()); err != nil || len(list) != 0 {
		t.Errorf("the linked tracker has %v, %v", list, err)
	}
	r.do("", "item.relate", `{"key":"FAKE-2","kind":"blocks","other":"ABC-1","remove":true}`)
	if a, b := r.relations("ABC-1"), r.relations("FAKE-2"); a != "" || b != "blocks ABC-2 false" {
		t.Errorf("after the remove: %q and %q", a, b)
	}
}

// An open linked blocker holds, a done one frees, and one that no loaded project has holds.
func TestLinkedBlockerStates(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.load(time.Now())
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	r.do("", "item.relate", `{"key":"ABC-1","kind":"blockedBy","other":"FAKE-2"}`)
	blockers := func() string {
		t.Helper()
		if err := r.rel.Load(t.Context(), []string{"ABC-1"}); err != nil {
			t.Fatal(err)
		}
		open, _ := r.board.Blockers(r.rel, "ABC-1")
		return strings.Join(open, " ")
	}
	if got := blockers(); got != "FAKE-2" {
		t.Errorf("an open blocker: %q", got)
	}
	r.do("", "item.setStatus", `{"key":"FAKE-2","status":"done"}`)
	r.load(time.Now())
	if got := blockers(); got != "" {
		t.Errorf("a done blocker: %q", got)
	}
	item, err := r.board.Item("ABC-1")
	if err != nil {
		t.Fatal(err)
	}
	away := sessionbook.ItemRef{ID: "gone", Key: "FAKE-99", Project: r.project().Ref}
	if err := r.tracker.(source.RelationManager).Relate(t.Context(), item.Ref(),
		source.RelationPatch{Add: []source.ItemRelation{{Kind: source.RelBlockedBy, Item: away}}}); err != nil {
		t.Fatal(err)
	}
	// The relation came with no write of the board, so a new list of relations reads it.
	r.rel.Forget("ABC-1")
	if got := blockers(); got != "FAKE-99" {
		t.Errorf("a blocker that is not loaded: %q", got)
	}
}

func TestAttachFiles(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	keeper := r.tracker.(source.BytesKeeper)
	put := func(content string) string {
		t.Helper()
		sha := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		if err := keeper.PutBytes(t.Context(), sha, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		return sha
	}
	one, two, large := put("one"), put("two"), put(strings.Repeat("0", 10<<20+1))
	files := func(shas ...string) string {
		var out []string
		for n, sha := range shas {
			out = append(out, fmt.Sprintf(`{"name":"f%d.txt","sha256":%q}`, n, sha))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	attached := func(key string) (out []string) {
		for _, a := range r.view(key).Attachments {
			out = append(out, a.Name)
		}
		return out
	}

	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	ids := r.do("", "item.attach", `{"key":"ABC-1","files":`+files(one, two, large)+`}`)["ids"].([]any)
	if got := attached("ABC-1"); len(ids) != 3 || ids[0] == "" || !slices.Equal(got, []string{"f0.txt", "f1.txt", "f2.txt"}) {
		t.Errorf("ids %v, files %v", ids, got)
	}
	for _, tc := range []struct{ args, summary string }{
		{`{"key":"ABC-1","files":` + files(strings.Repeat("0", 64)) + `}`, "OverSire does not have the bytes of f0.txt. Upload them first."},
		{`{"key":"ABC-1","name":"a","data":"aGk=","files":` + files(one) + `}`, "Give name and data, or files, not both."},
		{`{"key":"ABC-1"}`, "Give the file name."},
	} {
		if res, _ := r.call("item.attach", tc.args); res.Status != app.AppCallNotAllowed || res.Summary != tc.summary {
			t.Errorf("%s: %s %s", tc.args, res.Status, res.Summary)
		}
	}

	out := r.done("files-in-a-batch", named("a", "item.create", `{"project":"ABC","title":"Two"}`),
		call("item.attach", `{"key":"@a","files":`+files(one, two)+`}`))
	if got := attached(out.Results[0].Key); !slices.Equal(got, []string{"f0.txt", "f1.txt"}) {
		t.Errorf("files of the batch %v", got)
	}

	// A linked tracker gets the bytes, at most 10 MB in each file.
	r.load(now)
	if res, _ := r.call("item.attach", `{"key":"FAKE-1","files":`+files(one, large)+`}`); res.Summary != "f1.txt has 11 MB. The limit is 10 MB." {
		t.Errorf("a large file: %s %s", res.Status, res.Summary)
	}
	r.do("", "item.attach", `{"key":"FAKE-1","files":`+files(two)+`}`)
	item := r.item("FAKE-1")
	sent, err := r.f.Attachments(t.Context(), sessionbook.ItemRef{ID: item.ID})
	if err != nil || len(sent) != 1 || sent[0].Name != "f0.txt" || sent[0].Size != len("two") {
		t.Errorf("sent %+v, %v", sent, err)
	}
}

// One action that writes many items works alone and in a batch.
func TestBuiltinSubItems(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.do("", "item.create", `{"project":"ABC","title":"Parent"}`)
	r.do("", "item.create", `{"project":"ABC","title":"One","parent":"ABC-1"}`)
	r.do("", "item.create", `{"project":"ABC","title":"Two","parent":"ABC-2"}`)
	r.do("", "epic.create", `{"project":"ABC","title":"Big work"}`)
	all := func(what string, want func(work.ItemView) bool) {
		t.Helper()
		for _, key := range []string{"ABC-2", "ABC-3"} {
			if v := r.view(key); !want(v) {
				t.Errorf("%s: %s is %s in %q with %d comments", what, key, v.Status, v.Epic, len(v.Comments))
			}
		}
	}

	r.do("", "epic.addItems", `{"epic":"Big work","keys":["ABC-2","ABC-3"]}`)
	all("add", func(v work.ItemView) bool { return v.Epic != "" })
	r.do("", "item.setStatus", `{"key":"ABC-1","status":"done","subItems":true}`)
	all("status", func(v work.ItemView) bool { return v.Status == "Done" })
	r.do("", "item.setStatus", `{"key":"ABC-1","status":"todo","subItems":false}`)
	r.do("", "item.setStatus", `{"key":"ABC-2","status":"todo"}`)
	r.do("", "item.setStatus", `{"key":"ABC-3","status":"todo"}`)
	r.done("close-and-move", call("item.setStatus", `{"key":"ABC-1","status":"done","subItems":true}`),
		call("epic.removeItems", `{"project":"ABC","keys":["ABC-2","ABC-3"]}`))
	all("batch", func(v work.ItemView) bool { return v.Status == "Done" && v.Epic == "" })
	r.do("", "item.setStatus", `{"key":"ABC-2","status":"todo"}`)
	r.do("", "item.setStatus", `{"key":"ABC-3","status":"todo"}`)
	r.do("", "item.closeSubItems", `{"key":"ABC-1"}`)
	all("close", func(v work.ItemView) bool { return v.Status == "Done" && len(v.Comments) == 1 })
}

// oldRig has a built-in project with 400 closed items. The first items are older than all that the board loads: ABC-1
// with the sub-items ABC-2 and ABC-3, in the epic "Old work". The open ABC-4 relates to ABC-2.
func oldRig(t *testing.T) *builtinRig {
	r := newBuiltinRig(t, "ABC")
	addContext(r.rig, contextFacts{})
	r.book.Add(work.NewItemParts(r.board, func(string) []work.SessionFact { return nil }).Actions()...)
	for _, args := range []string{`"title":"Old parent"`, `"title":"Old child","parent":"ABC-1"`,
		`"title":"Old sibling","parent":"ABC-1"`, `"title":"Open one"`} {
		r.do("", "item.create", `{"project":"ABC",`+args+`}`)
	}
	r.do("", "epic.create", `{"project":"ABC","title":"Old work"}`)
	r.do("", "epic.addItems", `{"epic":"Old work","keys":["ABC-1","ABC-2"]}`)
	r.do("", "item.relate", `{"key":"ABC-4","kind":"relatesTo","other":"ABC-2"}`)
	r.do("", "item.comment", `{"key":"ABC-2","body":"From the start."}`)
	for _, key := range []string{"ABC-2", "ABC-3", "ABC-1"} {
		r.do("", "item.setStatus", `{"key":"`+key+`","status":"Done"}`)
	}
	open, err := r.board.Item("ABC-4")
	if err != nil {
		t.Fatal(err)
	}
	project := open.Project.Summary.Ref
	statuses, err := r.tracker.Statuses(t.Context(), project)
	done := slices.IndexFunc(statuses, func(o source.StatusOption) bool { return o.Name == "Done" })
	if err != nil || done < 0 {
		t.Fatal(statuses, err)
	}
	for n := range 400 {
		if _, err := r.tracker.Create(t.Context(), project, source.ItemDraft{Title: fmt.Sprintf("Closed %d", n),
			Status: statuses[done].ID}); err != nil {
			t.Fatal(err)
		}
	}
	r.do("", "item.comment", `{"key":"ABC-4","body":"The board reads the project again."}`)
	for len(r.changes()) > 0 {
	}
	if got := r.read("item.list", `{"group":"done","limit":1000}`); strings.Contains(got, `"ABC-2"`) {
		t.Fatal("the board loads ABC-2: the test shows nothing")
	}
	return r
}

// has checks that the data of a read has each part.
func (r *builtinRig) has(id, args string, parts ...string) {
	r.t.Helper()
	got := r.read(id, args)
	for _, part := range parts {
		if !strings.Contains(got, part) {
			r.t.Errorf("%s %s: no %s in %.2000s", id, args, part, got)
		}
	}
}

func TestOldBuiltinItem(t *testing.T) {
	t.Parallel()
	r := oldRig(t)

	child := r.view("ABC-2")
	got := fmt.Sprint(child.Title, child.Status, child.Parent, child.ParentInfo.Title, len(child.Siblings), len(child.Comments), child.Epic != "")
	if want := fmt.Sprint("Old child", "Done", "ABC-1", "Old parent", 2, 1, true); got != want {
		t.Errorf("ABC-2 = %s, want %s", got, want)
	}
	if rel := child.Relations; len(rel) != 1 || rel[0].Key != "ABC-4" || rel[0].Title != "Open one" || len(child.Notes) > 0 {
		t.Errorf("the relations of ABC-2 = %+v %v", rel, child.Notes)
	}
	if rel := r.view("ABC-4").Relations; len(rel) != 1 || rel[0].Title != "Old child" || !rel[0].Done {
		t.Errorf("the relations of ABC-4 = %+v", rel)
	}
	parent := r.view("ABC-1")
	if subs := parent.SubItems; len(subs) != 2 || subs[0].Title != "Old child" || !subs[1].Done || parent.SubDone != 2 {
		t.Errorf("the sub-items of ABC-1 = %+v, %d done", subs, parent.SubDone)
	}
	r.has("epic.show", `{"epic":"Old work"}`, `"key":"ABC-1","state":"done","status":"Done","title":"Old parent"`,
		`"title":"Old child"`)
	r.has("work.context", `{"key":"ABC-2"}`, `"title":"Old child"`, `"Open one"`)
	r.has("item.history", `{"key":"ABC-3"}`, `"itemKey":"ABC-3"`)
	r.has("item.markdown", `{"keys":["ABC-1","ABC-3","ABC-999"]}`, `"missing":["ABC-999"]`, "Old parent", "Old sibling")
	ups := work.NewCatchUps(r.board, work.CatchUpDeps{
		Rows:      func(context.Context, event.EventQuery) (event.EventPage, error) { return event.EventPage{}, nil },
		NotPushed: func(context.Context) []work.NotPushed { return nil },
		Status:    func(string) *work.CatchStatus { return nil },
		AI:        &fakeAI{},
		Outputs:   ai.NewOutputs(fleet.NewCollection[ai.AIOutput](r.store, "ai-outputs", device), time.Now),
	})
	if up, err := ups.CatchUp(t.Context(), "abc-1"); err != nil || len(up.Board) < 2 || !slices.ContainsFunc(up.Board, func(row work.CatchRow) bool { return row.Title == "Old child" }) {
		t.Errorf("the catch-up of ABC-1 = %+v %v", up.Board, err)
	}

	// The list of a named project, or of a time, has all closed items: the newest first, in pages.
	for args, want := range map[string]string{
		// The last ones can have the same millisecond. Then the title gives the order.
		`{"project":"ABC","group":"done","limit":1}`:                          `"title":"Closed 39`,
		`{"project":"ABC","group":"done","limit":2,"offset":401}`:             `"total":403`,
		`{"project":"ABC","group":"done","text":"old child"}`:                 `"parent":"ABC-1"`,
		`{"group":"done","updatedSince":"2000-01-01","limit":1,"offset":402}`: `"total":403`,
	} {
		r.has("item.list", args, want)
	}

	// Writes.
	r.do("", "item.comment", `{"key":"ABC-2","body":"One more."}`)
	if got := strings.Join(r.changes(), ", "); got != "comment.created fritz@example.com" {
		t.Errorf("the rows of the comment = %q", got)
	}
	if got := r.view("ABC-2").Comments; len(got) != 2 {
		t.Errorf("comments = %+v", got)
	}
	r.do("", "item.reopen", `{"key":"ABC-2"}`)
	if got, up := r.view("ABC-2").Status, r.view("ABC-1").SubDone; got != "In Progress" || up != 1 {
		t.Errorf("after reopen: %s, %d sub-items done", got, up)
	}
	r.has("item.list", `{"group":"progress"}`, `"ABC-2"`)
	r.do("", "item.archive", `{"key":"ABC-3"}`)
	if got := r.view("ABC-3").Title; got != "Old sibling" {
		t.Errorf("the archived item = %q", got)
	}
	r.do("", "item.archive", `{"key":"ABC-3","on":false}`)
	r.do("", "epic.addItems", `{"epic":"Old work","keys":["ABC-5"]}`)
	r.has("epic.show", `{"epic":"Old work"}`, `"title":"Closed 0"`)

	// A batch sees its own writes of old items: ABC-1 does not close with a sub-item that the batch opens.
	out := r.batch("old-items", []string{call("item.setStatus", `{"key":"ABC-2","status":"done"}`),
		call("item.setStatus", `{"key":"ABC-1","status":"todo"}`), call("item.setStatus", `{"key":"ABC-3","status":"todo"}`),
		call("item.setStatus", `{"key":"ABC-1","status":"done"}`)})
	if out.status == app.AppCallOK || !strings.Contains(fmt.Sprint(out), "ABC-1 has 1 open sub-item") {
		t.Errorf("the batch = %+v", out)
	}
}

// A call of a person for one old item of a linked tracker costs one read, and each other caller costs none.
func TestOldLinkedItemReads(t *testing.T) {
	t.Parallel()
	r := newBuiltinRig(t, "ABC")
	r.book.Add(work.NewItemParts(r.board, func(string) []work.SessionFact { return nil }).Actions()...)
	load := func() { r.loadClosed(time.Now(), 0) } // FAKE-1 is done, so the board does not have it
	// asked gives the reads of one item since the last call.
	asked := func() string {
		out := strings.Join(r.linked.asked, ", ")
		r.linked.asked = nil
		return out
	}
	load()
	if _, err := r.board.Item("FAKE-1"); err == nil || asked() != "" {
		t.Fatal("a call with no person reads the item", err)
	}

	r.has("item.get", `{"key":"FAKE-1","full":true}`, "Ship the fake")
	r.has("item.comments", `{"key":"FAKE-1"}`)
	r.has("item.history", `{"key":"FAKE-1"}`)
	r.has("item.get", `{"key":"fake-1"}`, "Ship the fake")
	if got := asked(); got != "item i1" {
		t.Errorf("the reads of one page = %q", got)
	}

	load() // the next read of the project drops it
	r.do("", "item.reopen", `{"key":"FAKE-1"}`)
	if got, status := asked(), r.rig.item("i1").StatusOptionID; got != "item i1" || status != "doing" {
		t.Errorf("a write: reads %q, status %s", got, status)
	}

	// An item that is new since the read is not in the index.
	load()
	made, err := r.f.Create(t.Context(), r.project().Ref, source.ItemDraft{Title: "New", Status: "done"})
	if err != nil {
		t.Fatal(err)
	}
	r.has("item.get", `{"key":"`+made.Key+`"}`, "New")
	if got := asked(); got != "key "+made.Key+", item "+made.ID {
		t.Errorf("a new item: %q", got)
	}

	load()
	for args, want := range map[string]string{`{"key":"FAKE-999"}`: "key FAKE-999", `{"key":"NOPE-1"}`: "",
		`{"keys":["FAKE-1"]}`: ""} {
		if _, err := r.run(t.Context(), "item.get", args, ""); err != nil {
			t.Fatal(err)
		}
		if got := asked(); got != want {
			t.Errorf("%s: reads %q, want %q", args, got, want)
		}
	}
}
