package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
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
			w.Write(artifactFixture(t, "artifact-answer", answer))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts":
			w.Write(artifactFixture(t, "artifacts-page", "two"))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/artifacts/"):
			w.Write(artifactFixture(t, "artifact-detail", "three-versions"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/publish"):
			w.Write(artifactFixture(t, "artifact-answer", "done"))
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

func TestArtifactLsTable(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		if r.URL.RawQuery != "" {
			got += "?" + r.URL.RawQuery
		}
		if strings.HasPrefix(r.URL.Path, "/v1/artifacts/") {
			w.Write(artifactFixture(t, "artifact-detail", "three-versions"))
			return
		}
		w.Write(artifactFixture(t, "artifacts-page", "two"))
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
		w.Write(artifactFixture(t, "artifact-answer", "done"))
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
	for _, args := range [][]string{{"put", "ACME-142", "."}, {"ls", "ACME-142"}, {"open", "ACME-142", "ui-preview"}, {"publish", "ACME-142", "ui-preview"}} {
		c, _, _ := testCLI(t, "")
		c.browse = func(string) error { return nil }
		closedPort(t, c)
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 3 {
			t.Errorf("%v: %v", args, err)
		}
	}
}
