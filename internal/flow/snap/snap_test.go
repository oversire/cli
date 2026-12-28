package snap_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/snap"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

var (
	fake = source.Project{Identifier: "FAKE", Title: "Fake project",
		Ref: session.ProjectRef{Account: vendorbook.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}}
	other = source.Project{Identifier: "WEB", Title: "Site",
		Ref: session.ProjectRef{Account: vendorbook.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p2", Key: "WEB"}}
)

// tracker is the fake tracker. It refuses the files of fail, and as none it takes no attachment.
type tracker struct {
	*adaptertest.FakeTracker
	fail     map[string]bool
	none     bool
	home     source.Tracker // the built-in tracker
	attached []string
	comments []string
}

func (t *tracker) Attach(ctx context.Context, i session.ItemRef, f source.Upload) (string, error) {
	if t.fail[f.Name] {
		return "", errors.New("the tracker is busy")
	}
	t.attached = append(t.attached, i.Key+" "+f.Name)
	return t.FakeTracker.Attach(ctx, i, f)
}

func (t *tracker) Comment(_ context.Context, i session.ItemRef, body string) error {
	t.comments = append(t.comments, i.Key+" "+body)
	return nil
}

type vendors struct{ t *tracker }

func (v vendors) Provider(_ context.Context, id vendorbook.AccountID) (vendorbook.Adapter, error) {
	if id == builtintest.Account {
		return v.t.home, nil
	}
	if v.t.none {
		return struct {
			source.Tracker
			source.IntakeCreator
		}{v.t.FakeTracker, v.t.FakeTracker}, nil
	}
	return v.t, nil
}

func (vendors) Name(string) string          { return "Fake" }
func (vendors) Emitted(string, string) bool { return false }

// desk is the sessions machine.
type desk struct {
	noFolder bool
	starts   []string // key and prompt
	sent     []session.SendPayload
}

func (*desk) Machine() string { return "mbp" }

func (d *desk) InCheckout(context.Context, source.ProjectSnapshot, string) (
	func(context.Context, string, string) (launch.Started, error), error) {
	if d.noFolder {
		return nil, webserver.NotAllowed("Set the folder of FAKE in the project settings.")
	}
	return func(_ context.Context, key, prompt string) (launch.Started, error) {
		d.starts = append(d.starts, key+" "+prompt)
		return launch.Started{}, nil
	}, nil
}

func (d *desk) Order(_ context.Context, _ string, p session.Payload, _ time.Duration) (*session.WorkOrderResult, error) {
	d.sent = append(d.sent, p.(session.SendPayload))
	return &session.WorkOrderResult{}, nil
}

type rig struct {
	t       *testing.T
	book    *snap.Book
	set     *settings.Book
	docs    *poll.Book
	tracker *tracker
	desk    *desk
	now     time.Time
	dir     string
	rows    []event.Draft
	url     string
	db      *corestore.DB
}

type rows struct{ r *rig }

func (w rows) Append(_ context.Context, d []event.Draft) ([]event.Record, error) {
	w.r.rows = append(w.r.rows, d...)
	return nil, nil
}

func (rows) Add(context.Context, event.Draft) {}

func newRig(t *testing.T) *rig {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	r := &rig{t: t, dir: filepath.Join(dir, "snaps"), desk: &desk{}, now: time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC),
		tracker: &tracker{FakeTracker: adaptertest.NewFakeTracker(), fail: map[string]bool{}}}
	clock := func() time.Time { return r.now }

	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	d := poll.NewBook(poll.BookConfig{DB: m, Now: clock})
	r.docs = d
	must(d.PutProject(t.Context(), source.TrackerRead{Summary: fake, FetchedAt: r.now, Intake: []source.IntakeItem{},
		Items: []source.Item{{ID: "i1", Key: "FAKE-1", Title: "Fix the door", URL: "https://x/FAKE-1"}}}, nil))
	must(d.PutProject(t.Context(), source.TrackerRead{Summary: other, FetchedAt: r.now}, nil))
	db := fleettest.DB(t, dir)
	r.db = db
	oplog := fleet.NewRecords(db, webserver.RecordShapes(), clock)
	r.set, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: rows{r}})
	must(err)

	writer := session.NewWriter(rows{r}, nil, nil, "mbp", "fritz", nil)
	board := work.NewBoard(work.Options{Docs: d, Vendors: vendors{r.tracker}, Settings: r.set, Rows: writer,
		Machine: func() string { return "mbp" }, Now: clock,
		Refresh: func(context.Context, vendorbook.VendorRefresh) (vendorbook.VendorRefreshAnswer, error) {
			return vendorbook.VendorRefreshAnswer{}, nil
		}})
	binder := binding.NewBinder(binding.Options{Index: binding.NewIndex("mbp", nil), Settings: r.set, Now: clock,
		Records: fleet.NewCollection[binding.WorktreeBinding](oplog, binding.CollectionWorktreeBindings, func() string { return "mbp" }),
		Rows:    func(context.Context, event.Actor, event.Draft) error { return nil }})
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	acts.Add(work.NewIntakeWrites(board, binder).Actions()...)
	acts.Add(work.NewItemWrites(board, work.NewRelations(board, filepath.Join(dir, "relations.json"))).Actions()...)

	r.book = snap.NewBook(snap.Options{Dir: r.dir, DB: db, Machine: "mbp", Board: board, Settings: r.set, Acts: acts, Desk: r.desk,
		Session: func(id string) (session.DaemonSession, bool) {
			return session.DaemonSession{ID: id, Runtime: "orca"}, id == "s1"
		},
		Rows: func(_ context.Context, _ string, d event.Draft) { r.rows = append(r.rows, d) }, Vendor: vendors{}.Name, Now: clock})
	mux := http.NewServeMux()
	for _, route := range webserver.SnapRoutes(r.book, "mbp", func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		if route.Access != webserver.Member {
			t.Errorf("%s: access %v", route.Pattern, route.Access)
		}
		// A browser that can only read and answer does not read the screenshots.
		if strings.HasPrefix(route.Pattern, "GET ") && !slices.Contains(webserver.WebRightsRoutes(), route.Pattern) {
			t.Errorf("%s needs full access", route.Pattern)
		}
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			route.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

// call calls a route. body is bytes as they are, else JSON. It reads a 2xx answer into out.
func (r *rig) call(method, path string, body, out any, agent ...string) (int, string) {
	r.t.Helper()
	raw, ok := body.([]byte)
	if !ok && body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			r.t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.url+path, bytes.NewReader(raw))
	if err != nil {
		r.t.Fatal(err)
	}
	if len(agent) > 0 {
		req.Header.Set(app.AgentHeader, agent[0])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	if res.StatusCode/100 == 2 && out != nil {
		if raw, ok := out.(*[]byte); ok {
			*raw = data
		} else if err := json.Unmarshal(data, out); err != nil {
			r.t.Fatal(err)
		}
	}
	return res.StatusCode, strings.TrimSpace(string(data))
}

// add uploads a gray picture of w by h pixels, one second after the call before it.
func (r *rig) add(w, h int, query url.Values) snap.SnapAdded {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	var added snap.SnapAdded
	if code, text := r.call("POST", "/v1/snaps/shots?"+query.Encode(), gray(r.t, w, h), &added); code != http.StatusCreated {
		r.t.Fatal(code, text)
	}
	return added
}

func (r *rig) basket(id string) snap.SnapBasket {
	r.t.Helper()
	var k snap.SnapBasket
	if code, text := r.call("GET", "/v1/snaps/"+id, nil, &k); code != http.StatusOK {
		r.t.Fatal(code, text)
	}
	return k
}

func files(key string, names ...string) (out []string) {
	for _, n := range names {
		out = append(out, key+" "+n)
	}
	return out
}

var grayColor = color.NRGBA{0x80, 0x80, 0x80, 0xFF}

func grayImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(grayColor), image.Point{}, draw.Src)
	return img
}

