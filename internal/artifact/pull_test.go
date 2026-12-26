package artifact_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

func TestClaudeSlug(t *testing.T) {
	if s, err := artifact.ClaudeSlug("https://claude.ai/artifact/S3tD"); err != nil || s != "S3tD" {
		t.Fatalf("%q %v", s, err)
	}
	if s, err := artifact.ClaudeSlug("https://claude.ai/code/artifact/9f2c1a"); err != nil || s != "9f2c1a" {
		t.Fatalf("%q %v", s, err)
	}
	for _, link := range []string{"https://example.com/artifact/x", "https://claude.ai/public/x", "not a link", ""} {
		if _, err := artifact.ClaudeSlug(link); err == nil || !strings.Contains(err.Error(), "is not a claude.ai artifact link.") {
			t.Errorf("%q: %v", link, err)
		}
	}
}

func TestPullAnswersReadWithMCP(t *testing.T) {
	e := newEnv(t, 0)
	inbox := filepath.Join(e.root, "inbox", "pull-flow")
	// A file of a read that stopped halfway must go.
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "stale.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow"})
	if err != nil {
		t.Fatal(err)
	}
	n := ans.Next
	want := inbox + "/"
	if n.Next != "read_with_mcp" || n.Tool == "" || n.Slug != "S3tD" || n.SaveTo != want || n.Name != "flow" {
		t.Fatalf("next %+v", n)
	}
	if n.Then != fmt.Sprintf("oversire artifact pull https://claude.ai/artifact/S3tD --dir %s --ticket ACME-142 --name flow", want) {
		t.Fatalf("then %q", n.Then)
	}
	entries, err := os.ReadDir(inbox)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the inbox is not empty: %v %v", err, entries)
	}
	// The read stores nothing.
	if ans.Version != 0 || ans.Artifact.ID != "" {
		t.Fatalf("answer %+v", ans)
	}
	if _, ok := e.svc.Book().ByName("flow"); ok {
		t.Fatal("the read stored a record")
	}
	if len(e.events.rows) != 0 || len(e.app.links()) != 0 {
		t.Fatal("the read wrote something")
	}
	// The name defaults to the slug of the page.
	ans, err = e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}})
	if err != nil || ans.Next.Name != "s3td" {
		t.Fatalf("%v %+v", err, ans.Next)
	}
}

func TestPullStoresTierA(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	// A pull from a Claude session links the artifact to it, with the cause pull.
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseWorking, "", 0)
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{
		Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1", Harness: "claude", Caller: claudeCaller("h1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Version != 1 || ans.Next.Next != "done" || ans.Next.Link != "https://claude.ai/artifact/S3tD" {
		t.Fatalf("answer %+v", ans)
	}
	if !ans.SessionLink.Linked() || ans.Artifact.Session.State != artifact.ArtifactSessionQueued {
		t.Fatalf("note %+v", ans.SessionLink)
	}
	if ans.Artifact.Target != "claude:btd" || ans.Artifact.Copy.State != artifact.ArtifactPublished || ans.Artifact.Copy.Unchecked ||
		ans.Artifact.Copy.URL != "https://claude.ai/artifact/S3tD" {
		t.Fatalf("row %+v", ans.Artifact)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if rec.Target != "claude:btd" || rec.Tier != "A" || rec.Kind != "html" || len(rec.Versions) != 1 || rec.Versions[0].By != "claude" ||
		rec.Versions[0].N != 1 || rec.LinkToken == "" || rec.Session == nil || rec.Session.Cause != "pull" || rec.Session.Session != "cli:h1" {
		t.Fatalf("record %+v", rec)
	}
	links := e.app.links()
	if len(links) != 1 || !strings.Contains(string(links[0].Args), "https://claude.ai/artifact/S3tD") ||
		!strings.Contains(string(links[0].Args), "Claude · btd") {
		t.Fatalf("links %+v", links)
	}
	rows := e.events.of("artifact.saved")
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude" || rows[0].Via != "cli" {
		t.Fatalf("saved %+v", rows)
	}
	// The inbox folder goes with the files.
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the inbox folder stays: %v", err)
	}

	// A page that names the runtime and the Claude bridge only in prose stays on This Mac.
	e3 := newEnv(t, 0)
	e3.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir3 := filepath.Join(e3.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir3, 0o700); err != nil {
		t.Fatal(err)
	}
	prose := `<!doctype html><html><body><p>scripts only from /_t/</p><code>claude.use(name)</code></body></html>`
	if err := os.WriteFile(filepath.Join(dir3, "index.html"), []byte(prose), 0o600); err != nil {
		t.Fatal(err)
	}
	ans3, err := e3.svc.Pull(context.Background(), artifact.ArtifactPull{
		Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir3, Session: "h1", Harness: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans3.Version != 1 || ans3.Next.Next != "done" {
		t.Fatalf("answer %+v", ans3)
	}
	rec3, _ := e3.svc.Book().ByName("flow")
	if rec3.Tier != "A" || len(rec3.Uses) != 0 {
		t.Fatalf("record %+v", rec3)
	}

	// Without a session, the account of the project target names the account and the copy is unchecked.
	e2 := newEnv(t, 0)
	if err := e2.svc.SetTargets(artifact.ArtifactTargets{Projects: map[string]string{"ACME": "claude:btd"}}); err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(e2.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	ans2, err := e2.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir2})
	if err != nil {
		t.Fatal(err)
	}
	if ans2.Artifact.Target != "claude:btd" || !ans2.Artifact.Copy.Unchecked {
		t.Fatalf("row %+v", ans2.Artifact)
	}
}

