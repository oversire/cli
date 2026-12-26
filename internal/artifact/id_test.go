package artifact_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

func TestSlug(t *testing.T) {
	if got := artifact.Slug("Login Flow!"); got != "login-flow" {
		t.Fatalf("got %q", got)
	}
	if got := artifact.Slug(""); got != "artifact" {
		t.Fatalf("empty gives %q", got)
	}
	long := strings.Repeat("a", 39) + "-" + strings.Repeat("b", 40)
	got := artifact.Slug(long)
	if len(got) > 40 || got != strings.Repeat("a", 39) {
		t.Fatalf("long gives %q (%d)", got, len(got))
	}
}

// fixedReader gives the same bytes on each read, so NewID makes a chosen suffix.
type fixedReader struct {
	b    byte
	left int
}

func (r *fixedReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = r.b
		r.left--
	}
	return len(p), nil
}

func TestNewIDRetriesOnClash(t *testing.T) {
	used := map[string]bool{"login-flow-0000": true}
	// The first suffix is 0000 (used), the second is 1111 (free).
	buf := &bytes.Buffer{}
	buf.Write([]byte{0, 0, 0, 0})
	buf.Write([]byte{1, 1, 1, 1})
	id, err := artifact.NewID("login-flow", used, buf)
	if err != nil || id != "login-flow-1111" {
		t.Fatalf("%s %v", id, err)
	}
	// Eight clashes give errNoID.
	buf = &bytes.Buffer{}
	for range 8 {
		buf.Write([]byte{0, 0, 0, 0})
	}
	if _, err := artifact.NewID("login-flow", used, buf); !errors.Is(err, artifact.ErrNoID) {
		t.Fatalf("eight clashes give %v", err)
	}
}

func TestPutWithoutTicket(t *testing.T) {
	e := newEnv(t, 0)
	ans := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "solo"})
	if len(ans.Artifact.Tickets) != 0 || ans.Artifact.Project != "" || ans.Artifact.Target != "mac" {
		t.Fatalf("row %+v", ans.Artifact)
	}
}

func TestPutByNameAddsVersion(t *testing.T) {
	e := newEnv(t, 0)
	one := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "login-flow"})
	two := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>two</p>"}), Name: "login-flow"})
	if one.Version != 1 || two.Version != 2 || two.Artifact.ID != one.Artifact.ID || two.Artifact.Latest != 2 {
		t.Fatalf("%+v %+v", one, two)
	}
}

func TestPutDerivedNameGetsNumber(t *testing.T) {
	e := newEnv(t, 0)
	dir := func(name string) string {
		d := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "index.html"), []byte(plainHTML), 0o600); err != nil {
			t.Fatal(err)
		}
		return d
	}
	one := e.put(artifact.ArtifactPut{Dir: dir("preview")})
	two := e.put(artifact.ArtifactPut{Dir: dir("preview")})
	if one.Artifact.Name != "preview" || two.Artifact.Name != "preview-2" || one.Artifact.ID == two.Artifact.ID {
		t.Fatalf("%+v %+v", one.Artifact, two.Artifact)
	}
}

func TestPutRefusesBadTicket(t *testing.T) {
	e := newEnv(t, 0)
	_, err := e.svc.Put(context.Background(), artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "bad", Tickets: []string{"x"}})
	if !app.Invalid.Of(err) {
		t.Fatalf("err %v", err)
	}
	if page := e.svc.List(artifact.Filter{}); len(page.Artifacts) != 0 {
		t.Fatalf("stored %+v", page.Artifacts)
	}
}

func TestNameReserved(t *testing.T) {
	e := newEnv(t, 0)
	for _, name := range []string{"pending", "move", "pull"} {
		_, err := e.svc.Put(context.Background(), artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: name})
		if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A folder named pull with no name gets the name pull-2.
	dir := filepath.Join(t.TempDir(), "pull")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	ans := e.put(artifact.ArtifactPut{Dir: dir})
	if ans.Artifact.Name != "pull-2" {
		t.Fatalf("name %q", ans.Artifact.Name)
	}
}