func gray(t *testing.T, w, h int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, grayImage(w, h)); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// header is the start of a PNG that says it has w by h pixels.
func header(w, h uint32) []byte {
	chunk := []byte("IHDR")
	chunk = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(chunk, w), h)
	chunk = append(chunk, 8, 6, 0, 0, 0)
	out := binary.BigEndian.AppendUint32([]byte("\x89PNG\r\n\x1a\n"), 13)
	return binary.BigEndian.AppendUint32(append(out, chunk...), crc32.ChecksumIEEE(chunk))
}

func TestSnapRoutes(t *testing.T) {
	r := newRig(t)
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, grayImage(20, 10), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
		code int
	}{
		{"text", []byte("hello"), http.StatusUnsupportedMediaType},
		{"a GIF", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00"), http.StatusUnsupportedMediaType},
		{"a cut PNG", header(10, 10), http.StatusUnsupportedMediaType},
		{"too many pixels", header(8000, 6000), http.StatusRequestEntityTooLarge},
		{"too many bytes", make([]byte, 20<<20+1), http.StatusRequestEntityTooLarge},
		{"a JPEG", photo.Bytes(), http.StatusCreated},
	} {
		if code, text := r.call("POST", "/v1/snaps/shots?project=web", tc.body, nil); code != tc.code {
			t.Errorf("%s: %d %s", tc.name, code, text)
		}
	}

	// The window names the project. With no window, the last used one takes the screenshot.
	changes := 0
	r.book.OnChange(func() { changes++ })
	first := r.add(400, 300, url.Values{"title": {"Board of the fake project"}, "app": {"Safari"}, "kind": {"window"}})
	second := r.add(40, 30, url.Values{})
	k := r.basket(first.Basket)
	if second.Basket != first.Basket || k.Project != "FAKE" || k.Why != snap.SnapFromWindow || len(k.Shots) != 2 ||
		k.Shots[0].Guess != "FAKE" || k.Shots[0].Kind != snap.SnapWindow || k.Shots[1].Kind != snap.SnapPaste {
		t.Fatalf("basket: %+v", k)
	}
	if n, err := r.book.Waiting(); n != 3 || err != nil || changes != 2 {
		t.Errorf("%d screenshots wait after %d changes: %v", n, changes, err)
	}
	var list snap.SnapList
	if r.call("GET", "/v1/snaps", nil, &list); len(list.Baskets) != 2 || list.Baskets[1].Project != "WEB" || list.Baskets[0].Text != "" {
		t.Errorf("list: %+v", list)
	}
	var data []byte
	if r.call("GET", "/v1/snaps/"+k.ID+"/shots/"+k.Shots[0].ID+"/image", nil, &data); !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Error("no PNG")
	}

	edit := snap.SnapSet{Revision: k.Revision, Project: "FAKE", Shots: []snap.SnapShotEdit{
		{ID: k.Shots[0].ID, Note: " Wrong total ", Crop: &snap.SnapRect{X: 100, Y: 100, W: 900, H: 100}, Marks: []snap.SnapMark{
			{Rect: snap.SnapRect{X: 90, Y: 150, W: 50, H: 100}, Note: "cut"}, {Rect: snap.SnapRect{X: 0, Y: 0, W: 50, H: 50}, Note: "out"}}}}}
	var saved snap.SnapBasket
	if code, text := r.call("PUT", "/v1/snaps/"+k.ID, edit, &saved); code != http.StatusOK {
		t.Fatal(code, text)
	}
	want := snap.SnapShot{Note: "Wrong total", Crop: &snap.SnapRect{X: 100, Y: 100, W: 300, H: 100},
		Marks: []snap.SnapMark{{Rect: snap.SnapRect{X: 100, Y: 150, W: 40, H: 50}, Note: "cut"}}}
	got := saved.Shots[0]
	if len(saved.Shots) != 1 || got.Note != want.Note || *got.Crop != *want.Crop || !slices.Equal(got.Marks, want.Marks) {
		t.Errorf("saved: %+v", saved.Shots)
	}
	for _, tc := range []struct {
		name, method, path string
		body               any
		code               int
	}{
		{"an old revision", "PUT", k.ID, edit, http.StatusConflict},
		{"an unknown shot", "PUT", k.ID, snap.SnapSet{Revision: saved.Revision, Project: "FAKE",
			Shots: []snap.SnapShotEdit{{ID: "nope"}}}, http.StatusBadRequest},
		{"a project with a basket", "PUT", k.ID, snap.SnapSet{Revision: saved.Revision, Project: "WEB"}, http.StatusConflict},
		{"a removed shot", "GET", k.ID + "/shots/" + k.Shots[1].ID + "/image", nil, http.StatusNotFound},
		{"a path", "GET", "%2e%2e", nil, http.StatusNotFound},
		{"remove", "DELETE", k.ID, nil, http.StatusOK},
		{"removed", "GET", k.ID, nil, http.StatusNotFound},
	} {
		if code, text := r.call(tc.method, "/v1/snaps/"+tc.path, tc.body, nil); code != tc.code {
			t.Errorf("%s: %d %s", tc.name, code, text)
		}
	}

	// A sent basket goes away after the days of the setting. An open one stays.
	sent := r.add(40, 30, url.Values{"project": {"FAKE"}})
	if code, text := r.call("POST", "/v1/snaps/"+sent.Basket+"/send", snap.SnapSend{To: settings.SnapToIntake}, nil); code != http.StatusOK {
		t.Fatal(code, text)
	}
	for _, tc := range []struct {
		days, left int
	}{{29, 2}, {31, 1}} {
		r.now = time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC).AddDate(0, 0, tc.days)
		if r.call("GET", "/v1/snaps", nil, &list); len(list.Baskets) != tc.left {
			t.Errorf("after %d days: %+v", tc.days, list.Baskets)
		}
	}
	for _, row := range r.rows {
		if problems := catalog(t).Problems(row); strings.HasPrefix(row.Kind, "snap.") && len(problems) > 0 {
			t.Error(problems)
		}
		if strings.Contains(row.Summary, "Board of") {
			t.Error("a window title in a summary: " + row.Summary)
		}
	}
}

