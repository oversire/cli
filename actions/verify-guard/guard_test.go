//go:build !windows

// Package verifyguard tests guard.sh with a fake gh that answers from fixture files.
package verifyguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const fakeGH = `#!/bin/sh
[ -n "$FAKE_GH_FAIL" ] && { echo "HTTP 500: server error" >&2; exit 1; }
[ "$1" = api ] || { echo "only api" >&2; exit 2; }
key=$(printf '%s' "$2" | tr -c 'A-Za-z0-9._-' '_')
[ -f "$FAKE_GH_DIR/$key" ] || { echo "HTTP 404: Not Found ($2)" >&2; exit 1; }
cat "$FAKE_GH_DIR/$key"
`

var unsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

type guard struct {
	t        *testing.T
	dir, bin string
	env      map[string]string
}

func newGuard(t *testing.T) *guard {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	g := &guard{t: t, dir: t.TempDir(), bin: t.TempDir()}
	if err := os.WriteFile(filepath.Join(g.bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	g.env = map[string]string{
		"INPUT_JOB": "test", "INPUT_LOGINS": "Alice, bob", "INPUT_TIMEOUT": "0", "GUARD_POLL": "0.2",
		"GITHUB_REPOSITORY": "o/r", "GITHUB_SHA": "c1", "GUARD_EVENT": "push",
	}
	return g
}

// answer makes gh api <path> give body.
func (g *guard) answer(path, body string) {
	if err := os.WriteFile(filepath.Join(g.dir, unsafe.ReplaceAllString(path, "_")), []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

type result struct {
	covered, reason, stdout, summary string
	took                             time.Duration
}

func (g *guard) run() result {
	g.t.Helper()
	out := filepath.Join(g.t.TempDir(), "out")
	sum := filepath.Join(g.t.TempDir(), "summary")
	cmd := exec.Command("./guard.sh")
	cmd.Env = []string{"PATH=" + g.bin + ":" + os.Getenv("PATH"), "FAKE_GH_DIR=" + g.dir, "GITHUB_OUTPUT=" + out, "GITHUB_STEP_SUMMARY=" + sum}
	for k, v := range g.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	start := time.Now()
	stdout, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("the guard failed: %v %s", err, stdout)
	}
	r := result{stdout: string(stdout), took: time.Since(start)}
	b, _ := os.ReadFile(out)
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "covered="); ok {
			r.covered = v
		}
		if v, ok := strings.CutPrefix(line, "reason="); ok {
			r.reason = v
		}
	}
	s, _ := os.ReadFile(sum)
	r.summary = string(s)
	return r
}

const (
	okStatus    = `[{"context":"oversire/verify/test","state":"success","description":"Local pass on mbp, 1m30s","creator":{"login":"alice"}}]`
	otherStatus = `[{"context":"oversire/verify/test","state":"success","description":"x","creator":{"login":"mallory"}},{"context":"oversire/verify/lint","state":"success","creator":{"login":"alice"}}]`
)

// earlierRun gives the fixtures of a successful run 7 of ci.yml on tree t1, with the job test (id 70).
func (g *guard) earlierRun(annotations string) {
	g.env["GUARD_WORKFLOW_REF"] = "o/r/.github/workflows/ci.yml@refs/heads/main"
	g.env["GITHUB_RUN_ID"], g.env["RUNNER_NAME"] = "9", "runner-1"
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", `[]`)
	g.answer("repos/o/r/commits/c1", `{"sha":"c1","commit":{"tree":{"sha":"t1"}}}`)
	g.answer("repos/o/r/actions/runs/9/attempts/1/jobs?per_page=100", `{"jobs":[{"id":90,"name":"test","runner_name":"runner-1","status":"in_progress"}]}`)
	recent := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	g.answer("repos/o/r/actions/workflows/ci.yml/runs?status=success&per_page=20",
		`{"workflow_runs":[{"id":9,"head_commit":{"tree_id":"t1"},"created_at":"`+recent+`"},{"id":7,"head_commit":{"tree_id":"t1"},"created_at":"`+recent+`"},{"id":6,"head_commit":{"tree_id":"t0"},"created_at":"`+recent+`"}]}`)
	g.answer("repos/o/r/actions/runs/7/jobs?per_page=100", `{"jobs":[{"id":70,"name":"test","conclusion":"success"},{"id":71,"name":"lint","conclusion":"success"}]}`)
	g.answer("repos/o/r/check-runs/70/annotations", annotations)
}

func TestGuardNoLogins(t *testing.T) {
	g := newGuard(t)
	g.env["INPUT_LOGINS"] = " , "
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", okStatus)
	if r := g.run(); r.covered != "false" || r.reason != "no allowed logins" {
		t.Fatalf("%+v", r)
	}
}

func TestGuardLocalStatus(t *testing.T) {
	g := newGuard(t)
	g.env["INPUT_LOGINS"] = "ALICE"
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", okStatus)
	if r := g.run(); r.covered != "true" || r.reason != "local pass: Local pass on mbp, 1m30s" {
		t.Fatalf("%+v", r)
	}
}

func TestGuardWrongLogin(t *testing.T) {
	g := newGuard(t)
	g.env["INPUT_TIMEOUT"] = "1"
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", otherStatus)
	r := g.run()
	if r.covered != "false" || r.reason != "no pass for this tree" || r.took < time.Second {
		t.Fatalf("%+v", r)
	}
}

func TestGuardEarlierCIPassSameTree(t *testing.T) {
	g := newGuard(t)
	g.earlierRun(`[]`)
	if r := g.run(); r.covered != "true" || r.reason != "CI pass in run 7" {
		t.Fatalf("%+v", r)
	}
}

func TestGuardEarlierGuardedJobDoesNotCount(t *testing.T) {
	g := newGuard(t)
	g.earlierRun(`[{"title":"OverSire verify guard","message":"covered: local pass"}]`)
	if r := g.run(); r.covered != "false" || r.reason != "no pass for this tree" {
		t.Fatalf("%+v", r)
	}
}

func TestGuardWritesTheAnnotation(t *testing.T) {
	g := newGuard(t)
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", okStatus)
	r := g.run()
	if !strings.Contains(r.stdout, "::notice title=OverSire verify guard::covered: local pass: Local pass on mbp, 1m30s\n") {
		t.Fatalf("%q", r.stdout)
	}
	if !strings.Contains(r.summary, "covered=true") {
		t.Fatalf("%q", r.summary)
	}
	g2 := newGuard(t)
	g2.answer("repos/o/r/commits/c1/statuses?per_page=100", `[]`)
	if r := g2.run(); strings.Contains(r.stdout, "::notice") {
		t.Fatalf("no cover, but %q", r.stdout)
	}
}

func TestGuardPRBehind(t *testing.T) {
	g := newGuard(t)
	g.env["GUARD_EVENT"], g.env["GUARD_PR_BASE"], g.env["GUARD_PR_HEAD"] = "pull_request", "b1", "c1"
	g.answer("repos/o/r/compare/b1...c1", `{"behind_by":2,"ahead_by":1}`)
	g.answer("repos/o/r/commits/c1/statuses?per_page=100", okStatus)
	if r := g.run(); r.covered != "false" || r.reason != "the PR is behind its base" {
		t.Fatalf("%+v", r)
	}
	g.answer("repos/o/r/compare/b1...c1", `{"behind_by":0,"ahead_by":1}`)
	if r := g.run(); r.covered != "true" {
		t.Fatalf("not behind: %+v", r)
	}
}

func TestGuardAPIErrorNeverFails(t *testing.T) {
	g := newGuard(t)
	g.env["FAKE_GH_FAIL"] = "1"
	if r := g.run(); r.covered != "false" || r.reason != "API error: HTTP 500: server error" {
		t.Fatalf("%+v", r)
	}
}
