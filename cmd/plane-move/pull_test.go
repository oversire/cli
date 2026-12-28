package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	usagestore "github.com/oversire/cli/internal/usage"
)

const (
	secret = "plane_api_secret"
	signed = "X-Amz-Signature=sig123"

	asset1 = "11111111-1111-1111-1111-111111111111" // an attachment of i1
	asset4 = "44444444-4444-4444-4444-444444444444" // a picture in the body of i4
	assetC = "cccccccc-cccc-cccc-cccc-cccccccccccc" // a picture in a comment of i1

	ws1 = "/api/v1/workspaces/acme/"
	ws2 = "/api/v2/workspaces/acme/"
	pr1 = ws1 + "projects/P1/"
	pr2 = ws2 + "projects/P1/"
)

var epoch = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.now = c.now.Add(d)
	}
	return ctx.Err()
}

type call struct {
	path string // with the query
	code int
	at   time.Time
}

// fault is a wrong answer of one API call.
type fault struct {
	code   int // 0: the connection drops
	header map[string]string
}

// fake is a Plane and its file storage in memory.
type fake struct {
	mu      sync.Mutex
	clock   *fakeClock
	url     string
	storage string
	items   []map[string]any // of the v1 list, two on a page
	calls   []call
	faults  map[int]fault // by the number of the API call
	deny    int           // from this API call on the token is refused; 0: never
	denial  int           // the status of a refused token
	refuse  bool          // the storage refuses each signed address
	files   []http.Header // of the requests to the storage
}

func listed(id string, n int, state, updated string, more ...any) map[string]any {
	out := map[string]any{"id": id, "sequence_id": n, "state": state, "updated_at": updated, "description_html": "<p>Body</p>"}
	for i := 0; i < len(more); i += 2 {
		out[more[i].(string)] = more[i+1]
	}
	return out
}

const old = "2026-11-01T10:00:00.000000Z"

func newFake(t *testing.T) *fake {
	f := &fake{clock: &fakeClock{now: epoch}, faults: map[int]fault{}, denial: http.StatusUnauthorized, items: []map[string]any{
		listed("i1", 1, "done", old, "attachment_count", 1),
		listed("i4", 4, "todo", old, "link_count", 0,
			"description_html", `<p>x</p><image-component src="`+asset4+`" width="10"></image-component><img src="https://x.dev/a.png">`),
		listed("i6", 6, "done", old),
		listed("i8", 8, "done", old),
	}}
	api := httptest.NewServer(http.HandlerFunc(f.serve))
	storage := httptest.NewServer(http.HandlerFunc(f.serveFile))
	t.Cleanup(api.Close)
	t.Cleanup(storage.Close)
	f.url, f.storage = api.URL, storage.URL
	return f
}

func (f *fake) serveFile(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, r.Header.Clone())
	if f.refuse {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	_, _ = io.WriteString(w, "bytes of "+strings.TrimPrefix(r.URL.Path, "/bucket/"))
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.calls)
	f.calls = append(f.calls, call{path: r.URL.RequestURI(), code: http.StatusOK, at: f.clock.Now()})
	answer := func(code int, body string) {
		f.calls[n].code = code
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
	if bad, ok := f.faults[n]; ok {
		if bad.code == 0 {
			f.calls[n].code = 0
			panic(http.ErrAbortHandler)
		}
		for name, value := range bad.header {
			w.Header().Set(name, value)
		}
		answer(bad.code, "{}")
		return
	}
	if f.deny > 0 && n >= f.deny || r.Header.Get("X-Api-Key") != secret {
		answer(f.denial, "{}")
		return
	}
	body, ok := f.body(r)
	// As Plane does for a key with no item, and for an item that it does not show.
	if !ok && (strings.HasPrefix(r.URL.Path, ws2+"work-items/") || r.URL.Path == pr2+"work-items/w5/attachments/") {
		answer(http.StatusForbidden, `{"error":"You do not have the required permissions."}`)
		return
	}
	if !ok {
		answer(http.StatusNotFound, `{"error":"Not found"}`)
		return
	}
	data, _ := json.Marshal(body)
	answer(http.StatusOK, string(data))
}

func v1List(rows ...any) map[string]any {
	return map[string]any{"results": append([]any{}, rows...), "next_page_results": false, "next_cursor": "100:1:0"}
}

func v2List(rows ...any) map[string]any {
	return map[string]any{"data": append([]any{}, rows...), "next": nil}
}

