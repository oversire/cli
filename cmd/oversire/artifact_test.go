package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/artifacts/put", "artifact put")
	coverRoute("GET /v1/artifacts", "artifact ls")
	coverRoute("GET /v1/artifacts/{key}/{name}", "artifact ls")
	coverRoute("POST /v1/artifacts/{key}/{name}/publish", "artifact publish")
	coverRoute("POST /v1/artifacts/move", "artifact move")
	coverRoute("POST /v1/artifacts/{key}/{name}/link", "artifact link")
	coverRoute("GET /v1/artifacts/pending", "artifact pending")
	coverRoute("POST /v1/artifacts/pull", "artifact pull")
	coverRoute("POST /v1/artifacts/{key}/{name}/shared", "artifact shared")
	internalRoutesFor("the app pushes the project targets", "GET /v1/artifact-targets", "PUT /v1/artifact-targets")
}

// squashSpaces makes the padding of a table one space, so a test can read the cells.
func squashSpaces(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return strings.Join(lines, "\n")
}

// artifactFixture reads a fixture of the artifact contract.
func artifactFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleRoot, "contract/fixtures", dir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// artifactDaemon serves the fixtures of the artifacts: the put route answers the given answer fixture.
func artifactDaemon(t *testing.T, c *cli, answer string, got any) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/artifacts/put":
			_ = json.NewDecoder(r.Body).Decode(got)
			_, _ = w.Write(artifactFixture(t, "artifact-answer", answer))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts":
			_, _ = w.Write(artifactFixture(t, "artifacts-page", "two"))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/artifacts/"):
			_, _ = w.Write(artifactFixture(t, "artifact-detail", "three-versions"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/publish"):
			_, _ = w.Write(artifactFixture(t, "artifact-answer", "done"))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

func TestArtifactPutRefusesPairedClient(t *testing.T) {
	c, _, _ := testCLI(t, "")
	link := `{"target":"mbp","group":"g","device":"DEV1","name":"mini","machine":"mini","host":"mbp","bases":["http://127.0.0.1:1/"]}`
	if err := os.WriteFile(c.clientFile(), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a paired client sent the folder") }))
	err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "mbp") {
		t.Fatalf("the paired daemon is not named: %v", err)
	}
}

func TestArtifactPutSendsSessionFromEnv(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.errOut = &bytes.Buffer{}
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	var got wire.ArtifactPut
	artifactDaemon(t, c, "done", &got)
	dir := t.TempDir()
	if err := c.artifact(context.Background(), []string{"put", "acme-142", dir, "--name", "UI Preview", "--to", "mac"}); err != nil {
		t.Fatal(err)
	}
	if got.Key != "acme-142" || got.Dir != dir || got.Name != "UI Preview" || got.To != "mac" || got.Session != "s1" || got.Harness != "claude" {
		t.Fatalf("body %#v", got)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" || next.Link == "" {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestArtifactPutIgnoresCodexThreadID(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "x1"
		}
		return ""
	}
	var got wire.ArtifactPut
	artifactDaemon(t, c, "done", &got)
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got.Session != "" || got.Harness != "" {
		t.Fatalf("a Codex thread id became a session: %#v", got)
	}
}

func TestArtifactPutPrintsNext(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	var got wire.ArtifactPut
	artifactDaemon(t, c, "done", &got)
	dir := filepath.Join("rel", "preview")
	c.wd = t.TempDir()
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", dir}); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got.Dir) || !strings.HasSuffix(got.Dir, "rel/preview") {
		t.Fatalf("the folder is not absolute: %q", got.Dir)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" || next.Link != "http://127.0.0.1:7690/h/9f2c1a/" {
		t.Fatalf("%v %s", err, out.String())
	}
	if got := errs.String(); got != "Saved ui-preview v3 of ACME-142. Target: This Mac.\n" {
		t.Fatalf("stderr %q", got)
	}
}

func TestArtifactPutPrintsJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.errOut = &bytes.Buffer{}
	artifactDaemon(t, c, "done", &wire.ArtifactPut{})
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir(), "--json"}); err != nil {
		t.Fatal(err)
	}
	var ans wire.ArtifactAnswer
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Version != 3 || ans.Artifact.Name != "ui-preview" || ans.Next.Next != "done" {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestArtifactPutExitFourWhenRefused(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	artifactDaemon(t, c, "refused", &wire.ArtifactPut{})
	err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir()})
	var e *exitError
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if !strings.Contains(errs.String(), "Saved flow v1 of ACME-142. Target: This Mac.") || !strings.Contains(errs.String(), "Not published: This Mac cannot serve a page that uses claude.use.") {
		t.Fatalf("stderr %q", errs.String())
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "refused" {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestArtifactPutUsage(t *testing.T) {
	for _, args := range [][]string{{"put"}, {"put", "ACME-142"}, {"put", "ACME-142", "x", "y"}, {"put", "ACME-142", "x", "--to", "cloud"}, {"x"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// moveDaemon serves the fixture of a move with one moved and one kept artifact, and keeps the body.
func moveDaemon(t *testing.T, c *cli, got *wire.ArtifactMove) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/artifacts/move" {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(got)
		_, _ = w.Write(artifactFixture(t, "artifact-move-result", "mixed"))
	}))
}

func TestArtifactMoveCommand(t *testing.T) {
	// The project form sends the project and the target.
	c, out, _ := testCLI(t, "")
	var got wire.ArtifactMove
	moveDaemon(t, c, &got)
	err := c.artifact(context.Background(), []string{"move", "--project", "ACME", "--to", "trebi"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if got != (wire.ArtifactMove{To: "trebi", Project: "ACME"}) {
		t.Fatalf("body %#v", got)
	}
	want := "moved ui-preview v3 of ACME-142 to Trebi\nkept flow v2 of ACME-142: Trebi cannot serve a page that uses claude.use.\n1 moved, 1 kept\n"
	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}
	// The one-artifact form sends the key and the name.
	c, out, _ = testCLI(t, "")
	var one wire.ArtifactMove
	moveDaemon(t, c, &one)
	if err := c.artifact(context.Background(), []string{"move", "ACME-142", "ui-preview", "--to", "mac"}); !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if one != (wire.ArtifactMove{To: "mac", Key: "ACME-142", Name: "ui-preview"}) {
		t.Fatalf("body %#v", one)
	}
	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}
	// --json prints the result; a kept artifact still gives exit 4.
	c, out, _ = testCLI(t, "")
	moveDaemon(t, c, &got)
	err = c.artifact(context.Background(), []string{"move", "--project", "ACME", "--to", "trebi", "--json"})
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("json exit %v", err)
	}
	var res wire.ArtifactMoveResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Moved) != 1 || len(res.Kept) != 1 {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestArtifactMoveUsage(t *testing.T) {
	for _, args := range [][]string{
		{"move"}, {"move", "--to", "mac"}, {"move", "--project", "ACME"}, {"move", "--project", "ACME", "ACME-142", "ui-preview", "--to", "mac"},
		{"move", "ACME-142", "--to", "mac"}, {"move", "ACME-142", "a", "b", "--to", "mac"}, {"move", "--project", "ACME", "--to", "cloud"},
	} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// pullDaemon serves the fixture of a pull answer and keeps the body.
func pullDaemon(t *testing.T, c *cli, answer string, got *wire.ArtifactPull) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/artifacts/pull" {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(got)
		_, _ = w.Write(artifactFixture(t, "artifact-answer", answer))
	}))
}

func TestArtifactPullCommand(t *testing.T) {
	// Without --dir the daemon answers the MCP read, and the command prints it.
	c, out, _ := testCLI(t, "")
	var got wire.ArtifactPull
	pullDaemon(t, c, "read-with-mcp", &got)
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142", "--name", "flow"}); err != nil {
		t.Fatal(err)
	}
	if got != (wire.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Key: "ACME-142", Name: "flow"}) {
		t.Fatalf("body %#v", got)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "read_with_mcp" || next.SaveTo == "" {
		t.Fatalf("%v %s", err, out.String())
	}
	// With --dir the daemon imports the folder.
	dir := filepath.Join(t.TempDir(), "flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, out, _ = testCLI(t, "")
	var withDir wire.ArtifactPull
	pullDaemon(t, c, "done", &withDir)
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142", "--name", "flow", "--dir", dir}); err != nil {
		t.Fatal(err)
	}
	if withDir.Dir != dir || withDir.Link != "https://claude.ai/artifact/S3tD" {
		t.Fatalf("body %#v", withDir)
	}
	var ans wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Next != "done" {
		t.Fatalf("%v %s", err, out.String())
	}
	// A refused import gives exit 4.
	c, _, _ = testCLI(t, "")
	var refused wire.ArtifactPull
	pullDaemon(t, c, "refused", &refused)
	err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142", "--name", "flow", "--dir", dir})
	var e *exitError
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
}