func TestPullRefusesTierB(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"trebi.json": `{"type":"doc"}`, "doc.md": "# Hi\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"})
	if err != nil || ans.Next.Next != "refused" || ans.Next.Reason == "" || ans.Version != 0 {
		t.Fatalf("%v %+v", err, ans)
	}
	if _, ok := e.svc.Book().ByName("flow"); ok {
		t.Fatal("a refused pull stored a version")
	}
	if len(e.app.links()) != 0 || len(e.events.rows) != 0 {
		t.Fatal("a refused pull wrote something")
	}
	// The folder stays: only an import removes it.
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the folder is gone: %v", err)
	}
}

func TestPullRefusesDirOutsideInbox(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"})
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "inbox") {
		t.Fatalf("outside: %v", err)
	}
	_, err = e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: "rel/flow", Session: "h1"})
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative: %v", err)
	}
	if _, ok := e.svc.Book().ByName("flow"); ok {
		t.Fatal("a refused folder stored a version")
	}
}

func TestPullArgs(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   artifact.ArtifactPull
		kind app.Kind
		text string
	}{
		{"bad link", artifact.ArtifactPull{Link: "https://example.com/artifact/x", Tickets: []string{"ACME-142"}, Name: "flow"}, app.Invalid, "claude.ai artifact link"},
		{"bad key", artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"nope"}, Name: "flow"}, app.Invalid, "ticket key"},
		{"bad name", artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "!!!"}, app.Invalid, "artifact name"},
		{"no account", artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir}, app.Invalid, "Give the account"},
	}
	for _, c := range cases {
		_, err := e.svc.Pull(context.Background(), c.in)
		if !c.kind.Of(err) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.text != "" && !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %q does not contain %q", c.name, err, c.text)
		}
	}
}

