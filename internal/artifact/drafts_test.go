package artifact_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/dirstore"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
)

// newArtifact makes an artifact with a name and gives its record.
func newArtifact(t *testing.T, e *env, name string) artifact.ArtifactCreated {
	t.Helper()
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: name, Title: "Title " + name, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// draftWrite writes a file into the draft folder of an artifact.
func draftWrite(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNewMakesDraftAndRecord(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "onboarding")
	rec := out.Artifact
	if rec.Latest != 0 || rec.Live == "" || rec.Copy != nil || rec.Draft != nil {
		t.Fatalf("row %+v", rec)
	}
	info, err := os.Stat(out.Draft)
	if err != nil || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("draft folder %v %v", info, err)
	}
	if len(e.events.of("artifact.created")) != 1 {
		t.Fatal("no artifact.created event")
	}
	// The daemon drops a row that event.Normalize refuses: the id must be <source>:<native id>.
	if bad := e.events.badRows(); len(bad) != 0 {
		t.Fatalf("the daemon would drop the row: %v", bad)
	}
	if e.changes.count() != 1 {
		t.Fatalf("changes %d", e.changes.count())
	}
}

// TestNewWithKindWritesStarter (OVERSIRE-982): a kind makes the daemon write the starter files, and the event
// names the kind. An unknown kind makes no artifact.
func TestNewWithKindWritesStarter(t *testing.T) {
	e := newEnv(t, 0)
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "flow", Title: "Flow", Kind: "canvas", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"canvas.json", "trebi.json", "house.css"} {
		if _, err := os.Stat(filepath.Join(out.Draft, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	rows := e.events.of("artifact.created")
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"kind":"canvas"`) {
		t.Fatalf("events %+v", rows)
	}
	plain := newArtifact(t, e, "plain")
	if _, err := os.Stat(filepath.Join(plain.Draft, "index.html")); err == nil {
		t.Error("an artifact with no kind got a starter")
	}
	if _, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "poster", Kind: "poster"}); err == nil || !strings.Contains(err.Error(), "unknown artifact kind") {
		t.Fatalf("an unknown kind gave %v", err)
	}
	if len(e.events.of("artifact.created")) != 2 {
		t.Fatalf("an unknown kind wrote an event: %+v", e.events.of("artifact.created"))
	}
}

func TestNewRefusesTakenName(t *testing.T) {
	e := newEnv(t, 0)
	first := newArtifact(t, e, "plan")
	_, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "plan"})
	if err == nil || !strings.Contains(err.Error(), first.Artifact.ID) {
		t.Fatalf("a taken name gave %v", err)
	}
	if _, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "pending"}); err == nil {
		t.Fatal("a reserved name gave no error")
	}
}

func TestPutWithoutDirSavesDraft(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "draft-page")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	ans := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if ans.Version != 1 || ans.Artifact.Latest != 1 {
		t.Fatalf("answer %+v", ans)
	}
	events := e.events.of("artifact.saved")
	if len(events) != 1 || !strings.Contains(string(events[0].Payload), `"from":"draft"`) {
		t.Fatalf("events %+v", events)
	}
	draftWrite(t, out.Draft, "index.html", strings.Replace(plainHTML, "Preview", "Second", 1))
	ans = e.put(artifact.ArtifactPut{Name: "draft-page", Agent: "claude"})
	if ans.Version != 2 || ans.Artifact.ID != out.Artifact.ID {
		t.Fatalf("answer %+v", ans)
	}
}

func TestPutDirReplacesDraft(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "from-folder")
	dir := bundle(t, map[string]string{"index.html": plainHTML})
	ans := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Dir: dir, Agent: "claude"})
	if ans.Version != 1 {
		t.Fatalf("answer %+v", ans)
	}
	raw, err := os.ReadFile(filepath.Join(out.Draft, "index.html"))
	if err != nil || string(raw) != plainHTML {
		t.Fatalf("draft %q %v", raw, err)
	}
	entries, err := os.ReadDir(e.root + "/drafts")
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), ".old-") || strings.HasPrefix(en.Name(), ".draft-") {
			t.Fatalf("a temp folder stays: %s", en.Name())
		}
	}
}

func TestPutDraftCanvasNotReady(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "canvas")
	draftWrite(t, out.Draft, "trebi.json", `{"type":"canvas"}`)
	draftWrite(t, out.Draft, "canvas.json", `{"boards":{"b.html":{"x":0,"y":0,"w":400,"h":300}}}`)
	_, err := e.svc.Put(context.Background(), artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if err == nil {
		t.Fatal("a canvas with no board file was stored")
	}
	rec, _ := e.svc.Book().Get(out.Artifact.ID)
	if len(rec.Versions) != 0 {
		t.Fatalf("versions %+v", rec.Versions)
	}
	// The draft still serves: the viewer page and canvas.json answer 200, b.html answers 404.
	l, err := e.svc.Host().Link(context.Background(), out.Artifact.ID+artifact.DraftSuffix, 1, "owner", artifacts.DefaultLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	cap := strings.TrimSuffix(strings.TrimPrefix(l.HostURL, "/h/"), "/")
	web := webserver.NewArtifactRoutes(e.svc).Web()
	for path, want := range map[string]int{"/a/" + cap + "/canvas.json": 200, "/a/" + cap + "/b.html": 404} {
		w := httptest.NewRecorder()
		web.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}

func TestDraftStoreServesFolder(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "store")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	ctx := context.Background()
	v, err := e.svc.Store().Version(ctx, out.Artifact.ID+artifact.DraftSuffix, 1)
	if err != nil || v.Title != "Title store" || v.Entry != "index.html" {
		t.Fatalf("version %+v %v", v, err)
	}
	// A write shows on the next read.
	draftWrite(t, out.Draft, "index.html", strings.Replace(plainHTML, "Preview", "Next", 1))
	rc, f, err := e.svc.Store().OpenFile(ctx, out.Artifact.ID+artifact.DraftSuffix, 1, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if f.SizeBytes == 0 {
		t.Fatal("an empty file")
	}
	if _, ok, err := e.svc.Store().LoadBuild(ctx, out.Artifact.ID+artifact.DraftSuffix, 1); err != nil || ok {
		t.Fatalf("a draft has a build: %v %v", ok, err)
	}
	if err := e.svc.Store().SaveBuild(ctx, out.Artifact.ID+artifact.DraftSuffix, 1, artifacts.Build{}); err == nil {
		t.Fatal("a draft took a build")
	}
}

// TestStableLinkWaitsForFirstFile: with no version, the stable link answers the waiting page
// until the draft is a bundle. The page listens to the stream and loads again.
func TestStableLinkWaitsForFirstFile(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "waiting")
	token := rec(t, e, out).LinkToken
	w := get(t, e, "/artifacts/"+token)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Waiting for the first edit") || !strings.Contains(body, "Title waiting") {
		t.Fatalf("%d %s", w.Code, body)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src http://example.com/artifacts/"+token+"/events") {
		t.Fatalf("csp %q", w.Header().Get("Content-Security-Policy"))
	}
	if !strings.Contains(body, "/artifacts/"+token+"/events") {
		t.Fatalf("no reload URL: %s", body)
	}
	// Two HTML files and no index.html still wait.
	draftWrite(t, out.Draft, "a.html", plainHTML)
	draftWrite(t, out.Draft, "b.html", plainHTML)
	if w = get(t, e, "/artifacts/"+token); w.Code != 200 || !strings.Contains(w.Body.String(), "Waiting for the first edit") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// An index.html serves the host page in place.
	draftWrite(t, out.Draft, "index.html", plainHTML)
	if w = get(t, e, "/artifacts/"+token); w.Code != 200 || !strings.Contains(w.Body.String(), "trebi-host") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// TestStableLinkFollowsDraft: the stable link frames the draft folder and follows it. Its page
// has follow, the events route, the timeline and the snapshot route, and no switch.
func TestStableLinkFollowsDraft(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "follow")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	edited := plainHTML + "<p>An edit after v1.</p>"
	draftWrite(t, out.Draft, "index.html", edited)
	token := rec(t, e, out).LinkToken
	w := get(t, e, "/artifacts/"+token)
	cfg := hostConfig(t, w.Body.String())
	if !cfg.Follow || cfg.State != "live" || cfg.Reload != "/artifacts/"+token+"/events" || cfg.Switch != "" ||
		cfg.VersionURL != "/artifacts/"+token+"/v/{n}" || cfg.LatestURL != "/artifacts/"+token || cfg.Snapshot != "/artifacts/"+token+"/snapshot" ||
		cfg.Export == nil || cfg.Export.URL != "/artifacts/"+token+"/export?draft=1" {
		t.Fatalf("follow: %+v", cfg)
	}
	if cfg.Timeline == nil || cfg.Timeline.Changed != 1 || len(cfg.Timeline.Versions) != 1 || cfg.Timeline.Versions[0].N != 1 {
		t.Fatalf("timeline: %+v", cfg.Timeline)
	}
	for _, want := range []string{"/artifacts/" + token + "/events", "/artifacts/" + token + "/snapshot"} {
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), want) {
			t.Fatalf("the CSP lacks %s: %q", want, w.Header().Get("Content-Security-Policy"))
		}
	}
	// The frame shows the edit, not v1.
	if got := get(t, e, "/a/"+cfg.Cap+"/index.html"); got.Code != 200 || got.Body.String() != edited {
		t.Fatalf("the frame does not show the draft: %d %q", got.Code, got.Body.String())
	}
}

func rec(t *testing.T, e *env, out artifact.ArtifactCreated) artifact.Record {
	t.Helper()
	r, ok := e.svc.Book().Get(out.Artifact.ID)
	if !ok {
		t.Fatal("no record")
	}
	return r
}

func TestLiveCapLastsTwelveHours(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "cap")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store, err := dirstore.New(filepath.Join(e.root, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ds := artifact.NewDraftStore(store, filepath.Join(e.root, "drafts"), nil)
	ds.SetStoreDir(filepath.Join(e.root, "store"))
	key, err := artifacts.LoadLinkKey(filepath.Join(e.root, "link.key"))
	if err != nil {
		t.Fatal(err)
	}
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	host, err := artifacts.NewHost(ds, key, artifacts.HostOptions{Now: clock, Elements: lib, Builds: ds})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := host.Link(ctx, out.Artifact.ID+artifact.DraftSuffix, 1, "owner", artifacts.DefaultLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	cap := strings.TrimSuffix(strings.TrimPrefix(l.HostURL, "/h/"), "/")
	now = now.Add(6 * time.Hour)
	if _, _, _, err := host.OpenLink(ctx, cap, "index.html", artifacts.OpenOpts{}); err != nil {
		t.Fatalf("the cap expired after 6 h: %v", err)
	}
	now = now.Add(7 * time.Hour)
	if _, _, _, err := host.OpenLink(ctx, cap, "index.html", artifacts.OpenOpts{}); err == nil {
		t.Fatal("the cap still opens after 13 h")
	}
}

// sseReader reads the events of one SSE stream. A comment line (": connected") is not an event.
type sseReader struct{ sc *bufio.Scanner }

// next gives the name and the data of the next event of the stream.
func (s *sseReader) next(t *testing.T) (string, string) {
	t.Helper()
	event := ""
	for s.sc.Scan() {
		line := s.sc.Text()
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			event = after
		}
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			return event, after
		}
	}
	t.Fatal("the stream ended before an event")
	return "", ""
}

// openStream serves the web handler of e and opens the SSE stream at path. The stream and the
// server close at the end of the test.
func openStream(t *testing.T, e *env, path string) *sseReader {
	t.Helper()
	srv := httptest.NewServer(webserver.NewArtifactRoutes(e.svc).Web())
	t.Cleanup(srv.Close)
	res, err := http.Get(srv.URL + path)
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	return &sseReader{sc: bufio.NewScanner(res.Body)}
}

// TestEventsStreamSendsTimeline: a stream gets the files of the draft, then the timeline. A change of the draft sends
// the paths, then a timeline that counts the change. A put sends the timeline with the new
// version.
func TestEventsStreamSendsTimeline(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "stream")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	events := openStream(t, e, "/artifacts/"+rec(t, e, out).LinkToken+"/events")
	if event, data := events.next(t); event != "tree" || !strings.Contains(data, `"index.html"`) {
		t.Fatalf("event %q data %q", event, data)
	}
	if event, data := events.next(t); event != "timeline" || data != `{"versions":[],"changed":1}` {
		t.Fatalf("event %q data %q", event, data)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		draftWrite(t, out.Draft, "b.html", plainHTML)
	}()
	if event, data := events.next(t); event != "files" || !strings.Contains(data, `"b.html"`) {
		t.Fatalf("event %q data %q", event, data)
	}
	if event, data := events.next(t); event != "timeline" || data != `{"versions":[],"changed":2}` {
		t.Fatalf("event %q data %q", event, data)
	}
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if event, data := events.next(t); event != "timeline" || !strings.Contains(data, `"n":1`) || !strings.Contains(data, `"changed":0`) {
		t.Fatalf("event %q data %q", event, data)
	}
}

func TestWatcherStopsWithoutClients(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "stop")
	token := rec(t, e, out).LinkToken
	srv := httptest.NewServer(webserver.NewArtifactRoutes(e.svc).Web())
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/artifacts/"+token+"/events", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if e.svc.HubCount() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.svc.HubCount(); n != 0 {
		t.Fatalf("the watcher stays: %d entries", n)
	}
	before := e.changes.count()
	draftWrite(t, out.Draft, "b.html", plainHTML)
	time.Sleep(600 * time.Millisecond)
	if e.changes.count() != before {
		t.Fatalf("a write with no viewer told of a change: %d", e.changes.count()-before)
	}
}

func TestDraftFrameThrottle(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "throttle")
	token := rec(t, e, out).LinkToken
	srv := httptest.NewServer(webserver.NewArtifactRoutes(e.svc).Web())
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/artifacts/"+token+"/events", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	before := e.changes.count() // artifact.created told of one
	for i := range 10 {
		draftWrite(t, out.Draft, "f"+string(rune('0'+i))+".html", plainHTML)
		time.Sleep(100 * time.Millisecond)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && e.changes.count()-before < 2 {
		time.Sleep(50 * time.Millisecond)
	}
	if n := e.changes.count() - before; n != 2 {
		t.Fatalf("draft changes %d, want 2", n)
	}
}

func TestDraftCommentsOff(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "comments")
	ctx := context.Background()
	list, err := e.comments.List(ctx, out.Artifact.ID+artifact.DraftSuffix, 0, artifacts.CommentsListArgs{})
	if err != nil || len(list) != 0 {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := e.comments.Add(ctx, out.Artifact.ID+artifact.DraftSuffix, 1, artifacts.CommentsAddArgs{Text: "hi"}); err != artifacts.ErrForbidden {
		t.Fatalf("add gave %v", err)
	}
}

func TestRowLiveIsStableLink(t *testing.T) {
	e := newEnv(t, 0)
	// A record with no draft folder has no live link.
	if err := e.svc.Book().Put(artifact.Record{ID: "orphan-7k2q", Name: "orphan", Target: "mac", UpdatedAt: time.Now().UTC(), LinkToken: "t"}); err != nil {
		t.Fatal(err)
	}
	orphan, err := e.svc.Detail("orphan")
	if err != nil || orphan.Artifact.Live != "" || orphan.Artifact.Draft != nil {
		t.Fatalf("%v row %+v", err, orphan.Artifact)
	}
	// The draft gives the stable link, with no version and with one.
	out := newArtifact(t, e, "with-draft")
	stable := webBase + "/artifacts/" + rec(t, e, out).LinkToken
	if out.Live != stable || strings.HasSuffix(out.Live, "/live") {
		t.Fatalf("live %q", out.Live)
	}
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if got := e.svc.List(artifact.Filter{}).Artifacts; len(got) != 2 || got[0].ID != out.Artifact.ID || got[0].Live != stable || got[0].Local != stable {
		t.Fatalf("rows %+v", got)
	}
}

// TestStableLinkWithoutVersionShowsDraft: with no version, the stable link shows the draft in
// place: 200, no redirect, and a timeline with no version.
func TestStableLinkWithoutVersionShowsDraft(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "nover")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	token := rec(t, e, out).LinkToken
	w := get(t, e, "/artifacts/"+token)
	if w.Code != 200 || w.Header().Get("Location") != "" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if cfg := hostConfig(t, w.Body.String()); !cfg.Follow || cfg.Timeline == nil || len(cfg.Timeline.Versions) != 0 || cfg.Timeline.Changed != 1 {
		t.Fatalf("config %+v", cfg)
	}
}

// TestStableLinkBadDraftShowsNewestVersion: a draft that is not a bundle and one saved version
// give the fixed view of the newest version, with the stream that counts the change.
func TestStableLinkBadDraftShowsNewestVersion(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "broken")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if err := os.Remove(filepath.Join(out.Draft, "index.html")); err != nil {
		t.Fatal(err)
	}
	// Two pages and no entry: the draft is not a bundle.
	draftWrite(t, out.Draft, "a.html", plainHTML)
	draftWrite(t, out.Draft, "b.html", plainHTML)
	token := rec(t, e, out).LinkToken
	cfg := pageConfig(t, e, "/artifacts/"+token)
	if cfg.N != 1 || cfg.Follow || cfg.State != "" || cfg.Reload != "/artifacts/"+token+"/events" || cfg.Export == nil || cfg.Export.URL != "/artifacts/"+token+"/export?v=1" ||
		cfg.Timeline == nil || cfg.Timeline.Changed != 3 {
		t.Fatalf("%+v", cfg)
	}
}

// TestLiveRedirectsToStable: the old live link goes to the stable link, and it keeps the query.
// An unknown token is a 404.
func TestLiveRedirectsToStable(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "old-link")
	token := rec(t, e, out).LinkToken
	w := get(t, e, "/artifacts/"+token+"/live?board=b.html")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/artifacts/"+token+"?board=b.html" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if w = get(t, e, "/artifacts/nope/live"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown token: %d", w.Code)
	}
}

// TestVersionPageIsFixed: a version page is a fixed view with the timeline. It takes the stream
// while the draft folder exists, and no stream after.
func TestVersionPageIsFixed(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "fixed")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	token := rec(t, e, out).LinkToken
	cfg := pageConfig(t, e, "/artifacts/"+token+"/v/1")
	if cfg.N != 1 || cfg.Follow || cfg.Reload != "/artifacts/"+token+"/events" || cfg.VersionURL != "/artifacts/"+token+"/v/{n}" || cfg.LatestURL != "/artifacts/"+token ||
		cfg.Timeline == nil || len(cfg.Timeline.Versions) != 1 {
		t.Fatalf("%+v", cfg)
	}
	if err := os.RemoveAll(out.Draft); err != nil {
		t.Fatal(err)
	}
	if cfg = pageConfig(t, e, "/artifacts/"+token+"/v/1"); cfg.Reload != "" {
		t.Fatalf("a stream with no draft: %+v", cfg)
	}
}

// TestWebSnapshotRoute: POST /artifacts/<token>/snapshot answers the save that the browser
// makes. An unknown token is a 404, and a draft that waits answers the error envelope of the
// host page.
func TestWebSnapshotRoute(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "snap", "page")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	token := rec(t, e, out).LinkToken
	w := post(t, e, "/artifacts/"+token+"/snapshot", `{}`)
	var ans artifact.ArtifactAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || w.Code != http.StatusOK || ans.Version != 1 || ans.Unchanged ||
		ans.Next.Next != "done" || ans.Next.Link != webBase+"/artifacts/"+token+"/v/1" {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	if det, err := e.svc.Detail(out.Artifact.ID); err != nil || len(det.Versions) != 1 || det.Versions[0].By != "browser" || det.Versions[0].Label != "snapshot" {
		t.Fatalf("%v %+v", err, det.Versions)
	}
	waiting := newKindArtifact(t, e, "snap-wait", "page")
	w = post(t, e, "/artifacts/"+rec(t, e, waiting).LinkToken+"/snapshot", `{}`)
	var envelope struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Error.Code != "invalid" || envelope.Error.Message != "The draft has no content yet." {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w = post(t, e, "/artifacts/nope/snapshot", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown token: %d", w.Code)
	}
}

// TestSnapshotSavesDraft: a snapshot saves a changed draft as a version with the label
// snapshot, by the caller. The copies do not move, one artifact.saved row names the caller and
// the label, and an open stream gets the new timeline.
func TestSnapshotSavesDraft(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "freeze")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude", Tickets: []string{"ACME-142"}})
	before := rec(t, e, out)
	draftWrite(t, out.Draft, "index.html", plainHTML+"<p>A change after v1.</p>")
	events := openStream(t, e, "/artifacts/"+before.LinkToken+"/events")
	if event, data := events.next(t); event != "tree" {
		t.Fatalf("event %q data %q", event, data)
	}
	if event, data := events.next(t); event != "timeline" || !strings.Contains(data, `"n":1`) || !strings.Contains(data, `"changed":1`) {
		t.Fatalf("event %q data %q", event, data)
	}
	if w := post(t, e, "/artifacts/"+before.LinkToken+"/snapshot", `{}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := rec(t, e, out)
	if len(got.Versions) != 2 || got.Versions[0].N != 2 || got.Versions[0].Label != "snapshot" || got.Versions[0].By != "browser" ||
		got.Versions[0].Local != webBase+"/artifacts/"+before.LinkToken+"/v/2" || got.Target != before.Target || got.Copies["mac"].Version != 1 || got.Copies["mac"].State != artifact.ArtifactPublished {
		t.Fatalf("record %+v", got)
	}
	rows := e.events.of("artifact.saved")
	if len(rows) != 2 {
		t.Fatalf("saved rows %+v", rows)
	}
	if row := rows[1]; row.ActorType != event.ActorHuman || row.Actor != "browser" || row.Via != "web" || row.Summary != "Saved freeze v2 of ACME-142 (snapshot)" ||
		string(row.Payload) != `{"from":"draft","id":"`+out.Artifact.ID+`","label":"snapshot","name":"freeze","target":"mac","tier":"A","version":2}` {
		t.Fatalf("row %+v payload %s", row, row.Payload)
	}
	if event, data := events.next(t); event != "timeline" || !strings.Contains(data, `"n":2`) || !strings.Contains(data, `"label":"snapshot"`) || !strings.Contains(data, `"changed":0`) {
		t.Fatalf("event %q data %q", event, data)
	}
}

// TestSnapshotWithNoChangeGivesNewest: a snapshot of a draft that is the newest version answers
// that version with Unchanged, and writes no event.
func TestSnapshotWithNoChangeGivesNewest(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "same")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	before := len(e.events.rows)
	token := rec(t, e, out).LinkToken
	w := post(t, e, "/artifacts/"+token+"/snapshot", `{}`)
	var ans artifact.ArtifactAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || w.Code != http.StatusOK || !ans.Unchanged || ans.Version != 1 ||
		ans.Next.Link != webBase+"/artifacts/"+token+"/v/1" || len(e.events.rows) != before {
		t.Fatalf("%d %v %+v rows %d", w.Code, err, ans, len(e.events.rows)-before)
	}
}

// TestSnapshotRefuses: each refusal answers with its status and its message.
func TestSnapshotRefuses(t *testing.T) {
	e := newEnv(t, 0)
	waiting := newKindArtifact(t, e, "snap-wait", "page")
	plain := newArtifact(t, e, "snap-plain")
	draftWrite(t, plain.Draft, "a.txt", "not a bundle")
	draftWrite(t, plain.Draft, "b.txt", "two files and no entry")
	if err := e.svc.Book().Put(artifact.Record{ID: "nodraft-7k2q", Name: "nodraft", Target: "mac", UpdatedAt: time.Now().UTC(), LinkToken: "nodraft-token"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, ref, message string }{
		{"no artifact", "nope", "No artifact nope."},
		{"no draft", "nodraft", "The artifact has no draft."},
		{"waiting", waiting.Artifact.ID, "The draft has no content yet."},
		{"not a bundle", plain.Artifact.ID, "index.html"},
	} {
		w := httptest.NewRecorder()
		v1Mux(e).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+c.ref+"/snapshot", nil))
		want := http.StatusBadRequest
		if c.name == "no artifact" {
			want = http.StatusNotFound
		}
		if w.Code != want || !strings.Contains(w.Body.String(), c.message) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}

// TestSnapshotRouteUsesCaller: POST /v1/artifacts/{id}/snapshot with the agent header saves the
// version by the agent.
func TestSnapshotRouteUsesCaller(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "agent-snap")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+out.Artifact.ID+"/snapshot", nil)
	r.Header.Set(app.AgentHeader, "claude s1")
	v1Mux(e).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	det, err := e.svc.Detail(out.Artifact.ID)
	if err != nil || len(det.Versions) != 1 || det.Versions[0].By != "claude s1" || det.Versions[0].Label != "snapshot" {
		t.Fatalf("%v %+v", err, det.Versions)
	}
	if rows := e.events.of("artifact.saved"); len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude s1" || rows[0].Via == "" {
		t.Fatalf("rows %+v", rows)
	}
}

