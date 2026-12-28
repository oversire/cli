package work_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/signedfile"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

var pictureRE = regexp.MustCompile(`\]\((pic-\d+)\)`)

func picturesOf(markdown string) (out []string) {
	for _, m := range pictureRE.FindAllStringSubmatch(markdown, -1) {
		out = append(out, m[1])
	}
	return out
}

// pictured is a tracker with pictures in the Markdown. Its links do not load.
type pictured struct {
	*adaptertest.FakeTracker
	base string
}

func (pictured) Links(context.Context, sessionbook.ItemRef) ([]string, error) {
	return nil, errors.New("no answer")
}

func (p pictured) AssetURL(_ context.Context, id string) (string, error) {
	return p.base + "/" + id, nil
}

func (pictured) AssetIDs(markdown string) []string { return picturesOf(markdown) }

// strict decodes the data of an action into the contract type: no unknown field.
func strict[T any](t *testing.T, r *rig, id, args string) (v T) {
	t.Helper()
	res, _ := r.call(id, args)
	if res.Status != app.AppCallOK {
		t.Fatalf("%s: %s %s", id, res.Status, res.Summary)
	}
	if err := app.Decode(res.Data, &v); err != nil {
		t.Fatalf("%s: %v\n%s", id, err, res.Data)
	}
	return v
}

func TestPageReads(t *testing.T) {
	r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { return pictured{FakeTracker: f} })
	ctx := t.Context()
	projects, err := r.f.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := projects[0].Ref
	ref := sessionbook.ItemRef{Project: p, ID: "i3", Key: "FAKE-3"}
	if _, err := r.f.Attach(ctx, ref, source.Upload{Name: "a.png", MimeType: "image/png", Data: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Comment(ctx, ref, "![shot](pic-1)"); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Relate(ctx, ref, source.RelationPatch{Add: []source.ItemRelation{{Kind: source.RelBlockedBy,
		Item: sessionbook.ItemRef{Project: p, ID: "i1", Key: "FAKE-1"}}}}); err != nil {
		t.Fatal(err)
	}
	r.call("item.favorite", `{"key":"FAKE-3"}`)

	view := strict[work.ItemView](t, r, "item.get", `{"key":"fake-3","full":true}`)
	got, err := json.Marshal([]any{view.Favorite, len(view.Comments), view.Images, view.Notes, view.Relations,
		view.ParentInfo, len(view.Siblings), view.Attachments[0].URL != ""})
	if err != nil {
		t.Fatal(err)
	}
	const want = `[true,2,{"pic-1":"/v1/item-images/pic-1?key=FAKE-3"},["The links did not load."],` +
		`[{"kind":"blockedBy","key":"FAKE-1","title":"Ship the fake","done":true}],` +
		`{"key":"FAKE-2","title":"Add the fake","status":"Todo","closed":false,"done":0,"total":1},1,true]`
	if string(got) != want {
		t.Errorf("view %s\nwant %s", got, want)
	}
	if plain := strict[work.ItemView](t, r, "item.get", `{"key":"FAKE-3"}`); plain.Comments != nil || plain.ParentInfo != nil {
		t.Errorf("without full: %+v", plain)
	}

	// The rows of the list, and updatedSince.
	for _, tc := range []struct {
		args string
		keys []string
	}{
		{`{}`, []string{"FAKE-3", "FAKE-2", "FAKE-1"}},
		{`{"updatedSince":"2000-01-01"}`, []string{"FAKE-3", "FAKE-2", "FAKE-1"}},
		{`{"updatedSince":"` + time.Now().AddDate(1, 0, 0).Format(time.RFC3339) + `"}`, nil},
	} {
		var keys []string
		for _, row := range strict[work.ItemList](t, r, "item.list", tc.args).Items {
			keys = append(keys, row.Key)
			if row.Key == "FAKE-2" && (row.SubTotal != 1 || row.SubDone != 0 || row.StatusID != "todo") {
				t.Errorf("row %+v", row)
			}
			if row.Key == "FAKE-3" && !row.Favorite {
				t.Errorf("row %+v", row)
			}
		}
		if !slices.Equal(keys, tc.keys) {
			t.Errorf("%s: %v", tc.args, keys)
		}
	}
	if res, _ := r.call("item.list", `{"updatedSince":"soon"}`); res.Status != app.AppCallNotAllowed {
		t.Errorf("status %s", res.Status)
	}

	list := strict[work.ProjectList](t, r, "project.list", `{}`)
	want2 := []work.ProjectRow{{Identifier: "FAKE", Name: "Fake project", Account: "fake", Vendor: "fake-tracker",
		URL: "https://tracker.fake/FAKE", Open: 2, InProgress: 1}}
	if !slices.Equal(list.Projects, want2) {
		t.Errorf("projects %+v", list.Projects)
	}
}

func TestItemDraft(t *testing.T) {
	r := newRig(t, nil)
	engine := &fakeAI{}
	r.book.Add(work.NewDrafts(r.board, engine).Actions()...)
	const picked = `{"title":"\"Fix the window.\"","alternatives":["Fix the window","Repair it"],"project":"fake","reason":"The door project."}`
	for _, tc := range []struct {
		name, args, reply string
		err               error
		status            app.AppCallStatus
		want              string // the data
		asked             []string
	}{
		{name: "a project is picked, then its fields", args: `{"mode":"draft","title":"window sticks"}`, reply: picked,
			want:  `{"title":"Fix the window","alternatives":["Repair it"],"project":"FAKE","reason":"The door project."}`,
			asked: []string{"- FAKE: Fake project", "- Priority: Urgent, High, Medium, Low"}},
		{name: "fields of a project", args: `{"mode":"draft","body":"x","project":"FAKE"}`,
			reply: "```json\n" + `{"title":"T","fields":{"priority":"high","Size":"XL"}}` + "\n```",
			want:  `{"title":"T","fields":{"Priority":"High"}}`, asked: []string{"- Priority: Urgent, High, Medium, Low"}},
		{name: "tidy", args: `{"mode":"tidy","body":"notes"}`, reply: "```\nClean notes.\n```", want: `{"body":"Clean notes."}`, asked: []string{""}},
		{name: "no engine", args: `{"mode":"tidy","body":"x"}`, err: ai.ErrNotConfigured, status: app.AppCallNotAllowed},
		{name: "no title in the reply", args: `{"mode":"draft","title":"x"}`, reply: "{}", status: app.AppCallNotAllowed},
		{name: "no note", args: `{"mode":"draft"}`, status: app.AppCallNotAllowed},
		{name: "a bad mode", args: `{"mode":"other","title":"x"}`, status: app.AppCallNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine.reply, engine.err, engine.got = tc.reply, tc.err, nil
			res, _ := r.call("item.draft", tc.args)
			if res.Status != cmpStatus(tc.status) {
				t.Fatalf("%s %s", res.Status, res.Summary)
			}
			if tc.want == "" {
				return
			}
			if string(res.Data) != tc.want {
				t.Errorf("data %s", res.Data)
			}
			for n, want := range tc.asked {
				c := engine.got[n].Input.Context
				if got := c["projects"] + c["fields"]; got != want {
					t.Errorf("call %d: %q", n, got)
				}
			}
			if len(engine.got) != len(tc.asked) {
				t.Errorf("calls %d", len(engine.got))
			}
		})
	}
}

