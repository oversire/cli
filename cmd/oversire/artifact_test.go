package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/artifacts", "artifact new")
	coverRoute("POST /v1/artifacts/put", "artifact put")
	coverRoute("POST /v1/artifacts/{id}/snapshot", "artifact snapshot")
	coverRoute("GET /v1/artifacts", "artifact ls")
	coverRoute("GET /v1/artifacts/{id}", "artifact ls")
	coverRoute("POST /v1/artifacts/{id}/publish", "artifact publish")
	coverRoute("POST /v1/artifacts/move", "artifact move")
	coverRoute("POST /v1/artifacts/{id}/link", "artifact link")
	coverRoute("GET /v1/artifacts/pending", "artifact pending")
	coverRoute("POST /v1/artifacts/pull", "artifact pull")
	coverRoute("POST /v1/artifacts/{id}/export", "artifact export")
	coverRoute("POST /v1/artifacts/{id}/shared", "artifact shared")
	coverRoute("POST /v1/artifacts/{id}/shares", "artifact share new")
	coverRoute("GET /v1/artifacts/{id}/shares", "artifact share ls")
	coverRoute("POST /v1/artifacts/{id}/shares/{share}/revoke", "artifact share revoke")
	coverRoute("POST /v1/artifacts/{id}/tickets", "artifact tickets")
	coverRoute("GET /v1/artifacts/{id}/session", "artifact session")
	coverRoute("POST /v1/artifacts/{id}/session", "artifact session")
	coverRoute("GET /v1/artifacts/{id}/comments", "artifact comment ls")
	coverRoute("POST /v1/artifacts/{id}/comments", "artifact comment add")
	coverRoute("POST /v1/artifact-comments/{comment}/reply", "artifact comment reply")
	coverRoute("POST /v1/artifact-comments/{comment}/resolve", "artifact comment resolve")
	coverRoute("POST /v1/artifacts/{id}/feedback/wait", "artifact feedback wait")
	coverRoute("GET /v1/artifact-feedback", "artifact feedback show")
	coverRoute("GET /v1/artifact-feedback/{batch}", "artifact feedback show")
	coverRoute("GET /v1/artifact-comments/{comment}/crop", "artifact feedback show")
	coverRoute("POST /v1/artifacts/{id}/systems", "artifact system install")
	coverRoute("GET /v1/artifact-settings", "artifact system default")
	coverRoute("PUT /v1/artifact-settings", "artifact system default")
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

// fixtureRoot is the module root, absolute: a test that changes its working folder still finds the fixtures.
var fixtureRoot, _ = filepath.Abs(moduleRoot)

// artifactFixture reads a fixture of the artifact contract.
func artifactFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixtureRoot, "contract/fixtures", dir, name+".json"))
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
			// A decode into a used struct keeps the fields that the body does not hold.
			if v := reflect.ValueOf(got); v.Kind() == reflect.Ptr {
				v.Elem().Set(reflect.Zero(v.Elem().Type()))
			}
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

func TestArtifactNewCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got wire.ArtifactNew
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/artifacts" {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"artifact":{"id":"onboarding-7k2q","name":"onboarding","tickets":["ACME-142"],"project":"ACME","machine":"mbp","latest":0,"target":"mac","local":"http://127.0.0.1:7690/artifacts/abc","comments":0,"updatedAt":"2026-12-18T12:00:00Z","live":"http://127.0.0.1:7690/artifacts/abc"},"draft":"/data/drafts/onboarding-7k2q","live":"http://127.0.0.1:7690/artifacts/abc"}`))
	}))
	err := c.artifact(context.Background(), []string{"new", "--name", "onboarding", "--title", "Onboarding", "--ticket", "ACME-142", "--project", "ACME"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "onboarding" || got.Title != "Onboarding" || len(got.Tickets) != 1 || got.Tickets[0] != "ACME-142" || got.Project != "ACME" {
		t.Fatalf("body %#v", got)
	}
	want := "Created onboarding (onboarding-7k2q).\nDraft: /data/drafts/onboarding-7k2q\nLink: http://127.0.0.1:7690/artifacts/abc\n"
	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}
}