// newKindArtifact makes an artifact of a starter kind and gives its record.
func newKindArtifact(t *testing.T, e *env, name, kind string) artifact.ArtifactCreated {
	t.Helper()
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: name, Title: "Title " + name, Kind: kind, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNewRecordsStarterSum(t *testing.T) {
	e := newEnv(t, 0)
	for _, c := range []struct{ kind, entry string }{{"page", "index.html"}, {"canvas", "canvas.json"}, {"doc", "doc.md"}} {
		out := newKindArtifact(t, e, "starter-"+c.kind, c.kind)
		r := rec(t, e, out)
		if !strings.HasPrefix(r.Starter, c.entry+":") || len(r.Starter) != len(c.entry)+1+64 {
			t.Fatalf("%s starter %q", c.kind, r.Starter)
		}
	}
	for _, c := range []struct{ name, kind string }{{"starter-none", ""}, {"starter-ds", "design-system"}} {
		out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: c.name, Title: "Title " + c.name, Kind: c.kind, Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if r := rec(t, e, out); r.Starter != "" {
			t.Fatalf("%s starter %q", c.name, r.Starter)
		}
	}
}

// TestStableLinkWaitingShowsWaitingPage: a starter draft gives the waiting page at the stable
// address. Its chip says that the newest state is in progress.
func TestStableLinkWaitingShowsWaitingPage(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "waiting-page", "page")
	w := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Waiting for the first edit") || !strings.Contains(body, "Title waiting-page") ||
		!strings.Contains(body, "Latest · in progress") || strings.Contains(body, "[YOUR HEADLINE]") {
		t.Fatalf("%d %s", w.Code, body)
	}
}

