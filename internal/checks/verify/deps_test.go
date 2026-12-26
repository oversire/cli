//go:build !windows

package verify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

func TestDetectDeps(t *testing.T) {
	bin := t.TempDir()
	for _, n := range []string{"pnpm", "yarn"} {
		write(t, bin, n, "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(bin, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		path  string
		want  []DepsStep // Manager, Argv, Env, Output, Lockfile
	}{
		{"npm", map[string]string{"package-lock.json": "{}"}, bin, []DepsStep{{Manager: "npm", Lockfile: "package-lock.json", Argv: []string{"npm", "ci"}, Output: "node_modules"}}},
		{"pnpm", map[string]string{"pnpm-lock.yaml": "x"}, bin, []DepsStep{{Manager: "pnpm", Lockfile: "pnpm-lock.yaml", Argv: []string{"pnpm", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"pnpm with no pnpm", map[string]string{"pnpm-lock.yaml": "x"}, "", []DepsStep{{Manager: "pnpm", Lockfile: "pnpm-lock.yaml", Argv: []string{"corepack", "pnpm", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"yarn classic", map[string]string{"yarn.lock": "x"}, bin, []DepsStep{{Manager: "yarn", Lockfile: "yarn.lock", Argv: []string{"yarn", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"yarn berry", map[string]string{"yarn.lock": "x", ".yarnrc.yml": "x"}, bin, []DepsStep{{Manager: "yarn", Lockfile: "yarn.lock", Argv: []string{"yarn", "install", "--immutable"}}}},
		{"yarn with no yarn", map[string]string{"yarn.lock": "x"}, "", []DepsStep{{Manager: "yarn", Lockfile: "yarn.lock", Argv: []string{"corepack", "yarn", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"bun", map[string]string{"bun.lock": "x"}, bin, []DepsStep{{Manager: "bun", Lockfile: "bun.lock", Argv: []string{"bun", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"bun binary lock", map[string]string{"bun.lockb": "x"}, bin, []DepsStep{{Manager: "bun", Lockfile: "bun.lockb", Argv: []string{"bun", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"uv", map[string]string{"uv.lock": "x"}, bin, []DepsStep{{Manager: "uv", Lockfile: "uv.lock", Argv: []string{"uv", "sync", "--locked"}, Output: ".venv"}}},
		{"bundler", map[string]string{"Gemfile.lock": "x"}, bin, []DepsStep{{Manager: "bundler", Lockfile: "Gemfile.lock", Argv: []string{"bundle", "install"}, Env: []string{"BUNDLE_FROZEN=true"}}}},
		{"packageManager wins", map[string]string{"package-lock.json": "{}", "pnpm-lock.yaml": "x", "package.json": `{"packageManager":"pnpm@9.1.0"}`}, bin,
			[]DepsStep{{Manager: "pnpm", Lockfile: "pnpm-lock.yaml", Argv: []string{"pnpm", "install", "--frozen-lockfile"}, Output: "node_modules"}}},
		{"packageManager with no lockfile", map[string]string{"package-lock.json": "{}", "package.json": `{"packageManager":"pnpm@9.1.0"}`}, bin,
			[]DepsStep{{Manager: "npm", Lockfile: "package-lock.json", Argv: []string{"npm", "ci"}, Output: "node_modules"}}},
		{"two JS locks give one step", map[string]string{"package-lock.json": "{}", "yarn.lock": "x"}, bin,
			[]DepsStep{{Manager: "npm", Lockfile: "package-lock.json", Argv: []string{"npm", "ci"}, Output: "node_modules"}}},
		{"JS, uv and bundler", map[string]string{"package-lock.json": "{}", "uv.lock": "x", "Gemfile.lock": "x"}, bin,
			[]DepsStep{{Manager: "npm"}, {Manager: "uv"}, {Manager: "bundler"}}},
		{"go.sum only", map[string]string{"go.sum": "x", "go.mod": "module x"}, bin, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, b := range c.files {
				write(t, dir, n, b)
			}
			got := detectDeps(dir, "web", "o/r", c.path)
			if len(got) != len(c.want) {
				t.Fatalf("%+v", got)
			}
			for i, w := range c.want {
				g := got[i]
				if g.Manager != w.Manager || g.Dir != dir || g.Rel != "web" || g.Repo != "o/r" {
					t.Fatalf("%d: %+v", i, g)
				}
				if w.Argv == nil {
					continue
				}
				if g.Lockfile != w.Lockfile || !slices.Equal(g.Argv, w.Argv) || !slices.Equal(g.Env, w.Env) || g.Output != w.Output {
					t.Fatalf("%d: %+v", i, g)
				}
			}
		})
	}
}

func TestDepsHashChangesWithTheLockAndThePins(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package-lock.json", "one")
	s := DepsStep{Dir: dir, Lockfile: "package-lock.json", Manager: "npm", Argv: []string{"npm", "ci"}}
	pins := []checks.VerifyToolchain{{Name: "node", Version: "22.19.0", Source: "mise"}}
	base, err := depsHash(s, pins)
	if err != nil || base == "" {
		t.Fatalf("%q %v", base, err)
	}
	if again, _ := depsHash(s, pins); again != base {
		t.Fatal("the hash is not stable")
	}
	other := s
	other.Argv = []string{"npm", "install"}
	otherPins := []checks.VerifyToolchain{{Name: "node", Version: "20.1.0", Source: "mise"}}
	write(t, dir, "package-lock.json", "two")
	changed, _ := depsHash(s, pins)
	for name, h := range map[string]string{"lock": changed, "argv": mustHash(t, other, pins), "pins": mustHash(t, s, otherPins)} {
		if h == base {
			t.Fatalf("%s: the hash did not change", name)
		}
	}
	if _, err := depsHash(DepsStep{Dir: dir, Lockfile: "missing.lock"}, nil); err == nil {
		t.Fatal("a missing lockfile gave no error")
	}
}

func mustHash(t *testing.T, s DepsStep, pins []checks.VerifyToolchain) string {
	t.Helper()
	h, err := depsHash(s, pins)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// depsRunner runs no process. npm makes node_modules; the prepare command and the test command only record the call.
type depsRunner struct {
	mu       sync.Mutex
	specs    []proc.Spec
	npmExit  int
	npmOut   string
	hang     bool // npm runs until its limit
	prepExit int
	prepOut  string
}

func (r *depsRunner) Run(ctx context.Context, s proc.Spec) proc.Result {
	r.mu.Lock()
	r.specs = append(r.specs, s)
	npmExit, npmOut, hang, prepExit, prepOut := r.npmExit, r.npmOut, r.hang, r.prepExit, r.prepOut
	r.mu.Unlock()
	switch {
	case s.Argv[0] == "npm":
		if hang {
			select {
			case <-time.After(s.Timeout):
				return proc.Result{Exit: 137, TimedOut: true}
			case <-ctx.Done():
				return proc.Result{Exit: 143, Cancelled: true}
			}
		}
		fmt.Fprintln(s.Out, "fake npm", strings.Join(s.Argv[1:], " "))
		fmt.Fprint(s.Out, npmOut)
		if npmExit == 0 {
			_ = os.MkdirAll(filepath.Join(s.Dir, "node_modules"), 0o755)
		}
		return proc.Result{Exit: npmExit}
	case s.Argv[0] == "sh" && len(s.Argv) == 3 && s.Argv[2] != "true":
		fmt.Fprintln(s.Out, "fake prepare", s.Argv[2])
		fmt.Fprint(s.Out, prepOut)
		return proc.Result{Exit: prepExit}
	}
	return proc.Result{}
}

// calls gives the specs whose first word is name, or the prepare commands for name "prepare".
func (r *depsRunner) calls(name string) []proc.Spec {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []proc.Spec
	for _, s := range r.specs {
		if name == "prepare" && s.Argv[0] == "sh" && len(s.Argv) == 3 && s.Argv[2] != "true" || s.Argv[0] == name {
			out = append(out, s)
		}
	}
	return out
}

func depsRig(t *testing.T) (*targetRig, *depsRunner) {
	t.Helper()
	runner := &depsRunner{}
	r := newTargetRigWith(t, runner)
	write(t, r.src, ".gitignore", "out/\n.build/\nnode_modules/\n")
	r.commitFile(t, "package-lock.json", "lock one")
	return r, runner
}

// commitFile commits a file in the source repo. The next post sends the new head.
func (r *targetRig) commitFile(t *testing.T, name, body string) {
	t.Helper()
	write(t, r.src, name, body)
	git(t, r.src, "add", "-A")
	git(t, r.src, "commit", "-q", "-m", "change "+name)
	r.head = git(t, r.src, "rev-parse", "HEAD")
}

// runWith asks the target for a run and waits for its end. mod changes the request.
func (r *targetRig) runWith(t *testing.T, id string, mod func(*checks.VerifyRemote)) checks.VerifyRun {
	t.Helper()
	r.pushHead(t)
	rem := checks.VerifyRemote{Run: checks.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()}, Argv: []string{"sh", "-c", "true"}, Head: r.head}
	if mod != nil {
		mod(&rem)
	}
	if code, text := r.postRemote(t, rem); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	return r.finish(t, id)
}

func (r *targetRig) logOf(t *testing.T, id string) string {
	t.Helper()
	lg, err := r.n.b.ReadLog(context.Background(), id, 0, 0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return lg.Data
}

func TestRemoteInstallsDepsOnce(t *testing.T) {
	r, runner := depsRig(t)
	if run := r.runWith(t, "vr_d1", nil); run.State != checks.VerifyPassed {
		t.Fatalf("%+v", run)
	}
	if run := r.runWith(t, "vr_d2", nil); run.State != checks.VerifyPassed {
		t.Fatalf("%+v", run)
	}
	if n := len(runner.calls("npm")); n != 1 {
		t.Fatalf("%d installs", n)
	}
	if got := r.logOf(t, "vr_d2"); !strings.Contains(got, "oversire: package-lock.json in o/r has not changed. No install.") {
		t.Fatalf("log %q", got)
	}
	if got := r.logOf(t, "vr_d1"); !strings.Contains(got, "oversire: npm ci in o/r\nfake npm ci\n") {
		t.Fatalf("log %q", got)
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if !slices.Equal(r.n.rows.deps, []string{"npm o/r/"}) {
		t.Fatalf("rows %v", r.n.rows.deps)
	}
}

func TestRemoteInstallsAgainWhenTheLockChanges(t *testing.T) {
	r, runner := depsRig(t)
	r.runWith(t, "vr_c1", nil)
	r.commitFile(t, "package-lock.json", "lock two")
	r.runWith(t, "vr_c2", nil)
	if n := len(runner.calls("npm")); n != 2 {
		t.Fatalf("%d installs", n)
	}
	if got := r.logOf(t, "vr_c2"); strings.Contains(got, "has not changed") {
		t.Fatalf("log %q", got)
	}
}

func TestRemoteInstallsAgainWhenTheOutputIsGone(t *testing.T) {
	r, runner := depsRig(t)
	r.runWith(t, "vr_o1", nil)
	if err := os.RemoveAll(filepath.Join(r.slots(), "1", "node_modules")); err != nil {
		t.Fatal(err)
	}
	r.runWith(t, "vr_o2", nil)
	if n := len(runner.calls("npm")); n != 2 {
		t.Fatalf("%d installs", n)
	}
}

func TestRemoteDepsOfALinkComeFirst(t *testing.T) {
	r, runner := depsRig(t)
	link := func(name string, n int) checks.VerifyRemoteLink {
		src := repo(t)
		write(t, src, "package-lock.json", name)
		git(t, src, "add", "-A")
		git(t, src, "commit", "-q", "-m", "link")
		head := git(t, src, "rev-parse", "HEAD")
		if err := rawPush(t, src, r.n.srv.URL+"/v1/verify/git/o/"+name+".git", "tok-mba", head+":"+linkRef(testKey, n)); err != nil {
			t.Fatal(err)
		}
		return checks.VerifyRemoteLink{Repo: "o/" + name, Path: name, Head: head}
	}
	// The request lists b first, so the installs sort the links by path.
	links := []checks.VerifyRemoteLink{link("b", 1), link("a", 2)}
	r.runWith(t, "vr_l1", func(rem *checks.VerifyRemote) { rem.Path, rem.Links = "r", links })
	got := runner.calls("npm")
	if len(got) != 3 {
		t.Fatalf("%d installs", len(got))
	}
	for i, want := range []string{"/a", "/b", "/r"} {
		if !strings.HasSuffix(filepath.ToSlash(got[i].Dir), want) {
			t.Fatalf("install %d in %s", i, got[i].Dir)
		}
	}
}

func TestRemoteDepsUseThePinnedEnv(t *testing.T) {
	r, runner := depsRig(t)
	r.n.b.keyer.tools = (&fakeTools{mise: &fakeMise{
		installed: []MiseTool{{Name: "node", Version: "22.19.0"}},
		bins:      map[string][]string{"node@22.19.0": {"/mise/node/22.19.0/bin"}},
	}}).toolchains()
	r.runWith(t, "vr_p1", func(rem *checks.VerifyRemote) { rem.Run.Toolchains = []checks.VerifyToolchain{nodePin} })
	npm := runner.calls("npm")
	if len(npm) != 1 {
		t.Fatalf("%d installs", len(npm))
	}
	if p := proc.EnvValue(npm[0].Env, "PATH"); !strings.HasPrefix(p, "/mise/node/22.19.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
	if proc.EnvValue(npm[0].Env, "CI") != "1" || !npm[0].Background || npm[0].Timeout != depsTimeout {
		t.Fatalf("%+v", npm[0])
	}
}

func TestRemoteDepsOutputIsInTheRunLog(t *testing.T) {
	r, runner := depsRig(t)
	runner.npmOut = "added 120 packages\n"
	r.runWith(t, "vr_ol", func(rem *checks.VerifyRemote) { rem.Argv = []string{"sh", "-c", "true"} })
	if got := r.logOf(t, "vr_ol"); !strings.Contains(got, "fake npm ci\nadded 120 packages\n") {
		t.Fatalf("log %q", got)
	}
}

func TestLocalRunInstallsNoDeps(t *testing.T) {
	r, runner := depsRig(t)
	a := r.n.request(t, r.src, true, "sh", "-c", "true")
	if got, err := waitEnd(context.Background(), r.n.b, a.Run.ID, 30*time.Second); err != nil || got.State != checks.VerifyPassed {
		t.Fatalf("%v %+v", err, got)
	}
	if len(runner.calls("npm")) != 0 || len(runner.specs) != 1 {
		t.Fatalf("%+v", runner.specs)
	}
}

func TestRemoteDepsFailureHandsBack(t *testing.T) {
	runner := &depsRunner{npmExit: 1, npmOut: "npm ERR! lock file out of date\n"}
	home, member, src := handBackRig(t, runner)
	write(t, src, "package-lock.json", "lock")
	git(t, src, "add", "-A")
	git(t, src, "commit", "-q", "-m", "lock")
	a := member.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	r := waitRun(t, member, a.Run.ID)
	want := "Ran here. mbp could not run it: npm ci in o/r exited with 1: npm ERR! lock file out of date"
	if r.State != checks.VerifyPassed || r.Machine != "mba" || r.Reason != want {
		t.Fatalf("%+v", r)
	}
	if f := backFault(t, member, "mbp", "o/r"); f != checks.EnvFaultDeps {
		t.Fatalf("fault %q", f)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 0 || len(home.rows.deps) != 0 {
		t.Fatalf("rows %+v %v", home.rows.runs, home.rows.deps)
	}
}

func TestRemoteDepsTimeout(t *testing.T) {
	runner := &depsRunner{hang: true}
	home, member, src := handBackRig(t, runner)
	home.target.DepsTimeout = 50 * time.Millisecond
	write(t, src, "package-lock.json", "lock")
	git(t, src, "add", "-A")
	git(t, src, "commit", "-q", "-m", "lock")
	a := member.request(t, src, true, "sh", "-c", "true")
	r := waitRun(t, member, a.Run.ID)
	if r.State != checks.VerifyPassed || r.Machine != "mba" || !strings.Contains(r.Reason, "npm ci in o/r passed the limit of 50ms.") {
		t.Fatalf("%+v", r)
	}
}

func TestRemoteRunsThePrepareCommandOnce(t *testing.T) {
	r, runner := depsRig(t)
	prep := func(rem *checks.VerifyRemote) { rem.Prepare = "make generate" }
	r.runWith(t, "vr_r1", prep)
	r.runWith(t, "vr_r2", prep)
	got := runner.calls("prepare")
	if len(got) != 1 {
		t.Fatalf("%d prepare runs", len(got))
	}
	if !strings.HasSuffix(filepath.ToSlash(got[0].Dir), "/slots/o/r/1") || proc.EnvValue(got[0].Env, "CI") != "1" || got[0].Argv[2] != "make generate" {
		t.Fatalf("%+v", got[0])
	}
	if l := r.logOf(t, "vr_r1"); !strings.Contains(l, "oversire: make generate in o/r\nfake prepare make generate\n") {
		t.Fatalf("log %q", l)
	}
	if l := r.logOf(t, "vr_r2"); !strings.Contains(l, "oversire: the prepare command in o/r has not changed. Not run.") {
		t.Fatalf("log %q", l)
	}
	// A fresh request, a new command and a new lockfile run it again.
	r.runWith(t, "vr_r3", func(rem *checks.VerifyRemote) { prep(rem); rem.Fresh = true })
	r.runWith(t, "vr_r4", func(rem *checks.VerifyRemote) { rem.Prepare = "make generate all" })
	r.commitFile(t, "package-lock.json", "lock two")
	r.runWith(t, "vr_r5", func(rem *checks.VerifyRemote) { rem.Prepare = "make generate all" })
	if n := len(runner.calls("prepare")); n != 4 {
		t.Fatalf("%d prepare runs", n)
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if n := strings.Count(strings.Join(r.n.rows.deps, ","), "prepare"); n != 4 {
		t.Fatalf("rows %v", r.n.rows.deps)
	}
}

func TestRemotePrepareCommandFailureHandsBack(t *testing.T) {
	runner := &depsRunner{prepExit: 2, prepOut: "make: *** no rule\n"}
	home, member, src := handBackRig(t, runner)
	member.b.o.Prepare = func(_ context.Context, repo string) (string, error) {
		if repo != "o/r" {
			return "", errors.New("no settings")
		}
		return " make generate ", nil
	}
	write(t, src, "a.txt", "dirty\n")
	a := member.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	r := waitRun(t, member, a.Run.ID)
	want := "Ran here. mbp could not run it: make generate in o/r exited with 2: make: *** no rule"
	if r.State != checks.VerifyPassed || r.Machine != "mba" || r.Reason != want {
		t.Fatalf("%+v", r)
	}
	if f := backFault(t, member, "mbp", "o/r"); f != checks.EnvFaultDeps {
		t.Fatalf("fault %q", f)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 0 {
		t.Fatalf("rows %+v", home.rows.runs)
	}
}

func TestTargetPruneDropsOldDepsMarkers(t *testing.T) {
	r, _ := depsRig(t)
	r.runWith(t, "vr_m1", nil)
	tg := r.n.target
	gone := filepath.Join(r.n.dir, "target", "slots", "o", "r", "9")
	step := DepsStep{Dir: gone, Manager: "npm"}
	tg.writeMarker(step, "h")
	if _, ok := tg.readMarker(step); !ok {
		t.Fatal("no marker")
	}
	files, _ := os.ReadDir(filepath.Join(r.n.dir, "target", "deps"))
	if len(files) != 2 {
		t.Fatalf("%d markers", len(files))
	}
	if err := tg.Prune(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := tg.readMarker(step); ok {
		t.Fatal("the marker of a folder that is gone stays")
	}
	if files, _ = os.ReadDir(filepath.Join(r.n.dir, "target", "deps")); len(files) != 1 {
		t.Fatalf("%d markers", len(files))
	}
}