func TestItemImages(t *testing.T) {
	png := "\x89PNG\r\n\x1a\n0000"
	assets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pic-2" {
			io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`)
			return
		}
		io.WriteString(w, png)
	}))
	defer assets.Close()
	r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { return pictured{f, assets.URL} })
	projects, err := r.f.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ref := sessionbook.ItemRef{Project: projects[0].Ref, ID: "i3", Key: "FAKE-3"}
	for _, id := range []string{"pic-1", "pic-2"} {
		if err := r.f.Comment(t.Context(), ref, "![shot]("+id+")"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	for _, route := range webserver.NewImageRoutes(r.board, signedfile.New()).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	for _, tc := range []struct {
		name, path string
		status     int
	}{
		{"a picture of a comment", "/v1/item-images/pic-1?key=fake-3", 200},
		{"SVG", "/v1/item-images/pic-2?key=FAKE-3", 415},
		{"an id that the item does not have", "/v1/item-images/pic-9?key=FAKE-3", 404},
		{"an item that is not there", "/v1/item-images/pic-1?key=FAKE-99", 404},
		{"no subject", "/v1/item-images/pic-1", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if tc.status == 200 && (w.Body.String() != png || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff") {
				t.Errorf("%v %q", w.Header(), w.Body)
			}
		})
	}
}

// readData is the data of a read with keys.
type readData struct {
	Items         []map[string]any
	Missing, More []string
}

func (d readData) keys() (out []string) {
	for _, i := range d.Items {
		out = append(out, i["key"].(string))
	}
	return out
}

// many runs a read with keys.
func many(t *testing.T, r *rig, id string, full bool, keys ...string) (d readData, size int) {
	t.Helper()
	args := map[string]any{"keys": keys}
	if full {
		args["full"] = true
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, _ := r.call(id, string(raw))
	if res.Status != app.AppCallOK {
		t.Fatalf("%s: %s %s", id, res.Status, res.Summary)
	}
	if err := json.Unmarshal(res.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d, len(res.Data)
}

// lister gives the details of many items with one call, and counts each call for a detail of an item.
type lister struct {
	*adaptertest.FakeTracker
	calls *atomic.Int64
	text  *string // the comment of each item
}

func (l lister) Details(_ context.Context, items []sessionbook.ItemRef) (map[string]source.ItemDetail, error) {
	l.calls.Add(1)
	out := map[string]source.ItemDetail{}
	for _, i := range items {
		out[i.Key] = source.ItemDetail{Comments: []source.Comment{{ID: "c1", Body: *l.text}},
			Files: []source.Attachment{{ID: "f1", Name: "a.txt", URL: "https://x.test/a.txt"}}}
	}
	return out, nil
}

func (l lister) Comments(context.Context, sessionbook.ItemRef) ([]source.Comment, error) {
	l.calls.Add(1)
	return nil, nil
}

func (l lister) Links(context.Context, sessionbook.ItemRef) ([]string, error) {
	l.calls.Add(1)
	return nil, nil
}

func (l lister) Attachments(context.Context, sessionbook.ItemRef) ([]source.Attachment, error) {
	l.calls.Add(1)
	return nil, nil
}

func (l lister) AttachmentURL(context.Context, sessionbook.ItemRef, source.Attachment) (string, error) {
	l.calls.Add(1)
	return "", nil
}

// counted runs hook in each read of the comments.
type counted struct {
	*adaptertest.FakeTracker
	hook *func()
}

func (c counted) Comments(ctx context.Context, i sessionbook.ItemRef) ([]source.Comment, error) {
	(*c.hook)()
	return c.FakeTracker.Comments(ctx, i)
}

// fill adds items to the fake tracker until the project has total items, and gives their keys.
func fill(t *testing.T, r *rig, total int) (keys []string) {
	t.Helper()
	list := func() []work.ItemRow { return strict[work.ItemList](t, r, "item.list", `{"limit":1000}`).Items }
	for n := len(list()); n < total; n++ {
		if _, err := r.f.Create(t.Context(), r.project().Ref, source.ItemDraft{Title: "More"}); err != nil {
			t.Fatal(err)
		}
	}
	r.load(now)
	for _, row := range list() {
		keys = append(keys, row.Key)
	}
	slices.Sort(keys)
	return keys
}

func TestItemsByKeys(t *testing.T) {
	t.Run("built-in", func(t *testing.T) {
		r := newBuiltinRig(t, "ABC")
		for _, title := range []string{"One", "Two", "Three"} {
			r.do("", "item.create", `{"project":"ABC","title":"`+title+`"}`)
		}
		r.do("", "item.comment", `{"key":"ABC-1","body":"Look at the hinge."}`)
		r.do("", "item.link", `{"key":"ABC-2","url":"https://example.com/pr/1"}`)
		r.do("", "item.attach", `{"key":"ABC-2","name":"a.txt","data":"aGk="}`)
		r.do("", "item.relate", `{"key":"ABC-1","kind":"blockedBy","other":"ABC-2"}`)

		keys := []string{"abc-2", "NOPE-1", "ABC-1", "ABC-2"}
		for _, full := range []bool{false, true} {
			d, _ := many(t, r.rig, "item.get", full, keys...)
			if !slices.Equal(d.keys(), []string{"ABC-2", "ABC-1"}) || !slices.Equal(d.Missing, []string{"NOPE-1"}) || len(d.More) != 0 {
				t.Fatalf("full %v: %v, missing %v, more %v", full, d.keys(), d.Missing, d.More)
			}
			// Each item is the same as with one key.
			for _, item := range d.Items {
				one := r.do("", "item.get", fmt.Sprintf(`{"key":%q,"full":%v}`, item["key"], full))
				if !reflect.DeepEqual(one, item) {
					t.Errorf("full %v:\nmany %v\none %v", full, item, one)
				}
			}
		}
		if v := r.view("ABC-2"); len(v.Links) != 1 || len(v.Attachments) != 1 || v.Attachments[0].URL == "" || len(v.Relations) != 1 {
			t.Errorf("view %+v", v)
		}
		d, _ := many(t, r.rig, "item.markdown", false, keys...)
		if !slices.Equal(d.keys(), []string{"ABC-2", "ABC-1"}) || !strings.Contains(d.Items[0]["markdown"].(string), "## Links") ||
			!strings.Contains(d.Items[1]["markdown"].(string), "Look at the hinge.") {
			t.Errorf("markdown %v", d.Items)
		}
	})

	t.Run("one call for all details", func(t *testing.T) {
		calls, text := &atomic.Int64{}, "short"
		r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { return lister{f, calls, &text} })
		keys := fill(t, r, 50)
		for _, n := range []int{2, 50} {
			calls.Store(0)
			d, _ := many(t, r, "item.get", true, keys[:n]...)
			if len(d.Items) != n || calls.Load() != 1 || !strings.Contains(fmt.Sprint(d.Items[n-1]["attachments"]), "https://x.test/a.txt") {
				t.Errorf("%d items with %d calls, want %d with 1: %v", len(d.Items), calls.Load(), n, d.Items[n-1]["attachments"])
			}
		}
		// The items over 8 MB go into more.
		text = strings.Repeat("0123456789\n", 30_000)
		d, size := many(t, r, "item.markdown", false, keys...)
		if len(d.Items) < 25 || len(d.More) == 0 || size > 8<<20+10_000 || !slices.Equal(slices.Concat(d.keys(), d.More), keys) {
			t.Errorf("%d items, %d more, %d bytes", len(d.Items), len(d.More), size)
		}
	})

	t.Run("one call for each item", func(t *testing.T) {
		hook := func() {}
		r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { return counted{f, &hook} })
		keys := fill(t, r, 25)
		if d, _ := many(t, r, "item.get", false, keys...); !slices.Equal(d.keys(), keys[:20]) || !slices.Equal(d.More, keys[20:]) {
			t.Errorf("%v, more %v", d.keys(), d.More)
		}

		// The first four reads run at the same time, and take longer than 35 s. No other read starts.
		var reads atomic.Int64
		all := make(chan struct{})
		hook = func() {
			if reads.Add(1) == 4 {
				r.at = r.at.Add(36 * time.Second)
				close(all)
			}
			select {
			case <-all:
			case <-time.After(30 * time.Second):
				t.Error("fewer than 4 reads at the same time")
			}
		}
		if d, _ := many(t, r, "item.get", false, keys[:10]...); reads.Load() != 4 || !slices.Equal(d.keys(), keys[:4]) || !slices.Equal(d.More, keys[4:10]) {
			t.Errorf("%d reads: %v, more %v", reads.Load(), d.keys(), d.More)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		r := newRig(t, nil)
		for _, tc := range []struct{ args, summary string }{
			{`{}`, "Give the key of an item, for example OVERSIRE-12."},
			{`{"keys":[]}`, "Give the key of an item, for example OVERSIRE-12."},
			{`{"key":"FAKE-1","keys":["FAKE-2"]}`, "Give key or keys, not both."},
			{`{"keys":[` + strings.Repeat(`"a",`, 200) + `"a"]}`, "Give at most 200 keys."},
			{`{"key":"FAKE-99"}`, "OverSire has no loaded item FAKE-99."},
		} {
			for _, id := range []string{"item.get", "item.markdown"} {
				if res, _ := r.call(id, tc.args); res.Status != app.AppCallNotAllowed || res.Summary != tc.summary {
					t.Errorf("%s %.40s: %s %s", id, tc.args, res.Status, res.Summary)
				}
			}
		}
	})
}

func TestPutFile(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	off := false
	info := func() notify.DaemonInfo { return notify.DaemonInfo{Machine: "mbp", Contract: fleet.DaemonContract} }
	log := vendorbook.NewHints(1)
	srv := webserver.NewServer(config.ServeConfig{Port: port, Tailscale: &off}, info, nil, log, sessionbook.NewBook("mbp", log, nil), nil)
	srv.Log = slog.New(slog.DiscardHandler)
	srv.Handle(webserver.NewImageRoutes(r.board, signedfile.New()).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h })...)
	done := make(chan struct{})
	go func() { _ = srv.Run(t.Context()); close(done) }() // it gives the error of the context
	t.Cleanup(func() { <-done })
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		conn, err := net.Dial("tcp4", address)
		if err == nil {
			_ = conn.Close() // only a probe
			break
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}

	const content = "the bytes of a file"
	sum := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	large := strings.Repeat("0", 100<<20+1)
	const octets = "application/octet-stream"
	for _, tc := range []struct {
		name, hash, kind, body string
		status                 int
	}{
		{"a new file", sum(content), octets, content, 201},
		{"the same file again", sum(content), octets, content, 204},
		{"a different hash", sum("other"), octets, content + "!", 422},
		{"a name that is no hash", "ABC", octets, content, 400},
		{"too large", sum(large), octets, large, 413},
		{"a different content type", sum(content), "image/png", content, 403},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://"+address+"/v1/item-files/"+tc.hash, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", tc.kind)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		text, _ := io.ReadAll(res.Body) // only for the message
		_ = res.Body.Close()            // read in full
		if res.StatusCode != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, res.StatusCode, text, tc.status)
		}
	}
}