func catalog(t *testing.T) event.Catalog {
	t.Helper()
	c, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSnapSend(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*rig)
		send  snap.SnapSend
		agent string
		code  int
		text  string // in the answer
		state snap.SnapState
		check func(*testing.T, *rig, snap.SnapBasket)
	}{
		{name: "an intake item", send: snap.SnapSend{To: settings.SnapToIntake}, agent: "claude", code: 200,
			text: "Made FAKE-", state: snap.SnapSent, check: func(t *testing.T, r *rig, k snap.SnapBasket) {
				if want := files(k.Key, "snap-1.png", "snap-1-clean.png", "snap-1-mark-1.png"); !slices.Equal(r.tracker.attached, want) {
					t.Errorf("attached: %v", r.tracker.attached)
				}
				if len(r.desk.starts) != 0 {
					t.Error("a session started")
				}
			}},
		{name: "the send mode starts an agent", code: 200, text: "A session started on it.", state: snap.SnapSent,
			check: func(t *testing.T, r *rig, k snap.SnapBasket) {
				dir := filepath.Join(r.dir, k.ID, "download")
				if len(r.desk.starts) != 1 || !strings.HasPrefix(r.desk.starts[0], k.Key+" Intake item "+k.Key) ||
					!strings.Contains(r.desk.starts[0], "(1 shots)") || !strings.Contains(r.desk.starts[0], "--out "+dir) ||
					strings.Contains(r.desk.starts[0], "\n") {
					t.Errorf("starts: %q", r.desk.starts)
				}
			}},
		{name: "no folder makes no item", setup: func(r *rig) { r.desk.noFolder = true }, send: snap.SnapSend{To: settings.SnapToAgent},
			code: 409, text: "Set the folder", state: snap.SnapOpen},
		{name: "an agent starts no session", send: snap.SnapSend{To: settings.SnapToAgent}, agent: "claude", code: 403, state: snap.SnapOpen},
		{name: "a tracker with no attachments", setup: func(r *rig) { r.tracker.none = true }, send: snap.SnapSend{To: settings.SnapToIntake},
			code: 409, text: "Fake cannot take attachments.", state: snap.SnapOpen},
		{name: "an item", send: snap.SnapSend{To: settings.SnapToItem, Key: "fake-1"}, code: 200, text: "Added 1 screenshot to FAKE-1.",
			state: snap.SnapSent, check: func(t *testing.T, r *rig, _ snap.SnapBasket) {
				if len(r.tracker.comments) != 1 || !strings.Contains(r.tracker.comments[0], "Wrong total") || len(r.tracker.attached) != 3 {
					t.Errorf("comments: %q, attached: %v", r.tracker.comments, r.tracker.attached)
				}
			}},
		{name: "an item with no key", send: snap.SnapSend{To: settings.SnapToItem}, code: 400, state: snap.SnapOpen},
		{name: "a session", send: snap.SnapSend{To: settings.SnapToSession, Session: "s1"}, code: 200, state: snap.SnapSent,
			check: func(t *testing.T, r *rig, k snap.SnapBasket) {
				path := filepath.Join(r.dir, k.ID, "send", "snap-1.png")
				if len(r.desk.sent) != 1 || r.desk.sent[0].Session.ID != "s1" || !strings.Contains(r.desk.sent[0].Text, path) ||
					strings.Contains(r.desk.sent[0].Text, "\n") {
					t.Errorf("sent: %+v", r.desk.sent)
				}
				if _, err := os.Stat(path); err != nil {
					t.Error(err)
				}
			}},
		{name: "a session of another machine", send: snap.SnapSend{To: settings.SnapToSession, Session: "s9"}, code: 409,
			text: "Only a session on mbp", state: snap.SnapOpen},
		{name: "a partial upload", setup: func(r *rig) { r.tracker.fail["snap-1-clean.png"] = true },
			send: snap.SnapSend{To: settings.SnapToItem, Key: "FAKE-1"}, code: 200, text: "1 files did not upload",
			state: snap.SnapPartial, check: func(t *testing.T, r *rig, k snap.SnapBasket) {
				// The second send uploads only the missing file, and adds no second comment.
				r.tracker.fail, r.tracker.attached = nil, nil
				var res snap.SnapSendResult
				code, text := r.call("POST", "/v1/snaps/"+k.ID+"/send", snap.SnapSend{}, &res)
				if code != 200 || res.Basket.State != snap.SnapSent || len(res.Basket.Missing) != 0 ||
					!slices.Equal(r.tracker.attached, files("FAKE-1", "snap-1-clean.png")) || len(r.tracker.comments) != 1 {
					t.Error(code, text, r.tracker.attached)
				}
				if code, _ := r.call("POST", "/v1/snaps/"+k.ID+"/send", snap.SnapSend{}, nil); code != http.StatusConflict {
					t.Error("a sent basket went again", code)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			added := r.add(400, 300, url.Values{"project": {"FAKE"}})
			k := r.basket(added.Basket)
			r.call("PUT", "/v1/snaps/"+k.ID, snap.SnapSet{Revision: k.Revision, Project: "FAKE", Shots: []snap.SnapShotEdit{
				{ID: added.Shot, Note: "Wrong total", Marks: []snap.SnapMark{{Rect: snap.SnapRect{X: 10, Y: 40, W: 20, H: 20}}}}}}, nil)
			if tc.setup != nil {
				tc.setup(r)
			}
			var agent []string
			if tc.agent != "" {
				agent = []string{tc.agent}
			}
			var res snap.SnapSendResult
			code, text := r.call("POST", "/v1/snaps/"+k.ID+"/send", tc.send, &res, agent...)
			if code != tc.code || !strings.Contains(text, tc.text) {
				t.Fatal(code, text)
			}
			k = r.basket(k.ID)
			if k.State != tc.state {
				t.Errorf("state %s", k.State)
			}
			var sent []event.Draft
			for _, row := range r.rows {
				if row.Kind == snap.KindSnapSent {
					sent = append(sent, row)
				}
			}
			if want := tc.state != snap.SnapOpen; want != (len(sent) == 1) {
				t.Errorf("rows: %d", len(sent))
			} else if want && (sent[0].Item != k.Key || len(catalog(t).Problems(sent[0])) > 0) {
				t.Errorf("row: %+v %v", sent[0], catalog(t).Problems(sent[0]))
			}
			if tc.check != nil {
				tc.check(t, r, k)
			}
		})
	}
}