// TestNewWithKindCanvas (OVERSIRE-982) runs new --kind canvas against a daemon of the test: the draft holds the
// starter of a canvas, and the artifact.created event names the kind.
func TestNewWithKindCanvas(t *testing.T) {
	base, dlog := artifactTestDaemon(t)
	defer func() {
		if t.Failed() {
			t.Logf("DAEMON LOG:\n%s", dlog.String())
		}
	}()
	c, out, _ := testCLI(t, "")
	port := strings.TrimPrefix(base, "http://127.0.0.1:")
	if err := os.WriteFile(c.paths.Config(), []byte(`{"serve":{"port":`+port+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := c.artifact(context.Background(), []string{"new", "--kind", "canvas", "--name", "flow", "--title", "Flow", "--ticket", "ACME-142"})
	if err != nil {
		t.Fatal(err)
	}
	draft := ""
	for _, line := range strings.Split(out.String(), "\n") {
		if after, ok := strings.CutPrefix(line, "Draft: "); ok {
			draft = after
		}
	}
	if draft == "" {
		t.Fatalf("no draft line: %q", out.String())
	}
	for _, f := range []string{"canvas.json", "trebi.json", "house.css"} {
		if _, err := os.Stat(filepath.Join(draft, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	// The daemon writes the rows of the events table from a queue, so the row lands a moment later.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var page wire.EventPage
		resp, err := http.Get(base + "/v1/items/ACME-142/events?kinds=artifact.created")
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) == 1 {
			if !strings.Contains(string(page.Events[0].Payload), `"kind":"canvas"`) {
				t.Fatalf("the event has no kind: %+v", page.Events[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("events %+v", page.Events)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// artifactTestDaemon builds the daemon, runs it in its own folder and port, and gives the base of its /v1 API and
// the log of the daemon.
func artifactTestDaemon(t *testing.T) (string, *bytes.Buffer) {
	log := &bytes.Buffer{}
	t.Helper()
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	dir, err := os.MkdirTemp("", "artifact-daemon")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "oversire")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := fmt.Sprintf(`{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir)
	cmd.Stderr, cmd.Stdout = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/v1/whoami")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not answer: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return base, log
}

func TestGuideUnknownTopic(t *testing.T) {
	c, _, _ := testCLI(t, "")
	err := c.artifact(context.Background(), []string{"guide", "nope"})
	if code := exitCode(err); code != 2 {
		t.Fatalf("exit %d: %v", code, err)
	}
	for _, topic := range []string{"design", "canvas", "page", "doc", "system"} {
		if !strings.Contains(err.Error(), topic) {
			t.Fatalf("the error does not list %s: %v", topic, err)
		}
	}
}

func TestGuidePrintsEachTopic(t *testing.T) {
	c, out, _ := testCLI(t, "")
	if err := c.artifact(context.Background(), []string{"guide"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "# Design\n") {
		t.Fatalf("with no topic the guide does not print design: %q", out.String())
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"guide", "all"}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	last := -1
	for _, head := range []string{"# Design\n", "# Canvas\n", "# Page\n", "# Doc\n", "# Design system\n"} {
		i := strings.Index(text, head)
		if i <= last {
			t.Fatalf("all does not print %q in order: %q", head, text)
		}
		last = i
	}
}

// TestArtifactUsageNamesCanvasForUIPreview: with no sub-command, the usage exits 2 and sends a UI preview to a canvas.
func TestArtifactUsageNamesCanvasForUIPreview(t *testing.T) {
	c, _, _ := testCLI(t, "")
	err := c.artifact(context.Background(), nil)
	if code := exitCode(err); code != 2 {
		t.Fatalf("exit %d: %v", code, err)
	}
	if !strings.Contains(err.Error(), "A UI preview is a canvas") {
		t.Fatalf("the usage does not send a UI preview to a canvas: %v", err)
	}
}

// TestArtifactNewSendsKind: --kind goes in the body, and an unknown kind is a usage error.
func TestArtifactNewSendsKind(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var got wire.ArtifactNew
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"artifact":{"id":"onboarding-7k2q","name":"onboarding","tickets":[],"machine":"mbp","latest":0,"target":"mac","local":"http://127.0.0.1:7690/artifacts/abc","comments":0,"updatedAt":"2026-12-18T12:00:00Z"}}`))
	}))
	if err := c.artifact(context.Background(), []string{"new", "--name", "onboarding", "--kind", "doc"}); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "doc" {
		t.Fatalf("the body has kind %q", got.Kind)
	}
	if err := c.artifact(context.Background(), []string{"new", "--name", "x", "--kind", "poster"}); exitCode(err) != 2 {
		t.Fatalf("an unknown kind gave %v", err)
	}
}

func TestArtifactNewRefusesPairedClient(t *testing.T) {
	c, _, _ := testCLI(t, "")
	link := `{"target":"mbp","group":"g","device":"DEV1","name":"mini","machine":"mini","host":"mbp","bases":["http://127.0.0.1:1/"]}`
	if err := os.WriteFile(c.clientFile(), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a paired client made a draft") }))
	err := c.artifact(context.Background(), []string{"new", "--name", "onboarding"})
	if err == nil || !strings.Contains(err.Error(), "mbp") {
		t.Fatalf("the paired daemon is not named: %v", err)
	}
}

func TestArtifactPutDraftSendsReference(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var got wire.ArtifactPut
	artifactDaemon(t, c, "done", &got)
	if err := c.artifact(context.Background(), []string{"put", "onboarding-7k2q"}); err != nil {
		t.Fatal(err)
	}
	if got.ID != "onboarding-7k2q" || got.Dir != "" || got.Name != "" {
		t.Fatalf("body %#v", got)
	}
	if err := c.artifact(context.Background(), []string{"put", "onboarding"}); err != nil {
		t.Fatal(err)
	}
	if got.ID != "" || got.Dir != "" || got.Name != "onboarding" {
		t.Fatalf("body %#v", got)
	}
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
	if err := c.artifact(context.Background(), []string{"put", "ui-preview-7k2q", dir, "--name", "UI Preview", "--to", "mac"}); err != nil {
		t.Fatal(err)
	}
	if got.ID != "ui-preview-7k2q" || got.Dir != dir || got.Name != "UI Preview" || got.To != "mac" || got.Session != "s1" || got.Harness != "claude" || len(got.Tickets) != 0 {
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
	if !filepath.IsAbs(got.Dir) || !strings.HasSuffix(got.Dir, filepath.Join("rel", "preview")) {
		t.Fatalf("the folder is not absolute: %q", got.Dir)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" || next.Link != "http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef" {
		t.Fatalf("%v %s", err, out.String())
	}
	if got := errs.String(); got != "Saved ui-preview v3 of ACME-142. Target: This Mac.\n" {
		t.Fatalf("stderr %q", got)
	}
}

func TestArtifactPutPrintsWarnings(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	artifactDaemon(t, c, "warnings", &wire.ArtifactPut{})
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" {
		t.Fatalf("%v %s", err, out.String())
	}
	want := "Saved onboarding-canvas v2 of ACME-142. Target: This Mac.\n" +
		"Warning: dialog.html: the board has a script and no is_interactive. Set \"is_interactive\": true when its controls work.\n"
	if got := errs.String(); got != want {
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
	for _, args := range [][]string{{"put"}, {"put", "ACME-142", "x", "y"}, {"put", "ACME-142", "x", "--to", "cloud"}, {"x"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestArtifactPutUnchanged: a put with no change prints that the artifact stays at its version,
// then the next object. The exit is 0.
func TestArtifactPutUnchanged(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errs := &bytes.Buffer{}
	c.errOut = errs
	artifactDaemon(t, c, "unchanged", &wire.ArtifactPut{})
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	var next wire.ArtifactNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || next.Next != "done" || next.Link == "" {
		t.Fatalf("%v %s", err, out.String())
	}
	if errs.String() != "No change: ui-preview stays at v3.\n" {
		t.Fatalf("stderr %q", errs.String())
	}
}

// TestArtifactSnapshot: snapshot posts to the route of the artifact with the agent header, and
// prints the saved line or the line of no change. --json prints the answer. A usage error and
// a 400 of the daemon exit 2.
func TestArtifactSnapshot(t *testing.T) {
	var e *exitError
	c, out, _ := testCLI(t, "")
	var path, agent string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, agent = r.URL.Path, r.Header.Get("X-OverSire-Agent")
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "done"))
	}))
	if err := c.artifact(context.Background(), []string{"snapshot", "ui-preview", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/ui-preview/snapshot" || agent != "agent s9" || out.String() != "Saved ui-preview v3 (snapshot).\n" {
		t.Fatalf("%s %q %q", path, agent, out.String())
	}
	out.Reset()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(artifactFixture(t, "artifact-answer", "unchanged"))
	}))
	if err := c.artifact(context.Background(), []string{"snapshot", "ui-preview"}); err != nil || out.String() != "No change: ui-preview stays at v3.\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"snapshot", "ui-preview", "--json"}); err != nil {
		t.Fatal(err)
	}
	var ans wire.ArtifactAnswer
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || !ans.Unchanged || ans.Version != 3 {
		t.Fatalf("%v %s", err, out.String())
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"The draft has no content yet."}`))
	}))
	if err := c.artifact(context.Background(), []string{"snapshot", "ui-preview"}); !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "The draft has no content yet.") {
		t.Fatalf("400 gave %v", err)
	}
	for _, args := range [][]string{{"snapshot"}, {"snapshot", "a", "b"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v gave %v", args, err)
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
	err := c.artifact(context.Background(), []string{"move", "--project", "ACME", "--to", "mac"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if got != (wire.ArtifactMove{To: "mac", Project: "ACME"}) {
		t.Fatalf("body %#v", got)
	}
	want := "moved ui-preview v3 of ACME-142 to This Mac\nkept flow v2 of ACME-142: This Mac cannot serve a page that uses claude.use.\n1 moved, 1 kept\n"
	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}
	// The one-artifact form sends the id or the name.
	c, out, _ = testCLI(t, "")
	var one wire.ArtifactMove
	moveDaemon(t, c, &one)
	if err := c.artifact(context.Background(), []string{"move", "ui-preview", "--to", "mac"}); !errors.As(err, &e) || e.code != 4 {
		t.Fatalf("exit %v", err)
	}
	if one != (wire.ArtifactMove{To: "mac", ID: "ui-preview"}) {
		t.Fatalf("body %#v", one)
	}
	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}
	// --json prints the result; a kept artifact still gives exit 4.
	c, out, _ = testCLI(t, "")
	moveDaemon(t, c, &got)
	err = c.artifact(context.Background(), []string{"move", "--project", "ACME", "--to", "mac", "--json"})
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
		{"move", "ACME-142", "a", "b", "--to", "mac"}, {"move", "--project", "ACME", "--to", "cloud"},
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

// exportDaemon serves POST /v1/artifacts/ui-preview/export of the test: status is the answer, name and body the
// file. got keeps the body of the call.
func exportDaemon(t *testing.T, c *cli, got *wire.ArtifactExport, status int, name, body string) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodPost || r.URL.Path != "/v1/artifacts/ui-preview/export") && (r.Method != http.MethodGet || r.URL.Path != "/v1/artifacts/ui-preview") {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts/ui-preview" {
			// The default format: the first of the detail.
			_, _ = w.Write(artifactFixture(t, "artifact-detail", "three-versions"))
			return
		}
		_ = json.NewDecoder(r.Body).Decode(got)
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"No Chrome or Chromium on mbp. Install one to export PDF and PNG."}`))
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		_, _ = w.Write([]byte(body))
	}))
}