func TestListRecentOrder(t *testing.T) {
	e := newEnv(t, 0)
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	names := []string{"one", "two", "three"}
	for i, name := range names {
		ans := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: name})
		rec, _ := e.svc.Book().Get(ans.Artifact.ID)
		rec.UpdatedAt = base.Add(time.Duration(i) * time.Hour)
		if err := e.svc.Book().Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	page := e.svc.List(artifact.Filter{})
	if len(page.Artifacts) != 3 || page.Artifacts[0].Name != "three" || page.Artifacts[1].Name != "two" || page.Artifacts[2].Name != "one" {
		t.Fatalf("order %+v", page.Artifacts)
	}
	if page := e.svc.List(artifact.Filter{Limit: 2}); len(page.Artifacts) != 2 || page.Artifacts[0].Name != "three" || page.Artifacts[1].Name != "two" {
		t.Fatalf("limit %+v", page.Artifacts)
	}
	// A ticket filter matches a second ticket.
	rec, _ := e.svc.Book().ByName("one")
	rec.Tickets = []string{"ACME-1", "WEB-2"}
	if err := e.svc.Book().Put(rec); err != nil {
		t.Fatal(err)
	}
	if page := e.svc.List(artifact.Filter{Ticket: "WEB-2"}); len(page.Artifacts) != 1 || page.Artifacts[0].Name != "one" {
		t.Fatalf("ticket %+v", page.Artifacts)
	}
}

