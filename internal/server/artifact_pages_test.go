package server_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

const agentPage = `<!doctype html><html><body><h1>Preview</h1></body></html>`

// The pages of agents have the origin of the daemon, so no rule can trust the origin alone. A page is sandboxed
// (origin null), or its CSP permits no script and no call of an agent.
func TestNoAgentPageReachesV1(t *testing.T) {
	const webBase = "http://127.0.0.1:7690"
	root, book := t.TempDir(), session.NewBook("mbp", nil, nil)
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := artifact.MoveState(context.Background(), t.TempDir(), db); err != nil {
		t.Fatal(err)
	}
	comments := artifact.NewCommentStore(db, time.Now, func(artifact.CommentChange) {})
	host, drafts, err := artifact.NewHost(root, artifact.HostParts{Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	deps := artifact.Deps{DB: db, Root: root, Machine: "mbp", Store: drafts, Host: host, Sessions: book, Comments: comments,
		Web: func() string { return webBase }, Loopback: webBase}
	svc, err := artifact.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(agentPage), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Put(context.Background(), artifact.ArtifactPut{Dir: dir, Name: "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Detail("ui-preview")
	if err != nil {
		t.Fatal(err)
	}
	// A book makes the share: the service refuses a tailnet share on a Mac with no Tailscale.
	shares, err := artifact.NewShareBook(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	share, _, err := shares.Make(rec.Artifact.ID, artifact.ArtifactShareNew{}, "Ann")
	if err != nil {
		t.Fatal(err)
	}
	// A new start reads the share.
	if svc, err = artifact.NewService(deps); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(rec.Artifact.Local)
	if err != nil || u.Path == "" {
		t.Fatalf("no link in %+v: %v", rec.Artifact, err)
	}
	stable, shared := u.Path, "/share/"+share.Token

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	srv := server.NewServer(config.ServeConfig{Port: port, Tailscale: new(bool)}, func() notify.DaemonInfo { return notify.DaemonInfo{} }, nil,
		nil, book, nil)
	srv.HandleWeb([]string{"/a/", "/_t/", "/h/", "/artifacts/", "/share/", "/artifact-snapshots/", "/bridge", "/bridge/confirm"}, server.NewArtifactRoutes(svc).Web())
	srv.Handle(server.NewOpener(srv, nil, nil, time.Now).Routes()...)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, path string, header ...string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		var resp *http.Response
		for range 100 {
			if resp, err = client.Do(req); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	// get reads a page and gives its CSP. The body of a page must not be empty.
	get := func(path string) (http.Header, string) {
		t.Helper()
		resp, body := send("GET", path)
		if resp.StatusCode != http.StatusOK || body == "" {
			t.Fatalf("%s: %d %q", path, resp.StatusCode, body)
		}
		return resp.Header, resp.Header.Get("Content-Security-Policy")
	}
	directive := func(csp, name string) string {
		for d := range strings.SplitSeq(csp, ";") {
			if n, v, _ := strings.Cut(strings.TrimSpace(d), " "); n == name {
				return v
			}
		}
		return ""
	}
	sandbox := func(path, csp string) {
		t.Helper()
		if !strings.HasPrefix(csp, "sandbox") && !strings.Contains(csp, "; sandbox") || strings.Contains(csp, "allow-same-origin") {
			t.Errorf("%s is not sandboxed: %q", path, csp)
		}
	}
	sandboxed := func(path string) {
		t.Helper()
		_, csp := get(path)
		sandbox(path, csp)
	}
	// refused calls /v1 as a sandboxed page or a page with no script does: by a fetch with origin null, a form and a picture.
	refused := func(name string, origin string) {
		t.Helper()
		for _, method := range []string{"GET", "POST"} {
			for _, header := range [][]string{
				{"Origin", origin, "Content-Type", "application/json", server.CSRFHeader, "1"},
				{"Origin", origin, "Content-Type", "text/plain", "Sec-Fetch-Site", "same-origin"},
				{"Sec-Fetch-Site", "same-origin"},
				{"Sec-Fetch-Site", "cross-site"},
			} {
				if resp, body := send(method, "/v1/sessions", header...); resp.StatusCode != http.StatusForbidden {
					t.Errorf("%s: %s /v1 %v: %d %s", name, method, header, resp.StatusCode, body)
				}
			}
		}
	}

	page, err := svc.Host().Link(context.Background(), rec.Artifact.ID, 1, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	content := page.URL
	sandboxed(content)
	// The library has no page in this host: an HTML path has the sandbox on each answer.
	library, _ := send("GET", "/_t/elements@1/test.html")
	sandbox("/_t/elements@1/test.html", library.Header.Get("Content-Security-Policy"))
	refused("content", "null")

	for _, path := range []string{stable, page.HostURL, shared} {
		_, csp := get(path)
		scripts, connect := directive(csp, "script-src"), directive(csp, "connect-src")
		if scripts == "" || directive(csp, "default-src") != "'none'" {
			t.Errorf("%s: %q", path, csp)
		}
		for _, src := range strings.Fields(scripts) {
			if !strings.HasSuffix(src, "/_t/") {
				t.Errorf("%s runs a script of %s", path, src)
			}
		}
		for _, src := range strings.Fields(connect) {
			if src == "'self'" || strings.Contains(src, "/v1") || strings.HasSuffix(src, strconv.Itoa(port)) || strings.HasSuffix(src, strconv.Itoa(port)+"/") {
				t.Errorf("%s can call %s", path, src)
			}
		}
		refused(path, "null")
	}

	// The UI shows an owner page in a frame. No other page can be framed.
	for _, c := range []struct{ path, frame, ancestors string }{
		{stable, "SAMEORIGIN", "'self'"}, {stable + "/v/1", "SAMEORIGIN", "'self'"}, {shared, "DENY", ""}, {page.HostURL, "DENY", ""},
	} {
		h, csp := get(c.path)
		if got := h.Get("X-Frame-Options"); got != c.frame || directive(csp, "frame-ancestors") != c.ancestors {
			t.Errorf("%s: X-Frame-Options %q, %q", c.path, got, csp)
		}
	}

	for _, path := range []string{stable + "/export?format=html", shared + "/export?format=html"} {
		h, _ := get(path)
		if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %v", path, h)
		}
	}
	if resp, _ := send("HEAD", "/go/work"); directive(resp.Header.Get("Content-Security-Policy"), "default-src") != "'none'" {
		t.Errorf("/go/: %v", resp.Header)
	}
	// The bridge takes no call of a sandboxed page, and its JSON answer to a host page runs nothing.
	for _, path := range []string{"/bridge", "/bridge/confirm"} {
		if resp, body := send("POST", path, "Content-Type", "application/json", "Origin", "null"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s from a sandboxed page: %d %s", path, resp.StatusCode, body)
		}
		resp, _ := send("POST", path, "Content-Type", "application/json", "Origin", base)
		if h := resp.Header; h.Get("Content-Security-Policy") != "sandbox" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: %d %v", path, resp.StatusCode, h)
		}
	}
	// An answer of /v1 can hold a log or a diff of an agent: no browser runs it.
	for _, path := range []string{"/v1/whoami", "/v1/sessions", "/v1/none"} {
		resp, _ := send("GET", path)
		if h := resp.Header; h.Get("Content-Security-Policy") != "sandbox" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s: %v", path, h)
		}
	}
}