// designInbox writes the inbox of a Claude Design canvas as the steps of the pull save it
// (OVERSIRE-1011): project/ with the canvas, two boards that load the runtime of claude.ai and
// a design system, and the upload in assets/. It gives the folder.
func designInbox(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"project/canvas.json":       `{"v":3,"title":"Spring menu","pages":[{"id":"menu","name":"Menu"}],"boards":{"Main.dc.html":{"x":0,"y":0,"w":800,"h":600,"title":"Menu","page":"menu","expand":"fill","radius":12},"Orders.dc.html":{"x":900,"y":0,"w":800,"h":600,"title":"Orders"}},"order":["Main.dc.html","Orders.dc.html"],"notes":{"row":{"x":0,"y":-120,"text":"Menu","kind":"title1","maxW":1600}}}`,
		"project/Main.dc.html":      `<!doctype html><html><head><script src="./support.js"></script><link rel="stylesheet" href="ds/menu/style.css"></head><body><img src="/_blob/a1"><img src="https://claude.ai/_blob/a1"></body></html>`,
		"project/Orders.dc.html":    `<!doctype html><html><head><script defer src='./support.js'></script></head><body><p>Orders</p></body></html>`,
		"project/support.js":        "// the runtime of claude.ai",
		"project/ds/menu/tokens":    "color:#2B2622\n",
		"project/ds/menu/style.css": "body{background:url(/_blob/a1)}\n.hero{background-image:url(/_blob/missing)}\n",
		"assets/blob-a1.png":        "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\nIDATx\x9cc\x00\x01\x00\x00\x05\x00\x01\r\n-\xb4\x00\x00\x00\x00IEND\xaeB`\x82",
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPullOfferSteps(t *testing.T) {
	e := newEnv(t, 0)
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow"})
	if err != nil {
		t.Fatal(err)
	}
	n := ans.Next
	// An agent that reads no steps still has the tool.
	if n.Tool != "read_artifact" || n.Slug != "S3tD" {
		t.Fatalf("next %+v", n)
	}
	want := []artifact.ArtifactReadStep{
		{Tool: "list_files"},
		{Tool: "read_file", For: "each file", SaveAs: "<save_to>/<path>"},
		{Tool: "list_assets"},
		{Tool: "read_asset", For: "each upload", SaveAs: "<save_to>/assets/blob-<id>"},
	}
	if len(n.Steps) != len(want) {
		t.Fatalf("steps %+v", n.Steps)
	}
	for i, w := range want {
		got := n.Steps[i]
		if got.Tool != w.Tool || got.For != w.For || got.SaveAs != w.SaveAs || (i == 0) != (got.Note != "") {
			t.Errorf("step %d = %+v; want %+v", i, got, w)
		}
	}
}

func TestNormalizeDesign(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	designInbox(t, dir)
	design, warnings, err := artifact.NormalizeDesign(dir)
	if err != nil || !design {
		t.Fatalf("%v design=%v warnings=%v", err, design, warnings)
	}
	// The files are at the top, the runtime is gone, and the folder is a canvas.
	for _, gone := range []string{"project", "support.js", "ds/menu/support.js"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s stays: %v", gone, err)
		}
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "trebi.json"))
	if err != nil || strings.TrimSpace(string(manifest)) != `{"type":"canvas"}` {
		t.Fatalf("trebi.json %q %v", manifest, err)
	}
	board, err := os.ReadFile(filepath.Join(dir, "Main.dc.html"))
	if err != nil {
		t.Fatal(err)
	}
	// Each reference points to the upload, from the folder of the file; the rest stays.
	for _, want := range []string{`src="assets/blob-a1.png"`, `href="ds/menu/style.css"`, `<script src="./support.js"`} {
		if !strings.Contains(string(board), want) {
			t.Errorf("the board lost %q: %s", want, board)
		}
	}
	if strings.Contains(string(board), "/_blob/") {
		t.Errorf("the board keeps a reference of claude.ai: %s", board)
	}
	css, err := os.ReadFile(filepath.Join(dir, "ds/menu/style.css"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "url(../../assets/blob-a1.png)") || !strings.Contains(string(css), "url(/_blob/missing)") {
		t.Errorf("the style %q", css)
	}
	if warnings == nil || len(warnings) != 1 || !strings.Contains(warnings[0], "/_blob/missing") {
		t.Errorf("warnings %v", warnings)
	}
	// A folder with no Design canvas changes nothing.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	if design, _, err := artifact.NormalizeDesign(other); err != nil || design {
		t.Fatalf("a plain page: %v %v", design, err)
	}
	if entries, _ := os.ReadDir(other); len(entries) != 1 {
		t.Errorf("a plain page got %d entries", len(entries))
	}
}