func TestStableLinkAfterFirstEditShowsPage(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "first-edit", "page")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	w := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "trebi-host") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestStableLinkDesignSystemInstallStaysWaiting(t *testing.T) {
	e := newEnv(t, 0)
	sys := designSystem(t, e, "acme-ds")
	out := newKindArtifact(t, e, "ds-wait", "page")
	if _, err := e.svc.Install(context.Background(), out.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, "claude"); err != nil {
		t.Fatal(err)
	}
	w := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Waiting for the first edit") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestStableLinkCanvasStarterWaits(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "canvas-starter", "canvas")
	token := rec(t, e, out).LinkToken
	if w := get(t, e, "/artifacts/"+token); w.Code != 200 || !strings.Contains(w.Body.String(), "Waiting for the first edit") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	draftWrite(t, out.Draft, "canvas.json", `{"v":3,"title":"Canvas starter","boards":{"Main.dc.html":{"x":0,"y":0,"w":400,"h":300}},"order":["Main.dc.html"],"notes":{}}`)
	draftWrite(t, out.Draft, "Main.dc.html", plainHTML)
	if w := get(t, e, "/artifacts/"+token); w.Code != 200 || !strings.Contains(w.Body.String(), "trebi-host") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestStateRoute(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "state", "page")
	token := rec(t, e, out).LinkToken
	get := func(tok string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/artifacts/"+tok+"/state", nil))
		return w
	}
	if w := get(token); w.Code != 200 || w.Body.String() != `{"waiting":true}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q %q", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
	}
	draftWrite(t, out.Draft, "index.html", plainHTML)
	if w := get(token); w.Code != 200 || w.Body.String() != `{"waiting":false}` {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	empty := newArtifact(t, e, "state-empty")
	if w := get(rec(t, e, empty).LinkToken); w.Code != 200 || w.Body.String() != `{"waiting":true}` {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w := get("nope-7k2q"); w.Code != 404 {
		t.Fatalf("unknown token: %d", w.Code)
	}
}

func TestWaitingPageCSP(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "csp", "page")
	token := rec(t, e, out).LinkToken
	w := get(t, e, "/artifacts/"+token)
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"connect-src http://example.com/artifacts/" + token + "/events http://example.com/artifacts/" + token + "/state",
		"frame-ancestors 'self'",
		"img-src data:",
		"script-src 'nonce-",
		"default-src 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("csp %q, want %q", csp, want)
		}
	}
	if strings.Contains(csp, "'unsafe-eval'") {
		t.Fatalf("csp %q", csp)
	}
	i := strings.Index(csp, "'nonce-") + len("'nonce-")
	nonce, _, _ := strings.Cut(csp[i:], "'")
	if nonce == "" || !strings.Contains(w.Body.String(), `nonce="`+nonce+`"`) {
		t.Fatalf("nonce %q in csp %q", nonce, csp)
	}
	if got := w.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options %q", got)
	}
}

func TestWaitingPageMarkAndTitle(t *testing.T) {
	e := newEnv(t, 0)
	out := newKindArtifact(t, e, "mark", "page")
	body := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken).Body.String()
	for _, want := range []string{
		"<title>Waiting · Title mark</title>",
		`rel="icon"`,
		artifacts.HostIcon(artifacts.HostWaiting),
		"Latest · in progress",
		"Waiting for the first edit",
		"The agent is writing <b>mark</b>. The page shows here as soon as it has content.",
		`role="status"`,
		`aria-busy="true"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("the page lacks %q: %s", want, body)
		}
	}
}