type obj = map[string]any

func (f *fake) body(r *http.Request) (any, bool) {
	path, q := r.URL.Path, r.URL.Query()
	switch path {
	case ws1 + "projects/":
		return v1List(obj{"id": "P1", "identifier": "ENG"}, obj{"id": "P2", "identifier": "OLD"}), true
	case pr1:
		return obj{"id": "P1", "identifier": "ENG"}, true
	case pr1 + "states/":
		return v1List(obj{"id": "todo", "group": "unstarted"}, obj{"id": "done", "group": "completed"}), true
	case pr1 + "labels/", pr2 + "modules/":
		return v1List(), true
	case ws1 + "members/":
		return []any{obj{"id": "u1", "display_name": "Ada"}}, true
	case pr1 + "issues/":
		from, _ := strconv.Atoi(q.Get("cursor"))
		to := min(from+2, len(f.items))
		rows := []any{}
		for _, item := range f.items[from:to] {
			rows = append(rows, item)
		}
		return obj{"results": rows, "next_page_results": to < len(f.items), "next_cursor": strconv.Itoa(to)}, true
	case pr2 + "work-items/":
		if q.Has("module_id__isnull") {
			return v2List(obj{"id": "i1", "module_ids": []string{"m1"}}), true
		}
		return nil, false // no counts and no archive filter
	case pr1 + "intake-issues/":
		return v1List(obj{"id": "n5", "issue": "w5", "status": -2, "issue_detail": obj{"id": "w5", "sequence_id": 5}}), true
	case ws2 + "work-items/ENG-3/":
		return obj{"id": "i3", "sequence_id": 3, "state_id": "done", "updated_at": old, "archived_at": old}, true
	case ws1 + "assets/" + asset1 + "/", ws1 + "assets/" + asset4 + "/", ws1 + "assets/" + assetC + "/":
		return obj{"asset_url": f.storage + "/bucket/" + strings.Split(path, "/")[6] + "?" + signed}, true
	}
	// The calls of one item.
	rest, ok := strings.CutPrefix(path, pr1+"issues/")
	if !ok {
		if rest, ok = strings.CutPrefix(path, pr1+"work-items/"); !ok {
			rest, ok = strings.CutPrefix(path, pr2+"work-items/")
		}
	}
	id, kind, _ := strings.Cut(strings.TrimSuffix(rest, "/"), "/")
	switch {
	case !ok || id == "w5": // Plane gives no page for a pending intake item
		return nil, false
	case kind == "relations":
		return obj{"blocking": []any{}}, true
	case kind == "attachments" && id == "i1":
		return v2List(obj{"id": asset1, "is_uploaded": true}, obj{"id": "22222222-2222-2222-2222-222222222222", "is_uploaded": false}), true
	case kind == "comments" && id == "i1":
		return v1List(obj{"id": "c1", "comment_html": `<img src="/api/assets/v2/workspaces/acme/` + assetC + `/">`}), true
	case kind == "attachments":
		return v2List(), true
	}
	return v1List(), true
}

func (f *fake) pull(dir string) *Pull {
	return newPull("eng", dir, newClient(f.url, "acme", secret, 20, f.clock), io.Discard)
}

// answered gives the calls with an answer of 200, from the call number from.
func (f *fake) answered(from int) []string {
	out := []string{}
	for _, c := range f.calls[from:] {
		if c.code == http.StatusOK {
			out = append(out, c.path)
		}
	}
	return out
}

// tree gives the files of a folder with their text, without the marker.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == marked {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		text := string(data)
		if strings.HasSuffix(path, ".json") && strings.Contains(text, "http://") {
			text = "" // the address of a fake server is different in each test
		}
		out[filepath.ToSlash(rel)] = text
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func readMarker(t *testing.T, dir string) marker {
	t.Helper()
	var out marker
	data, err := os.ReadFile(filepath.Join(dir, "ENG", marked))
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadOnly(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	c := newClient(f.url, "acme", secret, 20, f.clock)
	for _, client := range []*http.Client{c.api, c.storage} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
			req, err := http.NewRequestWithContext(context.Background(), method, f.url+ws1+"projects/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
				t.Errorf("%s went out", method)
			}
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("the server got %v", f.calls)
	}
}