// TestArtifactExportCommand (OVERSIRE-1000): the command posts the body, writes the file to -o, else to the current
// folder under the name of the answer, prints the path with --json, writes the bytes to stdout with -o -, and maps a
// 400 to exit 2 and a 503 to exit 4 with the message of the daemon.
func TestArtifactExportCommand(t *testing.T) {
	t.Chdir(t.TempDir())
	const pdf = "%PDF-1.4 test"
	var e *exitError
	// The default file is the name of the answer in the current folder.
	c, out, _ := testCLI(t, "")
	var got wire.ArtifactExport
	exportDaemon(t, c, &got, http.StatusOK, "ui-preview-v2.pdf", pdf)
	if err := c.artifact(context.Background(), []string{"export", "ui-preview", "--format", "pdf", "--version", "2"}); err != nil {
		t.Fatal(err)
	}
	if got != (wire.ArtifactExport{Format: wire.ArtifactExportPDF, Version: 2}) {
		t.Fatalf("body %#v", got)
	}
	if raw, err := os.ReadFile("ui-preview-v2.pdf"); err != nil || string(raw) != pdf {
		t.Fatalf("file %q %v", raw, err)
	}
	if abs, _ := filepath.Abs("ui-preview-v2.pdf"); out.String() != "Saved "+abs+" (pdf, 13 bytes)\n" {
		t.Fatalf("out %q", out.String())
	}
	// -o names the file; --json prints the path. With no --format, the daemon picks the first format of the kind.
	c, out, _ = testCLI(t, "")
	got = wire.ArtifactExport{}
	exportDaemon(t, c, &got, http.StatusOK, "ui-preview-v2.pdf", pdf)
	file := filepath.Join(t.TempDir(), "out.pdf")
	if err := c.artifact(context.Background(), []string{"export", "ui-preview", "-o", file, "--json"}); err != nil {
		t.Fatal(err)
	}
	if got != (wire.ArtifactExport{Format: wire.ArtifactExportPDF}) {
		t.Fatalf("the default format is the first of the detail: %#v", got)
	}
	var res struct {
		File   string `json:"file"`
		Bytes  int    `json:"bytes"`
		Format string `json:"format"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.File != file || res.Bytes != 13 || res.Format != "pdf" {
		t.Fatalf("%v %s", err, out.String())
	}
	// -o - writes the bytes to stdout.
	c, out, _ = testCLI(t, "")
	exportDaemon(t, c, &got, http.StatusOK, "flow-v1.png", "\x89PNG")
	if err := c.artifact(context.Background(), []string{"export", "ui-preview", "--format", "png", "-o", "-"}); err != nil || out.String() != "\x89PNG" {
		t.Fatalf("%v %q", err, out.String())
	}
	// An artifact with no format gives exit 2 with no call to the export.
	c, _, _ = testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts/plain" {
			_, _ = w.Write([]byte(`{"artifact":{"id":"plain-7k2q","name":"plain"},"versions":[],"copies":[]}`))
			return
		}
		t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	err := c.artifact(context.Background(), []string{"export", "plain"})
	if !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "no format of export") {
		t.Fatalf("no format gave %v", err)
	}
	// A 400 of the daemon gives exit 2; a 503 gives exit 4 with the message of the daemon.
	c, _, _ = testCLI(t, "")
	exportDaemon(t, c, &got, http.StatusBadRequest, "", "")
	err = c.artifact(context.Background(), []string{"export", "ui-preview", "--format", "docx"})
	if !errors.As(err, &e) || e.code != 2 {
		t.Fatalf("400 gave %v", err)
	}
	c, _, _ = testCLI(t, "")
	exportDaemon(t, c, &got, http.StatusServiceUnavailable, "", "")
	err = c.artifact(context.Background(), []string{"export", "ui-preview"})
	if !errors.As(err, &e) || e.code != 4 || !strings.Contains(err.Error(), "No Chrome or Chromium on mbp") {
		t.Fatalf("503 gave %v", err)
	}
	// A usage error gives exit 2 before any call.
	for _, args := range [][]string{
		{"export"}, {"export", "ui-preview", "--format", "zip"}, {"export", "ui-preview", "--version", "1", "--draft"},
		{"export", "ui-preview", "--paper", "a3"}, {"export", "ui-preview", "-o", "-", "--json"},
	} {
		c, _, _ = testCLI(t, "")
		exportDaemon(t, c, &got, http.StatusOK, "x.pdf", pdf)
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v gave %v", args, err)
		}
	}
}

// TestArtifactErrUnavailable (OVERSIRE-1000): a 503 of the daemon gives exit 4; a 400 still gives exit 2.
func TestArtifactErrUnavailable(t *testing.T) {
	var e *exitError
	err := artifactErr(&daemonError{Status: http.StatusServiceUnavailable, Msg: "An export is running. Try again in a minute."})
	if !errors.As(err, &e) || e.code != 4 || !strings.Contains(err.Error(), "export is running") {
		t.Fatalf("%v", err)
	}
	if err := artifactErr(&daemonError{Status: http.StatusBadRequest, Msg: "bad"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatalf("%v", err)
	}
	if err := artifactErr(&daemonError{Status: http.StatusNotFound, Plain: true}); !errors.As(err, &e) || e.code != 1 {
		t.Fatalf("%v", err)
	}
}

// TestArtifactShareCommands (OVERSIRE-1005): share new posts the body and prints the link, ls prints the table
// with the state of each share, revoke prints the share, a bad arg exits 2 with no call, a 400 exits 2 and a 503
// (a scope that is off) exits 4 with the reason of the daemon.
func TestArtifactShareCommands(t *testing.T) {
	var e *exitError
	var got wire.ArtifactShareNew
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/artifacts/ui-preview/shares":
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(artifactFixture(t, "artifact-share", "latest"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts/ui-preview/shares":
			_, _ = w.Write(artifactFixture(t, "artifact-shares-page", "two"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/artifacts/ui-preview/shares/s-9z8y7x6w/revoke":
			_, _ = w.Write(artifactFixture(t, "artifact-share", "version-revoked"))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	if err := c.artifact(context.Background(), []string{"share", "new", "ui-preview", "--version", "2", "--label", "For Sam", "--reuse"}); err != nil {
		t.Fatal(err)
	}
	if got != (wire.ArtifactShareNew{Version: 2, Label: "For Sam", Reuse: true}) {
		t.Fatalf("body %#v", got)
	}
	if out.String() != "http://mbp.tail8ed2.ts.net:7690/share/s-1a2b3c4d\n" {
		t.Fatalf("new %q", out.String())
	}
	// --json prints the share.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"share", "new", "ui-preview", "--json"}); err != nil {
		t.Fatal(err)
	}
	var share wire.ArtifactShare
	if err := json.Unmarshal(out.Bytes(), &share); err != nil || share.ID != "s-1a2b3c4d" || share.Label != "Review with Sam" {
		t.Fatalf("json %v %s", err, out.String())
	}
	// ls prints the count and a row for each share, with the revoked ones.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"share", "ls", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	want := squashSpaces("2 share(s) of ui-preview\nID SCOPE VERSION STATE URL\n" +
		"s-1a2b3c4d tailnet latest active http://mbp.tail8ed2.ts.net:7690/share/s-1a2b3c4d\n" +
		"s-9z8y7x6w tailnet v3 revoked http://mbp.tail8ed2.ts.net:7690/share/s-9z8y7x6w\n")
	if squashSpaces(out.String()) != want {
		t.Fatalf("ls:\n%s", out.String())
	}
	// revoke prints the share.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"share", "revoke", "ui-preview", "s-9z8y7x6w"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Revoked s-9z8y7x6w (http://mbp.tail8ed2.ts.net:7690/share/s-9z8y7x6w).\n" {
		t.Fatalf("revoke %q", out.String())
	}
	// A 400 ("Save a version first") exits 2; a 503 (a scope that is off) exits 4 with the reason.
	for _, tc := range []struct {
		status int
		code   int
		reason string
	}{
		{http.StatusBadRequest, 2, "Save a version first"},
		{http.StatusServiceUnavailable, 4, "Tailscale is off on this Mac"},
	} {
		c, _, _ = testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.reason})
		}))
		err := c.artifact(context.Background(), []string{"share", "new", "ui-preview"})
		if !errors.As(err, &e) || e.code != tc.code || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%d gave %v", tc.status, err)
		}
	}
	// A usage error exits 2 before any call.
	for _, args := range [][]string{
		{"share"}, {"share", "x"}, {"share", "new"}, {"share", "new", "a", "b"}, {"share", "new", "ui-preview", "--version", "-1"},
		{"share", "ls"}, {"share", "revoke", "ui-preview"}, {"share", "revoke", "ui-preview", "s-1", "x"},
	} {
		c, _, _ = testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v gave %v", args, err)
		}
	}
}

func TestArtifactPullCommand(t *testing.T) {
	// Without --dir the daemon answers the MCP read, and the command prints it.
	c, out, _ := testCLI(t, "")
	var got wire.ArtifactPull
	pullDaemon(t, c, "read-with-mcp", &got)
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "--ticket", "ACME-142", "--name", "flow"}); err != nil {
		t.Fatal(err)
	}
	if got.Link != "https://claude.ai/artifact/S3tD" || got.Name != "flow" || len(got.Tickets) != 1 || got.Tickets[0] != "ACME-142" {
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
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "--ticket", "ACME-142", "--name", "flow", "--dir", dir}); err != nil {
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
	err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD", "--ticket", "ACME-142", "--name", "flow", "--dir", dir})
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
	err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD"})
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
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD"}); err != nil {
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
	if err := c.artifact(context.Background(), []string{"pull", "https://claude.ai/artifact/S3tD"}); err != nil {
		t.Fatal(err)
	}
	if got.Session != "s1" || got.Harness != "claude" {
		t.Fatalf("body %#v", got)
	}
}

func TestArtifactPullUsage(t *testing.T) {
	for _, args := range [][]string{
		{"pull"}, {"pull", "https://claude.ai/artifact/S3tD", "x"},
		{"pull", "https://claude.ai/artifact/S3tD", "--dir", "rel"},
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
	if got != "/v1/artifacts?ticket=ACME-142" {
		t.Fatal(got)
	}
	for _, want := range []string{"2 artifacts", "ID NAME TICKETS TARGET STATE VERSION UPDATED", "ui-preview-7k2q ui-preview ACME-142 This Mac published 3",
		"flow-9x3m flow ACME-142 Claude · btd waiting (The account answers when it is back.) 1"} {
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
	if got != "/v1/artifacts/ui-preview" || !strings.Contains(squashSpaces(out.String()), "VERSION AT BY FILES BYTES TIER LABEL LOCAL") || !strings.Contains(squashSpaces(out.String()), "v3 ") {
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
	// A row with a link prints the SESSION line before the versions: the state, the session and the reason.
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"artifact":` + string(artifactFixture(t, "artifact-row", "linked-queued")) +
			`,"versions":[{"n":4,"at":"2026-12-18T12:00:00Z","by":"claude","files":3,"bytes":900,"tier":"A"}],"copies":[]}`))
	}))
	out.Reset()
	if err := c.artifact(context.Background(), []string{"ls", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(squashSpaces(out.String()), "SESSION Linked · queued · claude “Add the daemon schema to the contract.” · The agent works.\nVERSION AT BY") {
		t.Errorf("no SESSION line before the versions in:\n%s", out.String())
	}
}

// TestArtifactLsShowsLabel: ls of an artifact prints a LABEL column: the label of a version, or a
// dash when the version has none.
func TestArtifactLsShowsLabel(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(artifactFixture(t, "artifact-detail", "snapshot"))
	}))
	if err := c.artifact(context.Background(), []string{"ls", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	got := squashSpaces(out.String())
	for _, want := range []string{"VERSION AT BY FILES BYTES TIER LABEL LOCAL", "v5 ", " you 4 18240 A snapshot ", "v4 ", " claude 4 18000 A - "} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

func TestArtifactLsUsage(t *testing.T) {
	for _, args := range [][]string{{"ls", "a", "b", "c"}, {"ls", "a", "b", "--project", "P"}} {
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
	if err := c.artifact(context.Background(), []string{"open", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef" || !strings.Contains(out.String(), "Opened ui-preview v3 of ACME-142: http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef") {
		t.Fatalf("%v %s", opened, out.String())
	}
	if err := c.artifact(context.Background(), []string{"open", "ui-preview", "--local"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 2 || opened[1] != "http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef" {
		t.Fatalf("%v", opened)
	}
	// --live is an alias of --local.
	if err := c.artifact(context.Background(), []string{"open", "ui-preview", "--live"}); err != nil || len(opened) != 3 || opened[2] != opened[1] {
		t.Fatalf("%v %v", err, opened)
	}
	for _, args := range [][]string{{"open"}, {"open", "ui-preview", "a", "b"}} {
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
	if err := c.artifact(context.Background(), []string{"publish", "ui-preview", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/artifacts/ui-preview/publish" || gotAgent == "" {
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
	for _, args := range [][]string{{"put", "ACME-142", "."}, {"snapshot", "ui-preview"}, {"ls", "ACME-142"}, {"open", "ui-preview"}, {"publish", "ui-preview"},
		{"link", "ui-preview", "--claude", "9f2c", "--version", "1"}, {"pending"}, {"shared", "ui-preview"}, {"session", "ui-preview"},
		{"comment", "ls", "ui-preview"}, {"comment", "add", "ui-preview", "a text", "--oid", "cta-start"}, {"comment", "reply", "c12", "a text"}, {"comment", "resolve", "c12"}} {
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
	if err := c.artifact(context.Background(), []string{"link", "ui-preview", "--claude", "9f2c", "--version", "v3", "--account", "btd", "--bundle"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/ui-preview/link" || got.Claude != "9f2c" || got.Version != 3 || got.Account != "btd" || !got.Bundle || got.Session != "s1" || got.Harness != "claude" {
		t.Fatalf("%s %#v", path, got)
	}
	if out.String() != "Linked ui-preview v3 of ACME-142: http://127.0.0.1:7690/artifacts/0123456789abcdef0123456789abcdef\n" || errs.Len() != 0 {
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
	if err := c.artifact(context.Background(), []string{"link", "ui-preview", "--claude", "9f2c", "--version", "3", "--session", "s9"}); err != nil {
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
	err := c.artifact(context.Background(), []string{"link", "ui-preview", "--claude", "9f2c", "--version", "3"})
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
	if err := c.artifact(context.Background(), []string{"link", "ui-preview", "--claude", "9f2c", "--version", "3", "--json"}); err != nil {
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
	if query != "session=s1" || squashSpaces(out.String()) != "ui-preview-7k2q btd publish_with_mcp\nflow-9x3m - waiting\n" {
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
	if err := c.artifact(context.Background(), []string{"shared", "ui-preview"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/ui-preview/shared" {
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
	if err := c.artifact(context.Background(), []string{"shared", "ui-preview", "--session", "s1", "--harness", "claude"}); err == nil || err.Error() != "A person confirms the share in claude.ai." || agent != "claude s1" {
		t.Fatalf("%v agent %q", err, agent)
	}
	for _, args := range [][]string{{"shared"}, {"shared", "ui-preview", "x"}} {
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

func TestArtifactTrebiIsUnknown(t *testing.T) {
	c, _, _ := testCLI(t, "")
	err := c.artifact(context.Background(), []string{"trebi", "--", "share", "x"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "unknown artifact command") {
		t.Fatalf("err %v", err)
	}
}

func TestArtifactPutOldForm(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var got wire.ArtifactPut
	artifactDaemon(t, c, "done", &got)
	c.wd = t.TempDir()
	if err := c.artifact(context.Background(), []string{"put", "ACME-142", "./ui"}); err != nil {
		t.Fatal(err)
	}
	if got.ID != "" || got.Name != "ui" || len(got.Tickets) != 1 || got.Tickets[0] != "ACME-142" || !strings.HasSuffix(got.Dir, string(filepath.Separator)+"ui") {
		t.Fatalf("body %#v", got)
	}
}

func TestArtifactTicketsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var path string
	var got wire.ArtifactTickets
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write(artifactFixture(t, "artifact-row", "mac-published"))
	}))
	if err := c.artifact(context.Background(), []string{"tickets", "x", "--add", "A-1", "--remove", "B-2"}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/artifacts/x/tickets" || len(got.Add) != 1 || got.Add[0] != "A-1" || len(got.Remove) != 1 || got.Remove[0] != "B-2" {
		t.Fatalf("%s %#v", path, got)
	}
	if out.String() != "ui-preview now links to ACME-142\n" {
		t.Fatalf("out %q", out.String())
	}
	// No flag is a usage error, and no daemon is called.
	c, _, _ = testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
	var e *exitError
	if err := c.artifact(context.Background(), []string{"tickets", "x"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatalf("exit %v", err)
	}
}

// sessionDaemon serves the session route: a GET answers the page linked-live, and a POST answers the
// page none. A status that is not 200 answers each call with that status and the error of a session
// that ended. Each call goes to calls as "METHOD path body".
func sessionDaemon(t *testing.T, c *cli, calls *[]string, status int) {
	t.Helper()
	live := artifactFixture(t, "artifact-session-page", "linked-live")
	none := artifactFixture(t, "artifact-session-page", "none")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*calls = append(*calls, r.Method+" "+r.URL.Path+" "+string(body))
		switch {
		case status != http.StatusOK:
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"The session cli:s1 ended. Link a running session."}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write(live)
		default:
			_, _ = w.Write(none)
		}
	}))
}

// localTime gives the time of a fixture as the CLI prints it: the local time of the machine.
func localTime(t *testing.T, s string) string {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at.Local().Format("2006-01-02 15:04")
}

// TestArtifactSessionShow: with no flag, session gets the page and prints the state line, the
// closed links and the running sessions.
func TestArtifactSessionShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.errOut = &bytes.Buffer{}
	var calls []string
	sessionDaemon(t, c, &calls, http.StatusOK)
	if err := c.artifact(context.Background(), []string{"session", "ui-preview-7k2q"}); err != nil {
		t.Fatal(err)
	}
	want := "SESSION Linked · live · claude “Add the daemon schema to the contract.”\n" +
		"LINKED AT UNTIL BY CAUSE VERSION SESSION\n" +
		localTime(t, "2026-12-18T09:14:02Z") + " " + localTime(t, "2026-12-18T12:05:00Z") + " claude new v1 claude “Explain the Codex app-server handshake.”\n" +
		"2 running session(s); link one with --set <id>\n" +
		"ID HARNESS TITLE FOLDER\n" +
		"tab-1:leaf-1 claude Add the daemon schema to the contract. /Users/dev/code/oversire/.wt/oversire-241\n" +
		"cli:ses_5d4c3b2a1e9f opencode Fix the export of a canvas /Users/dev/code/oversire/.wt/oversire-260\n"
	if got := squashSpaces(out.String()); got != squashSpaces(want) {
		t.Errorf("out:\n%s\nwant:\n%s", got, squashSpaces(want))
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "GET /v1/artifacts/ui-preview-7k2q/session") {
		t.Errorf("calls %q", calls)
	}
}

// TestArtifactSessionHere: --here posts the session of the caller from the env of an OpenCode
// session, with its harness. Out of an agent session it is a usage error, and no daemon is called.
func TestArtifactSessionHere(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.errOut = &bytes.Buffer{}
	var calls []string
	sessionDaemon(t, c, &calls, http.StatusOK)
	agentEnv(c, map[string]string{"OPENCODE_SESSION_ID": "ses_1", "ORCA_OPENCODE_AGENT": "opencode2", "OVERSIRE_SESSION": "v-1", "ORCA_PANE_KEY": "p-7"})
	if err := c.artifact(context.Background(), []string{"session", "ui-preview-7k2q", "--here"}); err != nil {
		t.Fatal(err)
	}
	want := `POST /v1/artifacts/ui-preview-7k2q/session {"here":{"session":"v-1","paneKey":"p-7","harnessSession":"ses_1","harness":"opencode2"}}`
	if len(calls) != 1 || calls[0] != want || !strings.HasPrefix(out.String(), "SESSION Not linked\n") {
		t.Fatalf("calls %q out %q", calls, out.String())
	}
	c, _, _ = testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
	var e *exitError
	if err := c.artifact(context.Background(), []string{"session", "ui-preview-7k2q", "--here"}); !errors.As(err, &e) || e.code != 2 ||
		!strings.Contains(err.Error(), "Run --here in an agent session, or use --set.") {
		t.Fatalf("exit %v", err)
	}
}

// TestArtifactSessionSetAndClear: --set posts the session, --clear posts clear, and --json prints the page.
func TestArtifactSessionSetAndClear(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.errOut = &bytes.Buffer{}
	var calls []string
	sessionDaemon(t, c, &calls, http.StatusOK)
	base := "/v1/artifacts/ui-preview-7k2q/session "
	for _, args := range [][]string{{"session", "ui-preview-7k2q", "--set", "tab-1:leaf-1"}, {"session", "ui-preview-7k2q", "--clear"}, {"session", "ui-preview-7k2q", "--json"}} {
		if err := c.artifact(context.Background(), args); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"POST " + base + `{"session":"tab-1:leaf-1"}`, "POST " + base + `{"clear":true}`, "GET " + base}
	// The two calls print their page; the JSON of the GET follows.
	printed := "SESSION Not linked\nSESSION Not linked\n"
	if !reflect.DeepEqual(calls, want) || !strings.HasPrefix(out.String(), printed) {
		t.Fatalf("calls %q out %q", calls, out.String())
	}
	var page wire.ArtifactSessionPage
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out.String(), printed)), &page); err != nil ||
		page.Artifact != "ui-preview-7k2q" || page.Link.State != wire.ArtifactSessionLive || len(page.Sessions) != 2 {
		t.Fatalf("%v %s", err, out.String())
	}
}

// TestArtifactSessionUsage: no ref, or two of the flags, is exit 2 with no call. A 409 of the daemon is
// exit 1 with the message of the daemon.
func TestArtifactSessionUsage(t *testing.T) {
	for _, args := range [][]string{{"session"}, {"session", "--set", "s1"}, {"session", "--clear"}, {"session", "x", "--set", "s1", "--clear"},
		{"session", "x", "--here", "--clear"}, {"session", "x", "--set", "s1", "--clear", "--here"}, {"session", "x", "y"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	c, _, _ := testCLI(t, "")
	var calls []string
	sessionDaemon(t, c, &calls, http.StatusConflict)
	err := c.artifact(context.Background(), []string{"session", "x", "--set", "cli:s1"})
	var e *exitError
	if err == nil || errors.As(err, &e) || err.Error() != "The session cli:s1 ended. Link a running session." || len(calls) != 1 {
		t.Fatalf("a 409: %v", err)
	}
}

// TestArtifactCallerOfNewPutPull: in a Claude session, new, put and pull send the caller of the link with
// the harness. The put and the pull keep their session for the Claude account.
func TestArtifactCallerOfNewPutPull(t *testing.T) {
	for _, tc := range []struct {
		name, path, fixtures, answer string
		args                         []string
		session                      string
	}{
		{"new", "/v1/artifacts", "artifact-created", "canvas", []string{"new", "--name", "onboarding"}, ""},
		{"put", "/v1/artifacts/put", "artifact-answer", "done", []string{"put", "ACME-142", t.TempDir()}, "s1"},
		{"pull", "/v1/artifacts/pull", "artifact-answer", "read-with-mcp", []string{"pull", "https://claude.ai/artifact/9f2c"}, "s1"},
	} {
		c, _, _ := testCLI(t, "")
		c.errOut = &bytes.Buffer{}
		agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
		var path string
		var got struct {
			Caller  *wire.MergeCaller `json:"caller"`
			Session string            `json:"session"`
		}
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write(artifactFixture(t, tc.fixtures, tc.answer))
		}))
		if err := c.artifact(context.Background(), tc.args); err != nil {
			t.Fatal(err)
		}
		if path != tc.path || got.Session != tc.session || got.Caller == nil || *got.Caller != (wire.MergeCaller{HarnessSession: "s1", Harness: "claude"}) {
			t.Errorf("%s: %s session %q caller %+v", tc.name, path, got.Session, got.Caller)
		}
	}
}

// TestArtifactLinkNote: new, put and pull say on stderr what the call did to the link. The exit code
// does not change.
func TestArtifactLinkNote(t *testing.T) {
	other := string(artifactFixture(t, "artifact-answer", "linked-other"))
	linked := strings.Replace(other, `"result": "other"`, `"result": "linked"`, 1)
	created := string(artifactFixture(t, "artifact-created", "linked"))
	if linked == other {
		t.Fatal("the fixture linked-other has no result other")
	}
	for _, tc := range []struct {
		name, path, answer, stderr string
		args                       []string
	}{
		{"put keeps the link of another session", "/v1/artifacts/put", other,
			"Saved ui-preview v5 of ACME-142. Target: This Mac.\n" +
				"Linked to another session: claude “Add the daemon schema to the contract.” (live). To take it, run: oversire artifact session ui-preview-7k2q --here\n",
			[]string{"put", "ACME-142", t.TempDir()}},
		{"put makes the link", "/v1/artifacts/put", linked, "Saved ui-preview v5 of ACME-142. Target: This Mac.\nLinked to this session.\n",
			[]string{"put", "ACME-142", t.TempDir()}},
		{"pull makes the link", "/v1/artifacts/pull", linked, "Pulled ui-preview v5 of ACME-142. Target: This Mac.\nLinked to this session.\n",
			[]string{"pull", "https://claude.ai/artifact/9f2c"}},
		{"new makes the link", "/v1/artifacts", created, "Linked to this session.\n", []string{"new", "--name", "onboarding-canvas"}},
	} {
		c, _, _ := testCLI(t, "")
		errs := &bytes.Buffer{}
		c.errOut = errs
		var path string
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			_, _ = w.Write([]byte(tc.answer))
		}))
		if err := c.artifact(context.Background(), tc.args); err != nil || path != tc.path || errs.String() != tc.stderr {
			t.Errorf("%s: %v %s stderr %q", tc.name, err, path, errs.String())
		}
	}
}

// systemDaemon serves the calls of the design system commands. The list answers the design-system row, the detail
// of a name answers that row with its versions, and the settings and the install answer what they got. Each call
// goes to calls as "METHOD path?query body".
func systemDaemon(t *testing.T, c *cli, calls *[]string) {
	t.Helper()
	design := artifactFixture(t, "artifact-row", "design-system")
	canvas := artifactFixture(t, "artifact-row", "draft")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts":
			_, _ = w.Write([]byte(`{"artifacts":[` + string(design) + `]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts/acme-ds":
			_, _ = w.Write([]byte(`{"artifact":` + string(design) + `,"versions":[{"n":2,"at":"2026-12-18T12:10:00Z","by":"claude","files":3,"bytes":900,"tier":"A"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifacts/onboarding-canvas":
			_, _ = w.Write([]byte(`{"artifact":` + string(canvas) + `,"versions":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/artifact-settings":
			_, _ = w.Write(artifactFixture(t, "artifact-settings", "none"))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/artifact-settings":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/artifacts/onboarding-canvas-7k2q/systems":
			row := strings.Replace(string(canvas), `"draft":`, `"systems":["acme-ds-7k2q"],"draft":`, 1)
			_, _ = w.Write([]byte(row))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
}

// TestArtifactSystemCommands (OVERSIRE-986) runs the three design system commands against a daemon of the test:
// ls sends the kind filter, default shows and sets the default by a name, and install resolves the two names to
// ids and posts the install.
func TestArtifactSystemCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var calls []string
	systemDaemon(t, c, &calls)
	last := func() string {
		t.Helper()
		if len(calls) == 0 {
			t.Fatal("no call")
		}
		return calls[len(calls)-1]
	}
	if err := c.artifact(context.Background(), []string{"system", "ls"}); err != nil {
		t.Fatal(err)
	}
	if last() != "GET /v1/artifacts?kind=design-system " {
		t.Fatalf("ls: %q", last())
	}
	for _, want := range []string{"1 design system\n", "ID NAME TICKETS TARGET STATE VERSION UPDATED", "acme-ds-7k2q acme-ds ACME-142 This Mac - -"} {
		if !strings.Contains(squashSpaces(out.String()), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.ArtifactsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].Kind != "design-system" {
		t.Fatalf("json: %v %s", err, out.String())
	}
	// default: with no positional it shows the setting; a name sets it after the daemon resolves it to the id.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "default"}); err != nil {
		t.Fatal(err)
	}
	if last() != "GET /v1/artifact-settings " || out.String() != "No default design system.\n" {
		t.Fatalf("default: %q %q", last(), out.String())
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "default", "acme-ds"}); err != nil {
		t.Fatal(err)
	}
	if last() != `PUT /v1/artifact-settings {"designSystem":"acme-ds-7k2q"}` || out.String() != "Default design system: acme-ds-7k2q\n" {
		t.Fatalf("default set: %q %q", last(), out.String())
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "default", "none", "--json"}); err != nil {
		t.Fatal(err)
	}
	if last() != "PUT /v1/artifact-settings {}" || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("default none: %q %q", last(), out.String())
	}
	// install <system> <artifact>: both positionals are names, and the route takes their ids.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "install", "acme-ds", "onboarding-canvas"}); err != nil {
		t.Fatal(err)
	}
	if last() != `POST /v1/artifacts/onboarding-canvas-7k2q/systems {"system":"acme-ds-7k2q"}` || out.String() != "Installed acme-ds into onboarding-canvas.\n" {
		t.Fatalf("install: %q %q", last(), out.String())
	}
	if n := len(calls); n != 9 || calls[n-2] != "GET /v1/artifacts/onboarding-canvas " || calls[n-3] != "GET /v1/artifacts/acme-ds " {
		t.Fatalf("the install does not resolve the two names first: %q", calls)
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"system", "install", "acme-ds", "onboarding-canvas", "--json"}); err != nil {
		t.Fatal(err)
	}
	var row wire.ArtifactRow
	if err := json.Unmarshal(out.Bytes(), &row); err != nil || !reflect.DeepEqual(row.Systems, []string{"acme-ds-7k2q"}) {
		t.Fatalf("install json: %v %s", err, out.String())
	}
}

// TestArtifactNewNoSystem: the flag goes into the body, so the daemon makes the draft without the default system.
func TestArtifactNewNoSystem(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var got wire.ArtifactNew
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"artifact":{"id":"flow-7k2q","name":"flow","tickets":[],"machine":"mbp","latest":0,"target":"mac","local":"http://127.0.0.1:7690/artifacts/abc","comments":0,"updatedAt":"2026-12-18T12:00:00Z"},"draft":"/data/drafts/flow-7k2q","live":"http://127.0.0.1:7690/artifacts/abc"}`))
	}))
	if err := c.artifact(context.Background(), []string{"new", "--kind", "canvas", "--no-system"}); err != nil {
		t.Fatal(err)
	}
	if !got.NoSystem || got.Kind != "canvas" {
		t.Fatalf("body %#v", got)
	}
}

// TestArtifactSystemUsage: a wrong sub-command or a wrong number of positionals is a usage error, and no daemon
// is called.
func TestArtifactSystemUsage(t *testing.T) {
	for _, args := range [][]string{
		{"system"}, {"system", "bogus"}, {"system", "ls", "extra"}, {"system", "default", "a", "b"},
		{"system", "install", "one"}, {"system", "install", "a", "b", "c"},
	} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestArtifactSystemInstallPaired: the install writes into a draft of the machine of the daemon, so a paired CLI
// stops before it calls the daemon and names the machine to run the command on.
func TestArtifactSystemInstallPaired(t *testing.T) {
	c, _, _ := testCLI(t, "")
	link := `{"target":"mbp","group":"g","device":"DEV1","name":"mini","machine":"mini","host":"mbp","bases":["http://127.0.0.1:1/"]}`
	if err := os.WriteFile(c.clientFile(), []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a paired client called the daemon") }))
	err := c.artifact(context.Background(), []string{"system", "install", "acme-ds", "onboarding-canvas"})
	if err == nil || err.Error() != "The install writes into a draft on mbp. Run it on mbp." {
		t.Fatalf("the paired install gave %v", err)
	}
}

// commentList is the answer of the list route in the comment tests: one open thread and the answer of an agent.
const commentList = `{"comments":[{"id":"c12","artifact_id":"ui-preview-7k2q","version":4,"anchor":{"element":{"oid":"cta-start","tag":"button","text":"Get started"}},"text":"This button is too close\nto the form.","author_kind":"user","author":"Fritz","state":"open","batch":"b1","orphaned":false,"revision":2,"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:01:00Z"},{"id":"c15","artifact_id":"ui-preview-7k2q","version":4,"parent_id":"c12","anchor":{"element":{"oid":"cta-start","tag":"button","text":"Get started"}},"text":"Moved it.","author_kind":"agent","author":"claude s1","state":"open","orphaned":false,"revision":1,"created_at":"2026-12-21T10:05:00Z","updated_at":"2026-12-21T10:05:00Z"}]}`

// TestArtifactCommentCommands: ls sends the filters and prints a line for each thread and for each reply under its
// thread. add posts the element and the text, with the agent header in an agent session. reply posts the text and the
// version of --addressed. resolve prints the thread. A bad flag or positional is a usage error with no call.
func TestArtifactCommentCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var calls []string
	var added wire.ArtifactCommentNew
	var replied wire.ArtifactCommentReply
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" agent="+r.Header.Get("X-OverSire-Agent")+" "+string(body))
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(commentList))
		case strings.HasSuffix(r.URL.Path, "/reply"):
			_ = json.Unmarshal(body, &replied)
			_, _ = w.Write([]byte(`{"id":"c15","artifact_id":"ui-preview-7k2q","version":4,"parent_id":"c12","text":"Moved it.","author_kind":"agent","author":"claude s1","state":"open","orphaned":false,"revision":1,"addressed":5}`))
		case strings.HasSuffix(r.URL.Path, "/resolve"):
			_, _ = w.Write([]byte(`{"id":"c12","artifact_id":"ui-preview-7k2q","version":4,"text":"This button is too close.","author_kind":"user","author":"Fritz","state":"resolved","orphaned":false,"revision":3}`))
		default:
			_ = json.Unmarshal(body, &added)
			_, _ = w.Write([]byte(`{"id":"c16","artifact_id":"ui-preview-7k2q","version":4,"text":"What is this?","author_kind":"agent","author":"claude s1","state":"open","orphaned":false,"revision":1}`))
		}
	}))
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	if err := c.artifact(context.Background(), []string{"comment", "ls", "ui-preview", "--state", "open", "--version", "4"}); err != nil {
		t.Fatal(err)
	}
	if calls[0] != "GET /v1/artifacts/ui-preview/comments?state=open&version=4 agent= " {
		t.Fatalf("call %q", calls[0])
	}
	want := squashSpaces("ID STATE VERSION ANCHOR PLACE AUTHOR TEXT\nc12 open from v4 Element · button “Get started” Fritz This button is too close\n  c15 open claude s1 Moved it.\n")
	if got := squashSpaces(out.String()); got != want {
		t.Fatalf("ls:\n%s\nwant:\n%s", got, want)
	}
	// --json prints the answer of the daemon. An agent session names the agent in the header.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"comment", "add", "ui-preview", "What is this?", "--oid", "cta-start", "--json"}); err != nil {
		t.Fatal(err)
	}
	if added != (wire.ArtifactCommentNew{OID: "cta-start", Text: "What is this?"}) ||
		calls[1] != `POST /v1/artifacts/ui-preview/comments agent=claude s1 {"oid":"cta-start","text":"What is this?"}` {
		t.Fatalf("add %+v call %q", added, calls[1])
	}
	var com struct{ ID, State string }
	if err := json.Unmarshal(out.Bytes(), &com); err != nil || com.ID != "c16" || com.State != "open" {
		t.Fatalf("%v %s", err, out.String())
	}
	// Out of an agent session the header is empty: the comment is pending.
	agentEnv(c, nil)
	out.Reset()
	if err := c.artifact(context.Background(), []string{"comment", "add", "ui-preview", "Move this.", "--board", "b.html"}); err != nil {
		t.Fatal(err)
	}
	if added != (wire.ArtifactCommentNew{Board: "b.html", Text: "Move this."}) || out.String() != "Added c16 (open) on ui-preview-7k2q v4.\n" ||
		calls[2] != `POST /v1/artifacts/ui-preview/comments agent= {"board":"b.html","oid":"","text":"Move this."}` {
		t.Fatalf("add %+v out %q call %q", added, out.String(), calls[2])
	}
	// --addressed takes v5.
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	out.Reset()
	if err := c.artifact(context.Background(), []string{"comment", "reply", "c12", "Moved it.", "--addressed", "v5"}); err != nil {
		t.Fatal(err)
	}
	if replied != (wire.ArtifactCommentReply{Text: "Moved it.", Addressed: 5}) || out.String() != "Answered c12 with c15 (addressed in v5).\n" ||
		calls[3] != `POST /v1/artifact-comments/c12/reply agent=claude s1 {"text":"Moved it.","addressed":5}` {
		t.Fatalf("reply %+v out %q call %q", replied, out.String(), calls[3])
	}
	agentEnv(c, nil)
	out.Reset()
	if err := c.artifact(context.Background(), []string{"comment", "resolve", "c12"}); err != nil || out.String() != "Resolved c12 on ui-preview-7k2q v4.\n" ||
		calls[4] != "POST /v1/artifact-comments/c12/resolve agent= " {
		t.Fatalf("resolve %v out %q call %q", err, out.String(), calls[4])
	}
	// A usage error exits 2 before any call.
	for _, args := range [][]string{
		{"comment"}, {"comment", "nope"}, {"comment", "ls"}, {"comment", "ls", "a", "b"}, {"comment", "ls", "a", "--state", "bogus"}, {"comment", "ls", "a", "--version", "-1"},
		{"comment", "add", "a", "a text"}, {"comment", "add", "a", "--oid", "o"}, {"comment", "add", "a", "a text", "--oid", "o", "--board", "b.html"},
		{"comment", "add", "a", "a text", "--version", "-1"}, {"comment", "reply", "c12"}, {"comment", "reply", "c12", "a text", "x"}, {"comment", "reply", "c12", "a text", "--addressed", "x"},
		{"comment", "resolve"}, {"comment", "resolve", "c12", "x"},
	} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.artifact(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v gave %v", args, err)
		}
	}
}