// The built-in tracker takes a basket as each other tracker does.
func TestSendToBuiltin(t *testing.T) {
	home, _, _, _ := builtintest.Open(t, "APP")
	r := newRig(t)
	r.tracker.home = home
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	projects, err := home.Projects(t.Context())
	must(err)
	app := projects[0].Ref
	old, err := home.Create(t.Context(), app, source.ItemDraft{Title: "Fix the door"})
	must(err)
	items, err := home.Items(t.Context(), app, time.Time{}, 10)
	must(err)
	must(r.docs.PutProject(t.Context(), source.TrackerRead{Summary: projects[0], FetchedAt: r.now, Items: items,
		Intake: []source.IntakeItem{}}, nil))

	for _, req := range []snap.SnapSend{{To: settings.SnapToIntake}, {To: settings.SnapToItem, Key: old.Key}} {
		added := r.add(400, 300, url.Values{"project": {"APP"}})
		k := r.basket(added.Basket)
		r.call("PUT", "/v1/snaps/"+k.ID, snap.SnapSet{Revision: k.Revision, Project: "APP",
			Shots: []snap.SnapShotEdit{{ID: added.Shot, Note: "Wrong total"}}}, nil)
		var res snap.SnapSendResult
		if code, text := r.call("POST", "/v1/snaps/"+k.ID+"/send", req, &res); code != 200 || res.Basket.State != snap.SnapSent {
			t.Fatal(req.To, code, text)
		}
	}

	intake, err := home.(source.IntakeTriager).Intake(t.Context(), app)
	must(err)
	if len(intake) != 1 {
		t.Fatalf("intake: %+v", intake)
	}
	for _, id := range []string{intake[0].WorkItemID, old.ID} {
		files, err := home.(source.AttachmentReader).Attachments(t.Context(), session.ItemRef{Project: app, ID: id})
		must(err)
		if len(files) != 2 {
			t.Errorf("files of %s: %+v", id, files)
		}
	}
	comments, err := home.Comments(t.Context(), old)
	must(err)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "Wrong total") {
		t.Errorf("comments: %+v", comments)
	}
}