func TestNormalizeDesignRefusesEscape(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inbox", "acme-142.flow")
	if err := os.MkdirAll(filepath.Join(dir, "project"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project", "canvas.json"), []byte(`{"v":3,"boards":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link that leaves the folder: the name sorts before canvas.json, so the check meets it first.
	link := filepath.Join(dir, "project", "a-link")
	if err := os.Symlink(filepath.Join(dir, "..", ".."), link); err != nil {
		t.Fatal(err)
	}
	_, _, err := artifact.NormalizeDesign(dir)
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a link: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	// A name that exists at the top already.
	if err := os.WriteFile(filepath.Join(dir, "canvas.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = artifact.NormalizeDesign(dir)
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "exists already") {
		t.Fatalf("a name that exists: %v", err)
	}
	// A refusal moves nothing: the folder of the canvas is as it was.
	if raw, err := os.ReadFile(filepath.Join(dir, "project", "canvas.json")); err != nil || string(raw) != `{"v":3,"boards":{}}` {
		t.Fatalf("the project folder changed: %q %v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "canvas.json")); err != nil || string(raw) != "{}" {
		t.Fatalf("the top changed: %q %v", raw, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("the folder got %d entries", len(entries))
	}
}

func TestPullStoresDesignCanvas(t *testing.T) {
	e := newEnv(t, 0)
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	designInbox(t, dir)
	// No session and no account: a Design canvas stays on This Mac.
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Version != 1 || ans.Next.Next != "done" || ans.Next.Link == "" || ans.Artifact.Target != "mac" ||
		ans.Artifact.Copy.State != artifact.ArtifactPublished || ans.Artifact.Kind != "canvas" || ans.Artifact.Tier != "B" {
		t.Fatalf("answer %+v", ans)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if !rec.Design || rec.Source != "https://claude.ai/artifact/S3tD" || rec.Target != "mac" || rec.Kind != "canvas" || rec.Tier != "B" ||
		len(rec.Versions) != 1 || rec.Copies["mac"].State != artifact.ArtifactPublished || len(rec.Copies) != 1 {
		t.Fatalf("record %+v", rec)
	}
	links := e.app.links()
	if len(links) != 1 || !strings.Contains(string(links[0].Args), rec.Copies["mac"].URL) || !strings.Contains(string(links[0].Args), "This Mac") {
		t.Fatalf("links %+v", links)
	}
	rows := e.events.of("artifact.saved")
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude" {
		t.Fatalf("saved %+v", rows)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the inbox folder stays: %v", err)
	}
	// The stored version is the canvas, with the upload and without the runtime.
	ctx := context.Background()
	for path, want := range map[string]string{
		"trebi.json":        `"canvas"`,
		"canvas.json":       "Main.dc.html",
		"Main.dc.html":      `src="assets/blob-a1.png"`,
		"ds/menu/style.css": "../../assets/blob-a1.png",
	} {
		rc, _, err := e.svc.Store().OpenFile(ctx, rec.ID, 1, path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s = %s", path, raw)
		}
	}
	if _, _, err := e.svc.Store().OpenFile(ctx, rec.ID, 1, "support.js"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Errorf("the runtime is in the version: %v", err)
	}
	rc, f, err := e.svc.Store().OpenFile(ctx, rec.ID, 1, "assets/blob-a1.png")
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if f.MIME != "image/png" {
		t.Errorf("the upload is %s", f.MIME)
	}
}

func TestPullRefusesOtherTierB(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A canvas with plain boards is Tier B and is not a Design canvas.
	canvas := map[string]string{
		"trebi.json":  `{"type":"canvas"}`,
		"canvas.json": `{"v":3,"title":"Cart","boards":{"cart.html":{"x":0,"y":0,"w":390,"h":844,"title":"Cart"}}}`,
		"cart.html":   plainHTML,
	}
	for name, body := range canvas {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ans, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"})
	if err != nil || ans.Next.Next != "refused" || ans.Next.Reason != "Pull imports plain HTML pages and Claude Design canvases only." || ans.Version != 0 {
		t.Fatalf("%v %+v", err, ans)
	}
	if _, ok := e.svc.Book().ByName("flow"); ok {
		t.Fatal("a refused pull stored a version")
	}
}