// TestArtifactCommentResolveAgent: only a person resolves. The daemon answers 403 to an agent, and the command
// prints the reason. The error is not an exit error, so the exit is 1.
func TestArtifactCommentResolveAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	var agent string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("X-OverSire-Agent")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"only a person resolves a comment"}`))
	}))
	err := c.artifact(context.Background(), []string{"comment", "resolve", "c12"})
	var e *exitError
	if err == nil || err.Error() != "only a person resolves a comment" || errors.As(err, &e) || agent != "claude s1" {
		t.Fatalf("the resolve of an agent gave %v (agent %q)", err, agent)
	}
}

// commentListIn is the answer of the list route in the test of --in: two threads of v1 with their match in v2, the
// reply of the second one, a thread of v2 and a thread of v3.
const commentListIn = `{"comments":[
{"id":"c1","artifact_id":"ui-preview-7k2q","version":1,"anchor":{"element":{"oid":"a","tag":"button","text":"Alpha"}},"text":"Gone","author_kind":"agent","author":"claude","state":"open","orphaned":true,"revision":1,"match":{"version":2,"status":"missing","check":"source"},"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:00:00Z"},
{"id":"c2","artifact_id":"ui-preview-7k2q","version":1,"anchor":{"element":{"oid":"b","tag":"button","text":"Beta"}},"text":"Change","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"match":{"version":2,"status":"changed","changes":["text"],"check":"layout"},"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:00:00Z"},
{"id":"c3","artifact_id":"ui-preview-7k2q","version":1,"parent_id":"c2","anchor":{"element":{"oid":"b","tag":"button","text":"Beta"}},"text":"Reply","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"created_at":"2026-12-21T10:05:00Z","updated_at":"2026-12-21T10:05:00Z"},
{"id":"c4","artifact_id":"ui-preview-7k2q","version":2,"anchor":{"element":{"oid":"c","tag":"button","text":"Gamma"}},"text":"New","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"created_at":"2026-12-21T10:06:00Z","updated_at":"2026-12-21T10:06:00Z"},
{"id":"c5","artifact_id":"ui-preview-7k2q","version":3,"anchor":{"element":{"oid":"d","tag":"button","text":"Delta"}},"text":"Later","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"created_at":"2026-12-21T10:07:00Z","updated_at":"2026-12-21T10:07:00Z"}]}`

// commentListV1 is the threads of v1 with their match in v3.
const commentListV1 = `{"comments":[
{"id":"c1","artifact_id":"ui-preview-7k2q","version":1,"anchor":{"element":{"oid":"a","tag":"button","text":"Alpha"}},"text":"Gone","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"match":{"version":3,"status":"same","check":"layout"},"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:00:00Z"},
{"id":"c2","artifact_id":"ui-preview-7k2q","version":1,"anchor":{"element":{"oid":"b","tag":"button","text":"Beta"}},"text":"Change","author_kind":"agent","author":"claude","state":"open","orphaned":false,"revision":1,"match":{"version":3,"status":"changed","changes":["text"],"check":"source"},"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:00:00Z"}]}`

// TestArtifactCommentLsIn: --in sends the version of the anchor status and prints, on each thread, the tag of its
// version and the status. With no --in, the daemon gives the status in the latest version. --version and --in combine.
func TestArtifactCommentLsIn(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var calls []string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.RequestURI())
		if r.URL.Query().Get("version") == "1" {
			_, _ = w.Write([]byte(commentListV1))
			return
		}
		_, _ = w.Write([]byte(commentListIn))
	}))
	for _, tc := range []struct {
		name string
		args []string
		call string
		want string
	}{
		{"in", []string{"--in", "v2"}, "/v1/artifacts/ui-preview/comments?in=2", squashSpaces("ID STATE VERSION ANCHOR PLACE AUTHOR TEXT\n" +
			"c1 open from v1 not in v2 Element · button “Alpha” claude Gone\n" +
			"c2 open from v1 changed (text) Element · button “Beta” claude Change\n  c3 open claude Reply\n" +
			"c4 open from v2 same Element · button “Gamma” claude New\n" +
			"c5 open from v3 later Element · button “Delta” claude Later\n")},
		{"the latest version", nil, "/v1/artifacts/ui-preview/comments", squashSpaces("ID STATE VERSION ANCHOR PLACE AUTHOR TEXT\n" +
			"c1 open from v1 not in v2 Element · button “Alpha” claude Gone\n" +
			"c2 open from v1 changed (text) Element · button “Beta” claude Change\n  c3 open claude Reply\n" +
			"c4 open from v2 same Element · button “Gamma” claude New\n" +
			"c5 open from v3 later Element · button “Delta” claude Later\n")},
		{"version and in", []string{"--version", "1", "--in", "3"}, "/v1/artifacts/ui-preview/comments?in=3&version=1", squashSpaces("ID STATE VERSION ANCHOR PLACE AUTHOR TEXT\n" +
			"c1 open from v1 same Element · button “Alpha” claude Gone\n" +
			"c2 open from v1 changed (text) Element · button “Beta” claude Change\n")},
	} {
		out.Reset()
		if err := c.artifact(context.Background(), append([]string{"comment", "ls", "ui-preview"}, tc.args...)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := squashSpaces(out.String()); got != tc.want || calls[len(calls)-1] != tc.call {
			t.Errorf("%s:\n%s\nwant:\n%s\ncall %q, want %q", tc.name, got, tc.want, calls[len(calls)-1], tc.call)
		}
	}
	// --in takes v5 or 5, and a bad value is a usage error with no call.
	out.Reset()
	if err := c.artifact(context.Background(), []string{"comment", "ls", "ui-preview", "--in", "5"}); err != nil || calls[len(calls)-1] != "/v1/artifacts/ui-preview/comments?in=5" {
		t.Fatalf("5 gave %v, call %q", err, calls[len(calls)-1])
	}
	c, _, _ = testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
	var e *exitError
	if err := c.artifact(context.Background(), []string{"comment", "ls", "ui-preview", "--in", "x"}); !errors.As(err, &e) || e.code != 2 {
		t.Errorf("a bad --in gave %v", err)
	}
}

func TestArtifactOtherMachines(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		call  string
		agent string
		reply string // fixture folder and name
		want  []string
	}{
		{
			name: "ls --all", args: []string{"ls", "--all"}, call: "GET /v1/artifacts?all=1&limit=20", reply: "artifacts-page/machines",
			want: []string{"MACHINE", "mini", "top: top does not answer."},
		},
		{name: "detail", args: []string{"ls", "a1", "--machine", "mini"}, call: "GET /v1/artifacts/a1?machine=mini", reply: "artifact-detail/three-versions"},
		{name: "publish", args: []string{"publish", "a1", "--machine", "mini"}, call: "POST /v1/artifacts/a1/publish?machine=mini", reply: "artifact-answer/done"},
		{
			name: "move of an agent", args: []string{"move", "a1", "--to", "mac", "--machine", "mini", "--harness", "claude", "--session", "s1"},
			call: "POST /v1/artifacts/move?machine=mini", agent: "claude s1",
		},
		{name: "share ls", args: []string{"share", "ls", "a1", "--machine", "my mini"}, call: "GET /v1/artifacts/a1/shares?machine=my+mini"},
		{name: "usage: machine with no artifact", args: []string{"ls", "--machine", "mini"}},
		{name: "usage: all with one artifact", args: []string{"ls", "a1", "--all"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			errOut := &bytes.Buffer{}
			c.errOut = errOut
			var call, agent string
			fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call, agent = r.Method+" "+r.URL.RequestURI(), r.Header.Get("X-OverSire-Agent")
				dir, name, _ := strings.Cut(tc.reply, "/")
				if name == "" {
					_, _ = io.WriteString(w, "{}")
					return
				}
				_, _ = w.Write(artifactFixture(t, dir, name))
			}))
			err := c.artifact(context.Background(), tc.args)
			if tc.call == "" {
				var e *exitError
				if !errors.As(err, &e) || e.code != 2 || call != "" {
					t.Fatalf("err = %v, call %q", err, call)
				}
				return
			}
			if err != nil || call != tc.call || agent != tc.agent {
				t.Fatalf("err = %v, call %q, agent %q", err, call, agent)
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String()+errOut.String(), want) {
					t.Errorf("no %q in:\n%s%s", want, out, errOut)
				}
			}
		})
	}
}