// A send that stops at a picture keeps its target, so no later send makes a second item or comment.
func TestSendKeepsTheTarget(t *testing.T) {
	for _, send := range []snap.SnapSend{{To: settings.SnapToIntake}, {To: settings.SnapToItem, Key: "FAKE-1"}} {
		t.Run(string(send.To), func(t *testing.T) {
			r := newRig(t)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			made := func() int {
				intake, err := r.tracker.Intake(t.Context(), fake.Ref)
				must(err)
				return len(intake) + len(r.tracker.comments)
			}
			before := made()
			added := r.add(400, 300, url.Values{"project": {"FAKE"}})
			file := filepath.Join(r.dir, added.Basket, added.Shot+".png")
			good, err := os.ReadFile(file)
			must(err)
			must(os.WriteFile(file, []byte("no picture"), 0o600))
			path := "/v1/snaps/" + added.Basket + "/send"
			for _, req := range []snap.SnapSend{send, {}} {
				if code, text := r.call("POST", path, req, nil); code == http.StatusOK {
					t.Fatal(code, text)
				}
			}
			k := r.basket(added.Basket)
			if k.State != snap.SnapPartial || k.Key == "" || k.SentAt != nil {
				t.Fatalf("basket: %+v", k)
			}
			must(os.WriteFile(file, good, 0o600))
			var res snap.SnapSendResult
			if code, text := r.call("POST", path, snap.SnapSend{}, &res); code != http.StatusOK || res.Basket.State != snap.SnapSent {
				t.Fatal(code, text)
			}
			sent := 0
			for _, row := range r.rows {
				if row.Kind == snap.KindSnapSent {
					sent++
				}
			}
			if n := made() - before; n != 1 || sent != 1 || !slices.Equal(r.tracker.attached, files(k.Key, "snap-1.png", "snap-1-clean.png")) {
				t.Errorf("made %d, rows %d, attached %v", n, sent, r.tracker.attached)
			}
		})
	}
}