func TestPullResumes(t *testing.T) {
	t.Parallel()
	full := newFake(t)
	dir := t.TempDir()
	if err := full.pull(dir).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := tree(t, filepath.Join(dir, "ENG"))
	for file, text := range map[string]string{
		"files/" + asset1: "bytes of " + asset1, "files/" + asset4: "bytes of " + asset4, "files/" + assetC: "bytes of " + assetC,
		"items/0002.json": "", "lookup/3.json": "", "lookup/2.none.json": `{"status":403}`,
		"item/w5/attachments.none.json": `{"status":403}`,
		"item/w5/comments.none.json":    `{"status":404}`, "item/i3/activities.json": "", "item/i1/attachments.json": "",
	} {
		got, ok := want[file]
		if !ok || text != "" && got != text {
			t.Errorf("%s = %q, %v", file, got, ok)
		}
	}
	if _, ok := want["item/i4/links.json"]; ok {
		t.Error("a count of 0 did not skip the links of i4")
	}
	m := readMarker(t, dir)
	if !m.Complete || m.Items != 6 || !slices.Contains(m.Missing, "item/w5/comments") {
		t.Errorf("marker = %+v", m)
	}
	last := full.calls[len(full.calls)-1].path
	if !strings.Contains(last, "/activities/") {
		t.Errorf("the last call is %s, not an activity", last)
	}
	before := len(full.calls)
	if err := full.pull(dir).Run(context.Background()); err != nil || len(full.calls) != before {
		t.Errorf("a complete pull asked %d more calls: %v", len(full.calls)-before, err)
	}

	for stop := 1; stop < before; stop++ {
		f := newFake(t)
		f.deny, f.denial = stop, []int{http.StatusUnauthorized, http.StatusForbidden}[stop%2]
		dir := t.TempDir()
		err := f.pull(dir).Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "PLANE_API_TOKEN") || strings.Contains(err.Error(), secret) {
			t.Fatalf("stop %d: %v", stop, err)
		}
		if readMarker(t, dir).Complete {
			t.Fatalf("stop %d: the marker says complete", stop)
		}
		first, next := f.answered(0), len(f.calls)
		f.deny = 0
		if err := f.pull(dir).Run(context.Background()); err != nil {
			t.Fatalf("stop %d: %v", stop, err)
		}
		for _, path := range f.answered(next) {
			// The signed address of a file is not kept. The project tells if a 403 is from the token.
			if slices.Contains(first, path) && !strings.Contains(path, "/assets/") && path != pr1 {
				t.Fatalf("stop %d: asked again for %s", stop, path)
			}
		}
		got := tree(t, filepath.Join(dir, "ENG"))
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("stop %d: the folder is different:\n%v\n%v", stop, got, want)
		}
	}
}

func TestPullRate(t *testing.T) {
	t.Parallel()
	reset := epoch.Add(3 * time.Minute)
	unix := strconv.FormatInt(reset.Unix(), 10)
	for name, c := range map[string]struct {
		bad   fault
		after time.Time // the call after the bad one is not before this time
	}{
		"429 with a reset":       {fault{429, map[string]string{"X-RateLimit-Reset": unix}}, reset},
		"429 with a retry after": {fault{429, map[string]string{"Retry-After": "90"}}, epoch.Add(90 * time.Second)},
		"few calls left":         {fault{404, map[string]string{"X-RateLimit-Remaining": "19", "X-RateLimit-Reset": unix}}, reset},
		"a 502":                  {fault{502, nil}, epoch.Add(firstWait)},
		"a lost connection":      {fault{0, nil}, epoch.Add(firstWait)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			// The call of the counts list can give 404, so the pull can go on after it.
			at := 0
			if c.bad.code == 404 {
				at = slices.IndexFunc(countedPaths(t), func(p string) bool { return strings.Contains(p, "comment_count") })
			}
			f.faults[at] = c.bad
			dir := t.TempDir()
			if err := f.pull(dir).Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if next := f.calls[at+1].at; next.Before(c.after) {
				t.Errorf("the next call was at %s, want %s or later", next, c.after)
			}
			for i := 20; i < len(f.calls); i++ {
				if d := f.calls[i].at.Sub(f.calls[i-20].at); d < time.Minute {
					t.Fatalf("21 calls in %s", d)
				}
			}
		})
	}
}

// countedPaths gives the calls of a pull with no fault.
func countedPaths(t *testing.T) []string {
	t.Helper()
	f := newFake(t)
	if err := f.pull(t.TempDir()).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, c := range f.calls {
		out = append(out, c.path)
	}
	return out
}

