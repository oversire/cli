package artifact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func TestClaudeSlug(t *testing.T) {
	if s, err := ClaudeSlug("https://claude.ai/artifact/S3tD"); err != nil || s != "S3tD" {
		t.Fatalf("%q %v", s, err)
	}
	if s, err := ClaudeSlug("https://claude.ai/code/artifact/9f2c1a"); err != nil || s != "9f2c1a" {
		t.Fatalf("%q %v", s, err)
	}
	for _, link := range []string{"https://example.com/artifact/x", "https://claude.ai/public/x", "not a link", ""} {
		if _, err := ClaudeSlug(link); err == nil || !strings.Contains(err.Error(), "is not a claude.ai artifact link.") {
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
	ans, err := e.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow"})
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
	if _, ok := e.svc.book.ByName("flow"); ok {
		t.Fatal("the read stored a record")
	}
	if len(e.events.rows) != 0 || len(e.app.links()) != 0 {
		t.Fatal("the read wrote something")
	}
	// The name defaults to the slug of the page.
	ans, err = e.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}})
	if err != nil || ans.Next.Name != "s3td" {
		t.Fatalf("%v %+v", err, ans.Next)
	}
}

func TestPullStoresTierA(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.accounts = fakeAccounts{"h1": "btd"}
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	ans, err := e.svc.Pull(context.Background(), wire.ArtifactPull{
		Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1", Harness: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Version != 1 || ans.Next.Next != "done" || ans.Next.Link != "https://claude.ai/artifact/S3tD" {
		t.Fatalf("answer %+v", ans)
	}
	if ans.Artifact.Target != "claude:btd" || ans.Artifact.Copy.State != wire.ArtifactPublished || ans.Artifact.Copy.Unchecked ||
		ans.Artifact.Copy.URL != "https://claude.ai/artifact/S3tD" {
		t.Fatalf("row %+v", ans.Artifact)
	}
	rec, _ := e.svc.book.ByName("flow")
	if rec.Target != "claude:btd" || rec.Tier != "A" || rec.Kind != "html" || len(rec.Versions) != 1 || rec.Versions[0].By != "claude" ||
		rec.Versions[0].N != 1 || rec.LinkToken == "" {
		t.Fatalf("record %+v", rec)
	}
	links := e.app.links()
	if len(links) != 1 || !strings.Contains(string(links[0].Args), "https://claude.ai/artifact/S3tD") ||
		!strings.Contains(string(links[0].Args), "Claude · btd") {
		t.Fatalf("links %+v", links)
	}
	rows := e.events.of("artifact.saved")
	if len(rows) != 1 || rows[0].ActorType != wire.ActorAgent || rows[0].Actor != "claude" || rows[0].Via != "cli" {
		t.Fatalf("saved %+v", rows)
	}
	// The inbox folder goes with the files.
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the inbox folder stays: %v", err)
	}

	// A page that names the runtime and the Claude bridge only in prose stays on This Mac.
	e3 := newEnv(t, 0)
	e3.svc.accounts = fakeAccounts{"h1": "btd"}
	dir3 := filepath.Join(e3.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir3, 0o700); err != nil {
		t.Fatal(err)
	}
	prose := `<!doctype html><html><body><p>scripts only from /_t/</p><code>claude.use(name)</code></body></html>`
	if err := os.WriteFile(filepath.Join(dir3, "index.html"), []byte(prose), 0o600); err != nil {
		t.Fatal(err)
	}
	ans3, err := e3.svc.Pull(context.Background(), wire.ArtifactPull{
		Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir3, Session: "h1", Harness: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans3.Version != 1 || ans3.Next.Next != "done" {
		t.Fatalf("answer %+v", ans3)
	}
	rec3, _ := e3.svc.book.ByName("flow")
	if rec3.Tier != "A" || len(rec3.Uses) != 0 {
		t.Fatalf("record %+v", rec3)
	}

	// Without a session, the account of the project target names the account and the copy is unchecked.
	e2 := newEnv(t, 0)
	if err := e2.svc.SetTargets(wire.ArtifactTargets{Projects: map[string]string{"ACME": "claude:btd"}}); err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(e2.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	ans2, err := e2.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir2})
	if err != nil {
		t.Fatal(err)
	}
	if ans2.Artifact.Target != "claude:btd" || !ans2.Artifact.Copy.Unchecked {
		t.Fatalf("row %+v", ans2.Artifact)
	}
}

func TestPullRefusesTierB(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.accounts = fakeAccounts{"h1": "btd"}
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"trebi.json": `{"type":"doc"}`, "doc.md": "# Hi\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ans, err := e.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"})
	if err != nil || ans.Next.Next != "refused" || ans.Next.Reason == "" || ans.Version != 0 {
		t.Fatalf("%v %+v", err, ans)
	}
	if _, ok := e.svc.book.ByName("flow"); ok {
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
	e.svc.accounts = fakeAccounts{"h1": "btd"}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"})
	if !server.Invalid.Of(err) || !strings.Contains(err.Error(), "inbox") {
		t.Fatalf("outside: %v", err)
	}
	_, err = e.svc.Pull(context.Background(), wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: "rel/flow", Session: "h1"})
	if !server.Invalid.Of(err) || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative: %v", err)
	}
	if _, ok := e.svc.book.ByName("flow"); ok {
		t.Fatal("a refused folder stored a version")
	}
}

func TestPullArgs(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.accounts = fakeAccounts{"h1": "btd"}
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(plainHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   wire.ArtifactPull
		kind server.RefusalKind
		text string
	}{
		{"bad link", wire.ArtifactPull{Link: "https://example.com/artifact/x", Tickets: []string{"ACME-142"}, Name: "flow"}, server.Invalid, "claude.ai artifact link"},
		{"bad key", wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"nope"}, Name: "flow"}, server.Invalid, "ticket key"},
		{"bad name", wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "!!!"}, server.Invalid, "artifact name"},
		{"no account", wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir}, server.Invalid, "Give the account"},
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