// An edit that cannot write the record keeps each picture.
func TestEditSavesFirst(t *testing.T) {
	r := newRig(t)
	first := r.add(400, 300, url.Values{"project": {"FAKE"}})
	second := r.add(400, 300, url.Values{"project": {"FAKE"}})
	k := r.basket(first.Basket)
	for _, event := range []string{"UPDATE", "DELETE"} {
		if _, err := r.db.ExecContext(t.Context(),
			"CREATE TRIGGER no_"+event+" BEFORE "+event+" ON docs BEGIN SELECT RAISE(ABORT, 'the disk is full'); END"); err != nil {
			t.Fatal(err)
		}
	}
	for _, shots := range [][]snap.SnapShotEdit{{{ID: first.Shot}}, {}} {
		edit := snap.SnapSet{Revision: k.Revision, Project: "FAKE", Shots: shots}
		if code, text := r.call("PUT", "/v1/snaps/"+k.ID, edit, nil); code == http.StatusOK {
			t.Fatal(code, text)
		}
		for _, shot := range []string{first.Shot, second.Shot} {
			if code, text := r.call("GET", "/v1/snaps/"+k.ID+"/shots/"+shot+"/image", nil, nil); code != http.StatusOK {
				t.Errorf("picture %s after an edit to %d shots: %d %s", shot, len(shots), code, text)
			}
		}
	}
}