func TestPullFileHasNoToken(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.refuse = true
	dir := t.TempDir()
	var out strings.Builder
	pull := f.pull(dir)
	pull.out = &out
	err := pull.Run(context.Background())
	if err == nil || readMarker(t, dir).Complete {
		t.Fatalf("a pull with no files is complete: %v", err)
	}
	for _, text := range []string{err.Error(), out.String()} {
		if strings.Contains(text, signed) || strings.Contains(text, secret) {
			t.Errorf("a secret is in %q", text)
		}
	}
	if len(f.files) != 3*fileTries {
		t.Errorf("%d requests to the storage", len(f.files))
	}
	for _, h := range f.files {
		if h.Get("X-Api-Key") != "" || h.Get("Authorization") != "" {
			t.Fatalf("the storage got a token: %v", h)
		}
	}
	// The activities are there, and the next run gets the files.
	f.refuse = false
	if err := f.pull(dir).Run(context.Background()); err != nil || !readMarker(t, dir).Complete {
		t.Fatalf("the next run: %v", err)
	}
}

// eventRows makes core.db with one row for each key at its time. It closes the files, as a stopped daemon does.
func eventRows(t *testing.T, rows map[string]time.Time) string {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	var files []*store.DB
	for _, name := range []string{"core.db", "telemetry.db"} {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}()
		files = append(files, db)
	}
	s, err := usagestore.NewEvents(ctx, files[0], files[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, at := range rows {
		if _, err := s.Append(ctx, []event.Draft{{ID: "t:" + key, At: at, Kind: "comment.created", Item: key,
			ActorType: event.ActorHuman, Actor: "Ada", Via: "cli"}}); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "core.db")
}

func TestPullChanged(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	dir := t.TempDir()
	changed := func() *Pull {
		p := f.pull(dir)
		p.changed = true
		return p
	}
	if err := changed().Run(context.Background()); err == nil {
		t.Fatal("--changed ran with no pull before it")
	}
	if err := f.pull(dir).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	later := epoch.Add(24 * time.Hour)
	f.clock.now = later.Add(time.Hour)
	f.items[2] = listed("i6", 6, "done", later.Format(time.RFC3339Nano))
	f.items = append(f.items, listed("i7", 7, "done", old))
	before := len(f.calls)
	p := changed()
	p.events = eventRows(t, map[string]time.Time{"ENG-8": later, "ENG-1": epoch.Add(-24 * time.Hour)})
	if err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// i1 and i3 are closed with no change. i4 and w5 are open, i6 changed, i7 is new, i8 has a new comment.
	read := map[string]bool{}
	for _, c := range f.calls[before:] {
		if strings.Contains(c.path, "/activities/") {
			read[strings.Split(c.path, "/")[8]] = true
		}
		if strings.Contains(c.path, "/assets/") || strings.Contains(c.path, "work-items/ENG-2/") {
			t.Errorf("asked again for %s", c.path)
		}
	}
	for id, want := range map[string]bool{"i1": false, "i3": false, "i4": true, "i6": true, "i7": true, "i8": true, "w5": true} {
		if read[id] != want {
			t.Errorf("read %s again = %v, want %v", id, read[id], want)
		}
	}
	m := readMarker(t, dir)
	if !m.Complete || m.Items != 7 || !m.Since.Equal(epoch) {
		t.Errorf("marker = %+v", m)
	}

	// With skipOpen, i4 and w5 are open with no change. Only the new comment of i8 counts.
	f.clock.now = later.Add(48 * time.Hour)
	before = len(f.calls)
	p = changed()
	p.skipOpen, p.events = true, eventRows(t, map[string]time.Time{"ENG-8": f.clock.now})
	if err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls[before:] {
		if strings.Contains(c.path, "/activities/") && !strings.Contains(c.path, "/i8/") {
			t.Errorf("read %s with no change", c.path)
		}
	}
}

func TestProbe(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	dir := t.TempDir()
	var out strings.Builder
	p := f.pull(dir)
	p.out = &out
	if err := p.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"counts in the v1 list: attachment_count, link_count",
		"counts in the v2 list (fields): HTTP 404",
		"route v1-archived-issues: HTTP 404",
		"key lookup of numbers that the v1 list does not have: ENG-2 HTTP 403, ENG-3 archived, ENG-5 HTTP 403, ENG-7 HTTP 403",
		"attachments ok (2 rows, count 1)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "probe", "items-v1", "0001.json")); err != nil {
		t.Error(err)
	}
}