// v1Root makes the files of a v1 daemon: a bare book, store folders, portable copies and
// comments keyed by the old id.
func v1Root(t *testing.T, records map[string]artifact.V1Record) string {
	t.Helper()
	root := t.TempDir()
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "records.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestMigrateV1Book(t *testing.T) {
	root := v1Root(t, map[string]artifact.V1Record{
		"acme-142.ui-preview": {Key: "ACME-142", Tracker: map[string]string{"mac": "http://x/mac"}, Record: artifact.Record{
			Name: "ui-preview", Kind: "html", Tier: "A", Target: "mac", Copies: map[string]artifact.ArtifactCopy{},
			Versions: []artifact.ArtifactVersion{{N: 1}}, Comments: 1, LinkToken: strings.Repeat("a", 32),
		}},
		"web-3.ui-preview": {Key: "WEB-3", Tracker: map[string]string{}, Record: artifact.Record{
			Name: "ui-preview", Kind: "html", Tier: "A", Target: "mac", Copies: map[string]artifact.ArtifactCopy{},
			Versions: []artifact.ArtifactVersion{{N: 1}}, LinkToken: strings.Repeat("b", 32),
		}},
	})
	for _, legacy := range []string{"acme-142.ui-preview", "web-3.ui-preview"} {
		if err := os.MkdirAll(filepath.Join(root, "store", legacy, "1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "store", legacy, "1", "index.html"), []byte(plainHTML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	comments := map[string][]artifacts.Comment{
		"acme-142.ui-preview": {{ID: "c1", ArtifactID: "acme-142.ui-preview", Version: 1, Text: "hi"}},
	}
	raw, _ := json.Marshal(comments)
	if err := os.WriteFile(filepath.Join(root, "comments.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := artifact.Migrate(root, time.Now)
	if err != nil || rep.Moved != 2 || len(rep.Renamed) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	book, err := artifact.OpenBook(filepath.Join(root, "records.json"))
	if err != nil {
		t.Fatal(err)
	}
	var first, second artifact.Record
	for _, rec := range book.Records() {
		switch rec.Legacy {
		case "acme-142.ui-preview":
			first = rec
		case "web-3.ui-preview":
			second = rec
		}
	}
	if first.Name != "ui-preview" || second.Name != "web-3-ui-preview" || first.ID == "" || second.ID == "" {
		t.Fatalf("names %+v %+v", first, second)
	}
	if first.Tickets[0] != "ACME-142" || first.Project != "ACME" || first.Tracker["ACME-142"]["mac"] != "http://x/mac" {
		t.Fatalf("first %+v", first)
	}
	if first.LinkToken != strings.Repeat("a", 32) || second.LinkToken != strings.Repeat("b", 32) {
		t.Fatalf("tokens %+v %+v", first.LinkToken, second.LinkToken)
	}
	for _, rec := range []artifact.Record{first, second} {
		if _, err := os.Stat(filepath.Join(root, "store", rec.ID, "1", "index.html")); err != nil {
			t.Fatalf("store of %s: %v", rec.ID, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "store", "acme-142.ui-preview")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old folder stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "records.v1.json")); err != nil {
		t.Fatalf("records.v1.json: %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(root, "comments.json"))
	if err != nil {
		t.Fatal(err)
	}
	var moved map[string][]artifacts.Comment
	if err := json.Unmarshal(raw, &moved); err != nil {
		t.Fatal(err)
	}
	if len(moved) != 1 || moved[first.ID][0].ArtifactID != first.ID || moved[first.ID][0].ID != "c1" {
		t.Fatalf("comments %s", raw)
	}
	// A second run changes nothing.
	rep2, err := artifact.Migrate(root, time.Now)
	if err != nil || rep2.Moved != 0 || len(rep2.Renamed) != 0 {
		t.Fatalf("second run %+v %v", rep2, err)
	}
}

func TestMigrateResumes(t *testing.T) {
	root := v1Root(t, map[string]artifact.V1Record{
		"acme-142.ui-preview": {Key: "ACME-142", Tracker: map[string]string{}, Record: artifact.Record{
			Name: "ui-preview", Kind: "html", Tier: "A", Target: "mac", Copies: map[string]artifact.ArtifactCopy{},
			Versions: []artifact.ArtifactVersion{{N: 1}}, LinkToken: strings.Repeat("c", 32),
		}},
	})
	// The folder already moved: a crash after the rename, before the book was written.
	if err := os.MkdirAll(filepath.Join(root, "store", "ui-preview-1111", "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	rep, err := artifact.Migrate(root, time.Now)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	book, err := artifact.OpenBook(filepath.Join(root, "records.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Records()) != 1 {
		t.Fatalf("records %+v", book.Records())
	}
}

func TestStableLinkAfterMigration(t *testing.T) {
	root := v1Root(t, map[string]artifact.V1Record{
		"acme-142.ui-preview": {Key: "ACME-142", Tracker: map[string]string{}, Record: artifact.Record{
			Name: "ui-preview", Kind: "html", Tier: "A", Target: "mac", Copies: map[string]artifact.ArtifactCopy{},
			Versions: []artifact.ArtifactVersion{{N: 1}}, LinkToken: strings.Repeat("d", 32),
		}},
	})
	if err := os.MkdirAll(filepath.Join(root, "store", "acme-142.ui-preview", "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "store", "acme-142.ui-preview", "1", "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	comments, err := artifact.OpenCommentStore(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = comments.Close() })
	host, store, err := artifact.NewHost(root, artifact.HostParts{Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := artifact.NewService(artifact.Deps{Root: root, Machine: "mbp", Store: store, Host: host, Web: func() string { return webBase }, Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+strings.Repeat("d", 32), nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="trebi-host"`) {
		t.Fatalf("stable %d %s", w.Code, w.Body)
	}
}

func TestVersionLinkStable(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	rec, _ := e.svc.Book().ByName("ui-preview")
	// The clock moves one hour: the version link mints a fresh cap.
	e.svc.SetNow(func() time.Time { return time.Now().Add(time.Hour) })
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+rec.LinkToken+"/v/1", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="trebi-host"`) {
		t.Fatalf("version %d %s", w.Code, w.Body)
	}
}

// capOf takes the page key of the content link of a host page and gives its fields: the
// artifact id, the version and the unix expiry.
func capOf(t *testing.T, page string) (string, int, int64) {
	t.Helper()
	m := regexp.MustCompile(`/a/([A-Za-z0-9_-]+)\.[A-Za-z0-9_-]+/`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the host page has no content link: %s", page)
	}
	raw, err := base64.RawURLEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		A string `json:"a"`
		N int    `json:"n"`
		X int64  `json:"x"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	return w.A, w.N, w.X
}

func TestStableLinkServesHostPageInPlace(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	rec, _ := e.svc.Book().ByName("ui-preview")
	before := time.Now()
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+rec.LinkToken, nil))
	page := w.Body.String()
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(page, `id="trebi-host"`) {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("Content-Type"), page)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control %q", got)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src") || !strings.Contains(csp, "/a/") {
		t.Fatalf("csp %q", csp)
	}
	// The stable page frames the draft folder, which holds the files that the put copied.
	a, n, x := capOf(t, page)
	if a != rec.ID+artifact.DraftSuffix || n != 1 {
		t.Fatalf("cap %s v%d", a, n)
	}
	// The page key lives DefaultLinkTTL: 12 h after now, plus or minus a minute.
	if d := time.Unix(x, 0).Sub(before); d < 12*time.Hour-time.Minute || d > 12*time.Hour+time.Minute {
		t.Fatalf("the cap lasts %v", d)
	}
}

func TestVersionLinkServesInPlace(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>v2</p>"}), Name: "ui-preview"})
	rec, _ := e.svc.Book().ByName("ui-preview")
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+rec.LinkToken+"/v/1", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="trebi-host"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if a, n, _ := capOf(t, w.Body.String()); a != rec.ID || n != 1 {
		t.Fatalf("cap %s v%d", a, n)
	}
	w = httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, webBase+"/artifacts/"+rec.LinkToken+"/v/9", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("an unknown version gave %d", w.Code)
	}
}

func TestSetTicketsWritesEventsAndLink(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-1"}, To: "mac"})
	e.app.calls = nil
	row, err := e.svc.SetTickets(context.Background(), "ui-preview", artifact.ArtifactTickets{Add: []string{"A-1"}}, "agent x")
	if err != nil {
		t.Fatal(err)
	}
	if len(row.Tickets) != 2 || row.Tickets[1] != "A-1" {
		t.Fatalf("row %+v", row)
	}
	added := e.events.of("artifact.ticket_added")
	if len(added) != 1 || added[0].Item != "A-1" || added[0].Actor != "agent x" || added[0].ActorType != event.ActorAgent {
		t.Fatalf("added %+v", added)
	}
	if links := e.app.links(); len(links) != 1 || !strings.Contains(string(links[0].Args), `"A-1"`) {
		t.Fatalf("links %+v", links)
	}
	if n := e.changes.count(); n != 2 {
		t.Fatalf("changes %d", n)
	}
	e.app.calls = nil
	row, err = e.svc.SetTickets(context.Background(), "ui-preview", artifact.ArtifactTickets{Remove: []string{"A-1"}}, "")
	if err != nil || len(row.Tickets) != 1 {
		t.Fatalf("%v %+v", err, row)
	}
	if removed := e.events.of("artifact.ticket_removed"); len(removed) != 1 {
		t.Fatalf("removed %+v", removed)
	}
	if links := e.app.links(); len(links) != 0 {
		t.Fatalf("a remove wrote a link: %+v", links)
	}
}

func TestEventItemIsFirstTicket(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"B-2", "A-1"}})
	saved := e.events.of("artifact.saved")
	if len(saved) != 1 || saved[0].Item != "B-2" {
		t.Fatalf("saved %+v", saved)
	}
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "solo"})
	saved = e.events.of("artifact.saved")
	if len(saved) != 2 || saved[1].Item != "" || !strings.Contains(string(saved[1].Payload), `"id":"`) {
		t.Fatalf("no ticket %+v", saved[1])
	}
}
