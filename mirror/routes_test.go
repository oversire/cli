package mirror

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

type fakeGroup struct {
	g    wire.Group
	ok   bool
	self string
}

func (f *fakeGroup) Snapshot() (wire.Group, bool) { return f.g, f.ok }
func (f *fakeGroup) Self() wire.GroupMember       { return wire.GroupMember{Machine: f.self} }

type fixture struct {
	store  *Store
	srv    *httptest.Server
	online func(Source) bool
	owns   bool // the daemon owns the actions
	caller webserver.Caller
}

var (
	mbaApp  = webserver.Caller{DeviceID: "D-mba", Name: "OverSire on mba", Kind: string(wire.DeviceApp), Machine: "mba"}
	miniApp = webserver.Caller{DeviceID: "D-mini", Name: "OverSire on mini", Kind: string(wire.DeviceApp), Machine: "mini"}
	daemon  = webserver.Caller{DeviceID: "D-d", Name: "mba daemon", Kind: string(wire.DeviceDaemon), Machine: "mba"}
	local   = webserver.Caller{Loopback: true}
)

// newFixture serves the routes of a home daemon "mbp". The test sets f.caller before each call.
func newFixture(t *testing.T, g *fakeGroup) *fixture {
	t.Helper()
	s, _ := newStore(t)
	f := &fixture{store: s, caller: local}
	if g == nil {
		g = &fakeGroup{g: wire.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}
	}
	routes := NewRoutes(s, g, g.Self, func(src Source) bool { return f.online != nil && f.online(src) }, func() bool { return f.owns })
	mux := http.NewServeMux()
	for _, r := range routes.Routes() {
		if r.Access != webserver.Member {
			t.Fatalf("%s: access %v", r.Pattern, r.Access)
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(webserver.WithCaller(req.Context(), f.caller)))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) do(t *testing.T, method, path string, body any, header ...string) (int, []byte, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.srv.URL+path, rd)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, resp.Header
}

func (f *fixture) put(t *testing.T, docs ...wire.MirrorDoc) {
	t.Helper()
	if _, err := write(f.store, docs...); err != nil {
		t.Fatal(err)
	}
}

func TestReadEndToEnd(t *testing.T) {
	f := newFixture(t, nil)
	seedSource(t, f.store)
	f.put(t, doc(wire.MirrorItem, "p/A-1", `{"n":1}`), doc(wire.MirrorCatalog, "home", `{}`))
	f.caller = miniApp
	code, data, _ := f.do(t, "GET", "/v1/mirror/docs?after=1&epoch="+f.store.Head().Epoch, nil)
	var page wire.MirrorPage
	if err := json.Unmarshal(data, &page); err != nil || code != 200 || len(page.Docs) != 1 || page.Docs[0].ID != "home" {
		t.Fatalf("docs: %d %s", code, data)
	}
	code, data, _ = f.do(t, "GET", "/v1/mirror/index", nil)
	var idx wire.MirrorIndex
	if err := json.Unmarshal(data, &idx); err != nil || code != 200 || len(idx.Docs) != 2 {
		t.Fatalf("index: %d %s", code, data)
	}
	code, data, _ = f.do(t, "GET", "/v1/mirror", nil)
	var head wire.MirrorHead
	if err := json.Unmarshal(data, &head); err != nil || code != 200 || head.Head != 2 || head.Source != "app-1" {
		t.Fatalf("head: %d %s", code, data)
	}
}

func TestHeadShowsTheSourceOnline(t *testing.T) {
	f := newFixture(t, nil)
	seedSource(t, f.store)
	var got Source
	f.online = func(s Source) bool { got = s; return true }
	_, data, _ := f.do(t, "GET", "/v1/mirror", nil)
	var head wire.MirrorHead
	_ = json.Unmarshal(data, &head)
	if !head.SourceOnline || got != (Source{App: "app-1", Device: "d1", Loopback: true}) {
		t.Fatalf("%s %+v", data, got)
	}
	f.online = nil
	_, data, _ = f.do(t, "GET", "/v1/mirror", nil)
	if bytes.Contains(data, []byte("sourceOnline")) {
		t.Fatalf("an offline source: %s", data)
	}
	// The daemon that owns the actions is the source, also with no app.
	f.owns = true
	_, data, _ = f.do(t, "GET", "/v1/mirror", nil)
	if !bytes.Contains(data, []byte(`"sourceOnline":true`)) {
		t.Fatalf("the daemon owns: %s", data)
	}
	f = newFixture(t, nil)
	f.owns = true
	_, data, _ = f.do(t, "GET", "/v1/mirror", nil)
	head = wire.MirrorHead{}
	_ = json.Unmarshal(data, &head)
	if !head.SourceOnline || head.Source != "mbp" || head.SourceMachine != "mbp" {
		t.Fatalf("the daemon owns with no source: %s", data)
	}
}