func TestPullRefusesPairedClient(t *testing.T) {
	c, _, _ := testCLI(t, "")
	link := `{"target":"mbp","group":"g","device":"DEV1","name":"mini","machine":"mini","host":"mbp","bases":["http://127.0.0.1:1/"]}`
	if err := os.WriteFile(c.clientFile(), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a paired client sent the pull") }))
	err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142"})
	if err == nil || !strings.Contains(err.Error(), "mbp") {
		t.Fatalf("the paired daemon is not named: %v", err)
	}
}

func TestPullIgnoresCodexThreadID(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "x1"
		}
		return ""
	}
	var got wire.ArtifactPull
	pullDaemon(t, c, "read-with-mcp", &got)
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142"}); err != nil {
		t.Fatal(err)
	}
	if got.Session != "" || got.Harness != "" {
		t.Fatalf("a Codex thread id became a session: %#v", got)
	}
}

func TestPullSendsClaudeSessionFromEnv(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	var got wire.ArtifactPull
	pullDaemon(t, c, "read-with-mcp", &got)
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "ACME-142"}); err != nil {
		t.Fatal(err)
	}
	if got.Session != "s1" || got.Harness != "claude" {
		t.Fatalf("body %#v", got)
	}
}

func TestArtifactPullUsage(t *testing.T) {
	for _, args := range [][]string{
		{"pull"}, {"pull", "https://claude.ai/artifact/S3tD"}, {"pull", "https://claude.ai/artifact/S3tD", "ACME-142", "x"},
		{"pull", "https://claude.ai/artifact/S3tD", "ACME-142", "--dir", "rel"},
	} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactLsTable(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		if r.URL.RawQuery != "" {
			got += "?" + r.URL.RawQuery
		}
		if strings.HasPrefix(r.URL.Path, "/v1/artifacts/") {
			_, _ = w.Write(artifactFixture(t, "artifact-detail", "three-versions"))
			return
		}
		_, _ = w.Write(artifactFixture(t, "artifacts-page", "two"))
	}))
	if err := c.artifact(context.Background(), []string{"ls", "ACME-142"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/artifacts?item=ACME-142" {
		t.Fatal(got)
	}
	for _, want := range []string{"2 artifacts", "NAME TARGET STATE VERSION LINK", "ui-preview This Mac published 3 http://127.0.0.1:7690/h/9f2c1a/",
		"flow Claude · btd waiting (The account answers when it is back.) 1 http://127.0.0.1:7690/artifacts/89abcdef"} {
		if !strings.Contains(squashSpaces(out.String()), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"ls", "--project", "ACME"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/artifacts?project=ACME" {
		t.Fatal(got)
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"ls", "ACME-142", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/artifacts/ACME-142/ui-preview" || !strings.Contains(squashSpaces(out.String()), "VERSION AT BY FILES BYTES TIER LOCAL") || !strings.Contains(squashSpaces(out.String()), "v3 ") {
		t.Fatalf("%s\n%s", got, out.String())
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"ls", "ACME-142", "ui-preview", "--json"}); err != nil {
		t.Fatal(err)
	}
	var det wire.ArtifactDetail
	if err := json.Unmarshal(out.Bytes(), &det); err != nil || len(det.Versions) != 3 {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestArtifactLsUsage(t *testing.T) {
	for _, args := range [][]string{{"ls"}, {"ls", "a", "b", "c"}, {"ls", "a", "b", "--project", "P"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactOpenUsesBrowse(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var opened []string
	c.browse = func(u string) error { opened = append(opened, u); return nil }
	artifactDaemon(t, c, "done", &wire.ArtifactPut{})
	if err := c.artifact(context.Background(), []string{"open", "ACME-142", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:7690/h/9f2c1a/" || !strings.Contains(out.String(), "Opened ui-preview v3 of ACME-142: http://127.0.0.1:7690/h/9f2c1a/") {
		t.Fatalf("%v %s", opened, out.String())
	}
	if err := c.artifact(context.Background(), []string{"open", "ACME-142", "ui-preview", "--local"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 2 || opened[1] != "http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef" {
		t.Fatalf("%v", opened)
	}
	for _, args := range [][]string{{"open"}, {"open", "ACME-142"}, {"open", "ACME-142", "a", "b"}} {
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactPublish(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	var gotPath, gotAgent string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAgent = r.URL.Path, r.Header.Get("X-OverSire-Agent")
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "done"))
	}))
	if err := c.artifact(context.Background(), []string{"publish", "ACME-142", "ui-preview", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/artifacts/ACME-142/ui-preview/publish" || gotAgent == "" {
		t.Fatalf("%s %q", gotPath, gotAgent)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" {
		t.Fatalf("%v %s", err, out.String())
	}
	if !strings.Contains(errs.String(), "Published ui-preview v3 of ACME-142. Target: This Mac.") {
		t.Fatalf("stderr %q", errs.String())
	}
}

func TestArtifactNoDaemonExitsThree(t *testing.T) {
	for _, args := range [][]string{{"put", "ACME-142", "."}, {"ls", "ACME-142"}, {"open", "ACME-142", "ui-preview"}, {"publish", "ACME-142", "ui-preview"},
		{"link", "ACME-142", "ui-preview", "--claude", "9f2c", "--version", "1"}, {"pending"}, {"shared", "ACME-142", "ui-preview"}} {
		c, _, _ := testCLI(t, "")
		c.browse = func(string) error { return nil }
		closedPort(t, c)
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 3 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactLinkCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	var got wire.ArtifactLink
	var path string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		got = wire.ArtifactLink{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "done"))
	}))
	if err := c.artifact(context.Background(), []string{"link", "ACME-142", "ui-preview", "--claude", "9f2c", "--version", "v3", "--account", "btd", "--bundle"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/ACME-142/ui-preview/link" || got.Claude != "9f2c" || got.Version != 3 || got.Account != "btd" || !got.Bundle || got.Session != "s1" || got.Harness != "claude" {
		t.Fatalf("%s %#v", path, got)
	}
	if out.String() != "Linked ui-preview v3 of ACME-142: http://127.0.0.1:7690/h/9f2c1a/\n" || errs.Len() != 0 {
		t.Fatalf("out %q errs %q", out.String(), errs.String())
	}
	// --session wins over the env; a Codex thread id is not a Claude session.
	out.Reset()
	c.getenv = func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "x1"
		}
		return ""
	}
	if err := c.artifact(context.Background(), []string{"link", "ACME-142", "ui-preview", "--claude", "9f2c", "--version", "3", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if got.Version != 3 || got.Session != "s9" || got.Harness != "" || got.Bundle {
		t.Fatalf("body %#v", got)
	}
	// A session on another account: the reason goes to stderr and the exit is 4.
	out.Reset()
	errs.Reset()
	c.errOut = errs
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "wrong-account"))
	}))
	var e *exitError
	err := c.artifact(context.Background(), []string{"link", "ACME-142", "ui-preview", "--claude", "9f2c", "--version", "3"})
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if !strings.Contains(errs.String(), "The Claude session runs the account personal, not btd, the account of the project. Publish from a session of btd.") || out.Len() != 0 {
		t.Fatalf("errs %q out %q", errs.String(), out.String())
	}
	// --json prints the answer.
	out.Reset()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "wrong-account"))
	}))
	if err := c.artifact(context.Background(), []string{"link", "ACME-142", "ui-preview", "--claude", "9f2c", "--version", "3", "--json"}); err != nil {
		t.Fatal(err)
	}
	var ans wire.ArtifactAnswer
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Next.Next != "wrong_account" {
		t.Fatalf("%v %s", err, out.String())
	}
	for _, args := range [][]string{{"link"}, {"link", "ACME-142"}, {"link", "ACME-142", "ui-preview", "a"}, {"link", "ACME-142", "ui-preview", "--claude", "9f2c"},
		{"link", "ACME-142", "ui-preview", "--version", "x"}, {"link", "ACME-142", "ui-preview", "--version", "0", "--claude", "9f2c"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactPendingJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	var path, query string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write(artifactFixture(t, "artifact-pending", "two"))
	}))
	if err := c.artifact(context.Background(), []string{"pending", "--json"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/pending" || query != "session=s1" {
		t.Fatalf("%s?%s", path, query)
	}
	var p wire.ArtifactPending
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || len(p.Items) != 2 || p.Items[0].Tool != "publish_files" {
		t.Fatalf("%v %s", err, out.String())
	}
	// The table: key, name, account, next; the session of a person is empty.
	out.Reset()
	c.getenv = func(string) string { return "" }
	if err := c.artifact(context.Background(), []string{"pending", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if query != "session=s1" || squashSpaces(out.String()) != "ACME-142 ui-preview btd publish_with_mcp\nACME-142 flow - waiting\n" {
		t.Fatalf("%q %q", query, out.String())
	}
	for _, args := range [][]string{{"pending", "ACME-142"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestPendingRefusesPairedClient(t *testing.T) {
	c, _, _ := testCLI(t, "")
	link := `{"target":"mbp","group":"g","device":"DEV1","name":"mini","machine":"mini","host":"mbp","bases":["http://127.0.0.1:1/"]}`
	if err := os.WriteFile(c.clientFile(), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a paired client read the offers") }))
	err := c.artifact(context.Background(), []string{"pending"})
	if err == nil || err.Error() != "Pending reads the offers kept on the daemon of this Mac. mbp cannot read them. Run it on mbp." {
		t.Fatalf("the paired daemon is not named: %v", err)
	}
}

func TestArtifactSharedCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var path, agent string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, agent = r.URL.Path, r.Header.Get("X-OverSire-Agent")
		_, _ = w.Write(artifactFixture(t, "artifact-row", "claude-private"))
	}))
	if err := c.artifact(context.Background(), []string{"shared", "ACME-142", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/ACME-142/ui-preview/shared" {
		t.Fatalf("%s %q", path, agent)
	}
	if out.String() != "Shared ui-preview v3 of ACME-142 on Claude · btd.\n" {
		t.Fatalf("out %q", out.String())
	}
	// An agent gets the 403 of the daemon: the agent header names the session.
	out.Reset()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("X-OverSire-Agent")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"A person confirms the share in claude.ai."}`))
	}))
	if err := c.artifact(context.Background(), []string{"shared", "ACME-142", "ui-preview", "--session", "s1", "--harness", "claude"}); err == nil || err.Error() != "A person confirms the share in claude.ai." || agent != "claude s1" {
		t.Fatalf("%v agent %q", err, agent)
	}
	for _, args := range [][]string{{"shared"}, {"shared", "ACME-142"}, {"shared", "ACME-142", "ui-preview", "x"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestArtifactPutExitCodes(t *testing.T) {
	cases := []struct {
		answer string
		code   int
		stderr string
	}{
		{"publish-with-mcp", 0, "Saved ui-preview v3 of ACME-142. Target: Claude · btd.\n"},
		{"unchecked", 0, "Saved ui-preview v4 of ACME-142. Target: Claude · btd.\n"},
		{"waiting", 4, "Saved ui-preview v3 of ACME-142. Target: Claude · btd.\nNot published: No Claude session runs this put. Run oversire artifact pending in a Claude session.\n"},
		{"wrong-account", 4, "Saved ui-preview v3 of ACME-142. Target: Claude · btd.\nNot published: The Claude session runs the account personal, not btd, the account of the project. Publish from a session of btd.\n"},
	}
	for _, tc := range cases {
		c, out, _ := testCLI(t, "")
		errs := &bytes.Buffer{}
		c.errOut = errs
		artifactDaemon(t, c, tc.answer, &wire.ArtifactPut{})
		err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir(), "--to", "claude:btd"})
		var e *exitError
		if tc.code == 0 {
			if err != nil {
				t.Errorf("%s: %v", tc.answer, err)
			}
		} else if !errors.As(err, &e) || e.code != tc.code {
			t.Errorf("%s: exit %v", tc.answer, err)
		}
		if errs.String() != tc.stderr {
			t.Errorf("%s: stderr %q", tc.answer, errs.String())
		}
		var next wire.ArtifactNext
		if err := json.Unmarshal(out.Bytes(), &next); err != nil {
			t.Errorf("%s: stdout %q", tc.answer, out.String())
		}
	}
}

func TestArtifactTrebiPassThrough(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var got []string
	c.runProgram = func(_ context.Context, exe string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		got = append([]string{exe}, args...)
		if stdin != c.in || stdout != c.out || stderr != c.stderr() {
			t.Error("the streams are not the streams of the CLI")
		}
		return &exitError{3, errSilent}
	}
	err := c.artifact(context.Background(), []string{"trebi", "--", "share", "art_01"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 3 {
		t.Fatalf("exit %v", err)
	}
	if strings.Join(got, " ") != "trebi artifact share art_01" {
		t.Fatalf("call %v", got)
	}
}

func TestArtifactTrebiNotInstalled(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.runProgram = func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		return &exec.Error{Name: "trebi", Err: exec.ErrNotFound}
	}
	err := c.artifact(context.Background(), []string{"trebi", "--", "share", "art_01"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 1 || err.Error() != "The trebi CLI is not installed." {
		t.Fatalf("err %v", err)
	}
}

func TestArtifactTrebiRefusesPut(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.runProgram = func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Error("trebi ran")
		return nil
	}
	err := c.artifact(context.Background(), []string{"trebi", "--", "put", "x"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 2 || err.Error() != "Use oversire artifact put <KEY> <dir> --to trebi. OverSire keeps the bundle." {
		t.Fatalf("err %v", err)
	}
}

func TestArtifactTrebiNeedsDash(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.runProgram = func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
		t.Error("trebi ran")
		return nil
	}
	for _, args := range [][]string{{"trebi", "share", "art_01"}, {"trebi", "--"}} {
		err := c.artifact(context.Background(), args)
		var e *exitError
		if !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: err %v", args, err)
		}
	}
}