func TestWaitingHTMLEscapesTitle(t *testing.T) {
	e := newEnv(t, 0)
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "escape", Title: `Title <x> "y"`, Kind: "page", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	body := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken).Body.String()
	if !strings.Contains(body, "<title>Waiting · Title &lt;x&gt; &#34;y&#34;</title>") {
		t.Fatalf("title %s", body)
	}
	if strings.Contains(body, "<x>") {
		t.Fatalf("raw title %s", body)
	}
}

func TestRecordWithoutStarterNeverWaits(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "old-record")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	if r := rec(t, e, out); r.Starter != "" {
		t.Fatalf("starter %q", r.Starter)
	}
	if w := get(t, e, "/artifacts/"+rec(t, e, out).LinkToken); w.Code != 200 || !strings.Contains(w.Body.String(), "trebi-host") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestDraftStoreAssetFallback(t *testing.T) {
	root := t.TempDir()
	d, err := artifact.NewPageData(openState(t, t.TempDir()), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := upload(t, d, "logo.png", "image/png", pngBytes)
	if err := os.MkdirAll(filepath.Join(root, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := dirstore.New(filepath.Join(root, "store"))
	if err != nil {
		t.Fatal(err)
	}
	// Version 1 holds a file of the same name: it wins.
	vdir := bundle(t, map[string]string{"index.html": plainHTML, got.Path: "the file of the version"})
	if _, err := store.Put(context.Background(), "checklist", os.DirFS(vdir)); err != nil {
		t.Fatal(err)
	}
	ds := artifact.NewDraftStore(store, filepath.Join(root, "drafts"), nil)
	ds.SetAssets(filepath.Join(root, "pagedata"))
	ctx := context.Background()
	for _, c := range []struct{ id, want string }{{"checklist", "the file of the version"}, {"checklist@draft", string(pngBytes)}} {
		rc, f, err := ds.OpenFile(ctx, c.id, 1, got.Path)
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		// The store of the library gives the path with the separator of the platform (a backslash on Windows).
		if err != nil || string(raw) != c.want || f.MIME != "image/png" || f.SizeBytes != int64(len(c.want)) || filepath.ToSlash(f.Path) != got.Path {
			t.Fatalf("%s: %q, %+v, %v", c.id, raw, f, err)
		}
	}
	// Another upload shows through the version and the draft.
	svg := "<svg/>"
	got = upload(t, d, "mark.svg", "image/svg+xml", []byte(svg))
	for _, id := range []string{"checklist", "checklist@draft"} {
		rc, f, err := ds.OpenFile(ctx, id, 1, got.Path)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(raw) != svg || f.MIME != "image/svg+xml" || f.SHA256 == "" {
			t.Fatalf("%s: the upload through the page is %q, %+v", id, raw, f)
		}
	}
	// A missing file stays missing, and a path out of assets does not reach the folder.
	for _, p := range []string{"assets/nope.png", "assets/../nope.png", "assets/./nope.png", "nope.png", "assets/nested/nope.png"} {
		if _, _, err := ds.OpenFile(ctx, "checklist", 1, p); !errors.Is(err, artifacts.ErrNotFound) {
			t.Fatalf("%s gave %v; want not found", p, err)
		}
	}
}

// pngBytes is the head of a PNG file.
var pngBytes = artifact.PNGBytes

// upload sends a file to the uploads of the artifact checklist, as its page does, and gives its path.
func upload(t *testing.T, d *artifact.PageData, name, mime string, raw []byte) artifacts.AssetsPutResult {
	t.Helper()
	m := &artifacts.Manifest{Type: artifacts.KindApp, Entry: "index.html", Capabilities: map[string]json.RawMessage{"assets": json.RawMessage(`{}`)}}
	page := artifacts.Page{Version: artifacts.Version{ArtifactID: "checklist", N: 1, Manifest: m}, Cap: artifacts.Cap{ArtifactID: "checklist", N: 1, Viewer: artifacts.ViewerOwner}}
	args, _ := json.Marshal(artifacts.AssetsPutArgs{Name: name, MIME: mime, ContentBase64: base64.StdEncoding.EncodeToString(raw)})
	res, err := d.Assets().Handle(context.Background(), page, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "r1", Capability: artifacts.CapAssets, Method: "put", Args: args})
	out, ok := res.(artifacts.AssetsPutResult)
	if err != nil || !ok {
		t.Fatalf("%s: %v %+v", name, err, res)
	}
	return out
}