func TestSnapRender(t *testing.T) {
	r := newRig(t)
	added := r.add(1000, 800, url.Values{"project": {"FAKE"}})
	k := r.basket(added.Basket)
	r.call("PUT", "/v1/snaps/"+k.ID, snap.SnapSet{Revision: k.Revision, Project: "FAKE", Shots: []snap.SnapShotEdit{
		{ID: added.Shot, Crop: &snap.SnapRect{X: 100, Y: 100, W: 600, H: 400},
			Marks: []snap.SnapMark{{Rect: snap.SnapRect{X: 200, Y: 200, W: 300, H: 100}}}}}}, nil)
	var data []byte
	if code, text := r.call("GET", "/v1/snaps/"+k.ID+"/shots/"+added.Shot+"/image?rendered=1", nil, &data); code != 200 {
		t.Fatal(code, text)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := img.Bounds().Size(); size != image.Pt(600, 400) {
		t.Fatal("size", size)
	}
	// The mark is at 100,100 of the crop: its line is vermillion with a white halo, and its disc is above it.
	for _, tc := range []struct {
		at   image.Point
		want color.NRGBA
	}{
		{image.Pt(100, 150), color.NRGBA{0xD5, 0x5E, 0x00, 0xFF}},
		{image.Pt(250, 100), color.NRGBA{0xD5, 0x5E, 0x00, 0xFF}},
		{image.Pt(102, 89), color.NRGBA{0xD5, 0x5E, 0x00, 0xFF}},
		{image.Pt(250, 150), grayColor},
		{image.Pt(20, 20), grayColor},
	} {
		if got := color.NRGBAModel.Convert(img.At(tc.at.X, tc.at.Y)); got != tc.want {
			t.Errorf("%v: %v", tc.at, got)
		}
	}
	// The text of the ticket gives the boxes in the pixels of the marked picture.
	if text := r.basket(k.ID).Text; !strings.Contains(text, "600 × 400 px") || !strings.Contains(text, "- [1] x 100, y 100, w 300, h 100 px") {
		t.Error(text)
	}
}