func TestRoutesWhenNotHome(t *testing.T) {
	for name, g := range map[string]*fakeGroup{
		"another home": {g: wire.Group{ID: "g", Home: "mbp"}, ok: true, self: "mba"},
		// The cloud does not move the mirror: only home serves it.
		"home with cloud": {g: wire.Group{ID: "g", Home: "mbp", Cloud: &wire.GroupCloud{Hub: "h", Account: "a"}}, ok: true, self: "mba"},
	} {
		f := newFixture(t, g)
		f.caller = mbaApp
		for _, c := range [][2]string{{"GET", "/v1/mirror"}, {"GET", "/v1/mirror/docs"}, {"GET", "/v1/mirror/index"}} {
			code, data, _ := f.do(t, c[0], c[1], map[string]any{})
			var e struct{ Error, Home string }
			if code != 409 || json.Unmarshal(data, &e) != nil || e.Home != "mbp" || e.Error != "mbp is home" {
				t.Errorf("%s %s %s: %d %s", name, c[0], c[1], code, data)
			}
		}
	}
	f := newFixture(t, &fakeGroup{self: "mba"})
	if code, _, _ := f.do(t, "GET", "/v1/mirror", nil); code != 409 {
		t.Fatalf("no group: %d", code)
	}
}

func TestRoutesOnHomeWithCloud(t *testing.T) {
	f := newFixture(t, &fakeGroup{g: wire.Group{ID: "g", Home: "mbp", Cloud: &wire.GroupCloud{Hub: "h", Account: "a"}}, ok: true, self: "mbp"})
	f.caller = mbaApp
	if code, data, _ := f.do(t, "GET", "/v1/mirror", nil); code != 200 {
		t.Fatalf("%d %s", code, data)
	}
}

// A daemon reads the head and the docs, as the apps of its machine do, but not the index.
func TestADaemonReadsNoIndex(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = daemon
	code, data, _ := f.do(t, "GET", "/v1/mirror/index", nil)
	if code != 403 || string(bytes.TrimSpace(data)) != `{"error":"only an app reads the index"}` {
		t.Fatalf("index: %d %s", code, data)
	}
	if code, _, _ := f.do(t, "GET", "/v1/mirror", nil); code != 200 {
		t.Fatalf("head: %d", code)
	}
	if code, _, _ := f.do(t, "GET", "/v1/mirror/docs", nil); code != 200 {
		t.Fatalf("docs: %d", code)
	}
}

func TestHeadRecordsReaders(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	f.do(t, "GET", "/v1/mirror", nil)
	f.caller = miniApp
	f.do(t, "GET", "/v1/mirror", nil)
	_, data, _ := f.do(t, "GET", "/v1/mirror", nil)
	var h wire.MirrorHead
	_ = json.Unmarshal(data, &h)
	if len(h.Readers) != 2 || h.Readers[0].Machine != "mba" || h.Readers[0].Device != "D-mba" || h.Readers[0].Name != "OverSire on mba" ||
		h.Readers[1].Machine != "mini" {
		t.Fatalf("%s", data)
	}
	f.caller = local
	f.do(t, "GET", "/v1/mirror", nil)
	if r := f.store.Head().Readers; len(r) != 3 || r[1].Machine != "mbp" || r[1].Device != "" {
		t.Fatalf("a loopback reader has the machine of this daemon: %+v", r)
	}
}

func TestPeekDoesNotRecordAReader(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	f.do(t, "GET", "/v1/mirror?peek=1", nil)
	f.caller = local
	_, data, _ := f.do(t, "GET", "/v1/mirror?peek=1", nil)
	var h wire.MirrorHead
	_ = json.Unmarshal(data, &h)
	if len(h.Readers) != 0 {
		t.Fatalf("a peek recorded a reader: %s", data)
	}
}

func TestDocsRecordTheReaderHead(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	f.put(t, doc(wire.MirrorItem, "p/A-1", `{}`), doc(wire.MirrorItem, "p/A-2", `{}`))
	epoch := f.store.Head().Epoch
	f.caller = miniApp
	f.do(t, "GET", "/v1/mirror/docs?limit=1", nil)
	if r := f.store.Head().Readers; len(r) != 1 || r[0].Head != 1 {
		t.Fatalf("%+v", r)
	}
	f.do(t, "GET", "/v1/mirror/docs?after=1&epoch="+epoch, nil)
	f.do(t, "GET", "/v1/mirror", nil)
	if r := f.store.Head().Readers; r[0].Head != 2 {
		t.Fatalf("the head route keeps the head: %+v", r)
	}
	f.do(t, "GET", "/v1/mirror/docs?after=2&epoch=other", nil)
	if r := f.store.Head().Readers; r[0].Head != 0 {
		t.Fatalf("a reset: %+v", r)
	}
}

func TestDocsGzip(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	f.put(t, doc(wire.MirrorItem, "p/A-1", `{"n":1}`))
	code, data, h := f.do(t, "GET", "/v1/mirror/docs", nil, "Accept-Encoding", "gzip")
	if code != 200 || h.Get("Content-Encoding") != "gzip" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v", code, h)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	var page wire.MirrorPage
	if err := json.Unmarshal(plain, &page); err != nil || len(page.Docs) != 1 {
		t.Fatalf("%s", plain)
	}
	_, data, h = f.do(t, "GET", "/v1/mirror/docs", nil)
	if h.Get("Content-Encoding") != "" || !json.Valid(data) {
		t.Fatalf("no Accept-Encoding: %v", h)
	}
}

func TestDocsQueryRules(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	var docs []wire.MirrorDoc
	for _, id := range []string{"a", "b", "c"} {
		docs = append(docs, doc(wire.MirrorItem, id, `{}`))
	}
	f.put(t, docs...)
	for path, want := range map[string]int{
		"/v1/mirror/docs":                 3,
		"/v1/mirror/docs?limit=2":         2,
		"/v1/mirror/docs?limit=0":         3,
		"/v1/mirror/docs?limit=9999":      3,
		"/v1/mirror/docs?after=-4":        3,
		"/v1/mirror/docs?after=x&limit=y": 3,
	} {
		_, data, _ := f.do(t, "GET", path, nil)
		var p wire.MirrorPage
		if json.Unmarshal(data, &p) != nil || len(p.Docs) != want {
			t.Errorf("%s: %s", path, data)
		}
	}
}

func TestRoutesWithCI(t *testing.T) {
	f := newFixture(t, nil)
	f.caller = mbaApp
	f.put(t, doc(wire.MirrorRuns, "o/r", `{"runs":[]}`), doc(wire.MirrorCIJobs, "o/r/1/1", `{"repo":"o/r"}`))
	count := func(path string) int {
		_, data, _ := f.do(t, "GET", path, nil)
		var v struct{ Docs []json.RawMessage }
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatalf("%s: %s", path, data)
		}
		return len(v.Docs)
	}
	if n := count("/v1/mirror/index"); n != 1 {
		t.Errorf("index without with=ci: %d", n)
	}
	if n := count("/v1/mirror/index?with=ci"); n != 2 {
		t.Errorf("index with=ci: %d", n)
	}
	if n := count("/v1/mirror/docs"); n != 1 {
		t.Errorf("docs without with=ci: %d", n)
	}
	if n := count("/v1/mirror/docs?with=ci"); n != 2 {
		t.Errorf("docs with=ci: %d", n)
	}
}

func TestABrowserReadRecordsNoReader(t *testing.T) {
	f := newFixture(t, nil)
	for _, caller := range []webserver.Caller{
		{Loopback: true, Kind: string(wire.DeviceWeb), Access: wire.WebFull},
		{DeviceID: "W1", Name: "Safari on iPhone", Kind: string(wire.DeviceWeb), Machine: "browser", Access: wire.WebAnswer},
	} {
		f.caller = caller
		for _, path := range []string{"/v1/mirror", "/v1/mirror/docs"} {
			if code, b, _ := f.do(t, http.MethodGet, path, nil); code != 200 {
				t.Fatalf("%s: %d %s", path, code, b)
			}
		}
	}
	if readers := f.store.Head().Readers; len(readers) != 0 {
		t.Fatalf("a browser is a reader: %+v", readers)
	}
	f.caller = mbaApp
	f.do(t, http.MethodGet, "/v1/mirror", nil)
	if readers := f.store.Head().Readers; len(readers) != 1 {
		t.Fatalf("readers %+v", readers)
	}
}
