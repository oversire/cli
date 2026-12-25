//go:build !windows

package verify

import (
	"archive/tar"
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

const testKey = "abababababababababababababababababababababababababababababababab"

// recGit records the calls of a requester and runs real git.
type recGit struct {
	mu    sync.Mutex
	calls [][]string
	envs  [][]string
}

func (g *recGit) Run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	g.mu.Lock()
	g.calls, g.envs = append(g.calls, args), append(g.envs, env)
	g.mu.Unlock()
	return NewGit().Run(ctx, dir, env, args...)
}

// targetRig is a target daemon that takes runs, and a source repo.
type targetRig struct {
	n    *node
	src  string
	head string
}

func newTargetRig(t *testing.T) *targetRig { return newTargetRigWith(t, Exec{}) }

// newTargetRigWith is newTargetRig with another runner. The toolchains of the target are nil: set n.b.keyer.tools to read pins.
func newTargetRigWith(t *testing.T, runner Runner) *targetRig {
	t.Helper()
	srv := newLateServer(t)
	n := newNode(t, "mbt", srv, &fakeGroup{self: "mbt", home: "mbt"}, runner, NewGit(), nil)
	n.take.Store(true)
	src := repo(t)
	write(t, src, "b.txt", "bee\n")
	write(t, src, ".gitignore", "out/\n.build/\n")
	git(t, src, "add", "-A")
	git(t, src, "commit", "-q", "-m", "second")
	return &targetRig{n: n, src: src, head: git(t, src, "rev-parse", "HEAD")}
}

func (r *targetRig) url() string { return r.n.srv.URL + "/v1/verify/git/o/r.git" }

// rawPush runs git push as a requester does: the token is in the env.
func rawPush(t *testing.T, src, url, token, refspec string) error {
	t.Helper()
	cmd := exec.Command(pushGit, "-C", src, "push", "--no-verify", "--force", url, refspec)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer "+token)
	if out, err := cmd.CombinedOutput(); err != nil {
		return &pushError{err, string(out)}
	}
	return nil
}

type pushError struct {
	err error
	out string
}

func (e *pushError) Error() string { return e.err.Error() + ": " + e.out }

func (r *targetRig) bare() string { return filepath.Join(r.n.dir, "target", "repos", "o", "r.git") }

func mkTar(t *testing.T, files map[string]string, deleted ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name, body string) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	for n, b := range files {
		add(n, b)
	}
	add(deletedList, strings.Join(deleted, "\n"))
	tw.Close()
	return buf.Bytes()
}

// send pushes the commit and asks the target for a run. It gives the status of the run request.
func (r *targetRig) send(t *testing.T, id string, files bool, argv ...string) int {
	t.Helper()
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey); err != nil {
		t.Fatal(err)
	}
	if len(argv) == 0 {
		argv = []string{"sh", "-c", "true"}
	}
	rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()}, Argv: argv, Head: r.head, Files: files}
	return call(t, "POST", r.n.srv.URL+"/v1/verify/remote", "tok-mba", rem, nil)
}

func (r *targetRig) sendFiles(t *testing.T, id string, body []byte) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", r.n.srv.URL+"/v1/verify/remote/"+id+"/files", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mba")
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// finish waits for the run and for its slot.
func (r *targetRig) finish(t *testing.T, id string) wire.VerifyRun {
	t.Helper()
	run, err := waitEnd(context.Background(), r.n.b, id, 30*time.Second)
	if err != nil || !run.State.Done() {
		t.Fatalf("%v %+v", err, run)
	}
	r.idle(t)
	return run
}

// idle waits until no slot is in use.
func (r *targetRig) idle(t *testing.T) {
	t.Helper()
	for range 2000 {
		r.n.target.mu.Lock()
		busy := len(r.n.target.inUse)
		r.n.target.mu.Unlock()
		if busy == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the slot stayed in use")
}

// handedBack waits for a run that the target gave back for a failed prepare.
func (r *targetRig) handedBack(t *testing.T, id string) wire.VerifyRun {
	t.Helper()
	run, err := waitEnd(context.Background(), r.n.b, id, 30*time.Second)
	if err != nil || run.State != wire.VerifyQueued || run.EnvFault != wire.EnvFaultPrepare || run.Reason == "" {
		t.Fatalf("%v %+v", err, run)
	}
	r.idle(t)
	return run
}

func TestPushToHiddenRef(t *testing.T) {
	r := newTargetRig(t)
	rec := &recGit{}
	rs := newLateServer(t)
	rn := newNode(t, "mba", rs, &fakeGroup{self: "mba", home: "mbt", homeBase: r.n.srv.URL, homeToken: "tok-mba"}, newFakeRunner(), rec, nil)
	in := Input{Root: r.src, Repo: "o/r", Head: r.head}
	if _, _, err := rn.b.push(context.Background(), in, r.n.srv.URL, "tok-mba", testKey); err != nil {
		t.Fatal(err)
	}
	if got := git(t, r.bare(), "rev-parse", hiddenPrefix+testKey); got != r.head {
		t.Fatalf("%s != %s", got, r.head)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	last := len(rec.calls) - 1
	if last < 0 || rec.calls[last][0] != "push" {
		t.Fatalf("%v", rec.calls)
	}
	for _, a := range rec.calls[last] {
		if strings.Contains(a, "tok-mba") || strings.Contains(a, "Bearer") {
			t.Fatalf("the token is in argv: %v", rec.calls[last])
		}
	}
	if !strings.Contains(strings.Join(rec.envs[last], "\n"), "GIT_CONFIG_VALUE_0=Authorization: Bearer tok-mba") {
		t.Fatalf("%v", rec.envs[last])
	}
}

func TestPushOfARepoWithNoOrigin(t *testing.T) {
	r := newTargetRig(t)
	rs := newLateServer(t)
	rn := newNode(t, "mba", rs, &fakeGroup{self: "mba", home: "mbt", homeBase: r.n.srv.URL, homeToken: "tok-mba"}, newFakeRunner(), &recGit{}, nil)
	if _, _, err := rn.b.push(context.Background(), Input{Root: r.src, Repo: "r", Head: r.head}, r.n.srv.URL, "tok-mba", testKey); err != nil {
		t.Fatal(err)
	}
	if got := git(t, filepath.Join(r.n.dir, "target", "repos", "_", "r.git"), "rev-parse", hiddenPrefix+testKey); got != r.head {
		t.Fatalf("%s != %s", got, r.head)
	}
}

func TestUpdateHookRefusesOtherRefs(t *testing.T) {
	r := newTargetRig(t)
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":refs/heads/main"); err == nil {
		t.Fatal("the push to refs/heads/main worked")
	}
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey); err != nil {
		t.Fatal(err)
	}
}

func TestGitRouteIsForDaemonsWhenTakeRemoteIsOn(t *testing.T) {
	r := newTargetRig(t)
	if code := call(t, "GET", r.url()+"/info/refs?service=git-receive-pack", "app", nil, nil); code != 403 {
		t.Fatalf("app: %d", code)
	}
	r.n.take.Store(false)
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey); err == nil {
		t.Fatal("the push worked with take remote off")
	}
	if code := call(t, "GET", r.n.srv.URL+"/v1/verify/git/o/..%2fx.git/info/refs", "tok-mba", nil, nil); code != 400 && code != 404 && code != 403 {
		t.Fatalf("path: %d", code)
	}
}

func TestFilesTarAppliesChangesAndDeletes(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_files", true); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	body := mkTar(t, map[string]string{"a.txt": "edited\n", "c.txt": "new\n"}, "b.txt")
	if code := r.sendFiles(t, "vr_files", body); code != http.StatusNoContent {
		t.Fatalf("%d", code)
	}
	run := r.finish(t, "vr_files")
	if run.State != wire.VerifyPassed || run.Machine != "mbt" || run.Requester != "mba" || run.Dir == "" {
		t.Fatalf("%+v", run)
	}
	for name, want := range map[string]string{"a.txt": "edited\n", "c.txt": "new\n"} {
		if b, err := os.ReadFile(filepath.Join(run.Dir, name)); err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Dir, "b.txt")); !os.IsNotExist(err) {
		t.Fatalf("b.txt stayed: %v", err)
	}
}

func TestFilesTarRefusesBadPaths(t *testing.T) {
	r := newTargetRig(t)
	for i, name := range []string{"../x", "/etc/x", "sub/../../x", ".git/hooks/pre-commit"} {
		id := "vr_bad" + string(rune('a'+i))
		if code := r.send(t, id, true); code != http.StatusAccepted {
			t.Fatalf("%s: %d", name, code)
		}
		if code := r.sendFiles(t, id, mkTar(t, map[string]string{name: "x"})); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, code)
		}
		r.handedBack(t, id)
	}
	if err := applyTarBytes(t, map[string]string{"link/x": "x"}); err == nil {
		t.Fatal("a file went through a link")
	}
}

// applyTarBytes applies a tar to a folder with a link that points outside.
func applyTarBytes(t *testing.T, files map[string]string) error {
	t.Helper()
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "f.tar")
	os.WriteFile(f, mkTar(t, files), 0o600)
	_, err := applyTar(f, root)
	if _, serr := os.Stat(filepath.Join(outside, "x")); serr == nil {
		t.Fatal("the file went outside")
	}
	return err
}

func TestSlotKeepsIgnoredFolders(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_s1", false); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	first := r.finish(t, "vr_s1")
	write(t, first.Dir, ".build/cache", "warm")
	write(t, first.Dir, "junk.txt", "junk")
	if code := r.send(t, "vr_s2", false); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	second := r.finish(t, "vr_s2")
	if second.Dir != first.Dir {
		t.Fatalf("%s != %s", second.Dir, first.Dir)
	}
	if _, err := os.Stat(filepath.Join(second.Dir, ".build", "cache")); err != nil {
		t.Fatalf("the ignored folder went: %v", err)
	}
	if _, err := os.Stat(filepath.Join(second.Dir, "junk.txt")); !os.IsNotExist(err) {
		t.Fatalf("the untracked file stayed: %v", err)
	}
	if w := r.n.target.Warm(); len(w) != 1 || w[0] != "o/r" {
		t.Fatalf("%v", w)
	}
}

func TestDropAppBundles(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, root, "OverSire.app/Contents/MacOS/oversire", "bin")
	write(t, root, "a/B.app/Contents", "bin")
	write(t, root, "a/b/C.app/Contents", "bin")
	write(t, root, ".build/D.app/Contents", "bin")
	write(t, root, ".build/x", "warm")
	write(t, root, "note.app", "a file, not a bundle")
	write(t, outside, "Keep.app/Contents", "bin")
	if err := os.Symlink(outside, filepath.Join(root, "Link.app")); err != nil {
		t.Fatal(err)
	}
	removed, err := dropAppBundles(root)
	if err != nil || !slices.Equal(removed, []string{"OverSire.app", "a/B.app", "a/b/C.app"}) {
		t.Fatalf("%v %v", removed, err)
	}
	for _, p := range []string{"OverSire.app", "a/B.app", "a/b/C.app"} {
		if _, err := os.Lstat(filepath.Join(root, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	// An ignored build folder, a link, a file and the target of the link stay.
	for _, p := range []string{".build/D.app/Contents", "Link.app", "note.app", ".build/x"} {
		if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(outside, "Keep.app", "Contents")); err != nil {
		t.Errorf("the target of the link went: %v", err)
	}
	// A missing root is no error: the fail path of a run can come before the slot folder exists.
	if removed, err := dropAppBundles(filepath.Join(root, "none")); err != nil || removed != nil {
		t.Fatalf("%v %v", removed, err)
	}
}

func TestRunEndDropsAppBundlesInSlot(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_app", false, "sh", "-c", "mkdir -p OverSire.app/Contents/MacOS sub/Tool.app .build/warm"); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	// finish waits until the slot is free, and the cleanup runs before that.
	run := r.finish(t, "vr_app")
	if run.State != wire.VerifyPassed {
		t.Fatalf("%+v", run)
	}
	for _, p := range []string{"OverSire.app", "sub/Tool.app"} {
		if _, err := os.Stat(filepath.Join(run.Dir, filepath.FromSlash(p))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Dir, ".build", "warm")); err != nil {
		t.Errorf("the ignored folder went: %v", err)
	}
	if w := r.n.target.Warm(); !slices.Equal(w, []string{"o/r"}) {
		t.Fatalf("%v", w)
	}
}

func TestRemoteRefusesWhenTakeRemoteOff(t *testing.T) {
	r := newTargetRig(t)
	r.n.take.Store(false)
	rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: "vr_off", Key: testKey, Repo: "o/r"}, Argv: []string{"true"}, Head: r.head}
	var e struct{ Error string }
	_ = e
	if code := call(t, "POST", r.n.srv.URL+"/v1/verify/remote", "tok-mba", rem, nil); code != http.StatusConflict {
		t.Fatalf("%d", code)
	}
	if code := call(t, "POST", r.n.srv.URL+"/v1/verify/remote", "app", rem, nil); code != http.StatusForbidden {
		t.Fatalf("app: %d", code)
	}
}

func TestRemoteRefusals(t *testing.T) {
	r := newTargetRig(t)
	post := func(rem wire.VerifyRemote) int {
		return call(t, "POST", r.n.srv.URL+"/v1/verify/remote", "tok-mba", rem, nil)
	}
	base := wire.VerifyRemote{Run: wire.VerifyRun{ID: "vr_x", Key: testKey, Repo: "o/r"}, Argv: []string{"true"}, Head: r.head}
	if code := post(base); code != http.StatusConflict {
		t.Fatalf("no ref: %d", code)
	}
	bad := base
	bad.Run.ID = "../x"
	if code := post(bad); code != http.StatusBadRequest {
		t.Fatalf("bad id: %d", code)
	}
	tc := base
	tc.Run.Toolchains = []wire.VerifyToolchain{{Name: "go", Version: "9.9"}}
	if code := post(tc); code != http.StatusConflict {
		t.Fatalf("toolchain: %d", code)
	}
	body, _ := json.Marshal(tc)
	req, _ := http.NewRequest("POST", r.n.srv.URL+"/v1/verify/remote", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mba")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(text), "The toolchain differs: go 9.9.") {
		t.Fatalf("toolchain text: %s", text)
	}
	env := base
	env.Env = map[string]string{"SECRET": "x"}
	if code := post(env); code != http.StatusConflict {
		t.Fatalf("env: %d", code)
	}
}

func TestTargetPruneDropsOldRefs(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_p1", false); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	r.finish(t, "vr_p1")
	ref := hiddenPrefix + testKey
	has := func() bool {
		return exec.Command("git", "-C", r.bare(), "rev-parse", "--verify", "-q", ref).Run() == nil
	}
	now := time.Now()
	if err := r.n.target.Prune(context.Background(), now.Add(refKeep-time.Hour)); err != nil || !has() {
		t.Fatalf("%v %v", err, has())
	}
	if err := r.n.target.Prune(context.Background(), now.Add(refKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatal("the old ref stayed")
	}
	if len(r.n.target.Warm()) != 1 {
		t.Fatal("the slot went too early")
	}
	if err := r.n.target.Prune(context.Background(), now.Add(slotKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w := r.n.target.Warm(); len(w) != 0 {
		t.Fatalf("%v", w)
	}
}

// writeSlotBundle puts an old build of the app into a slot folder.
func writeSlotBundle(t *testing.T, dir string) {
	t.Helper()
	write(t, dir, "OverSire.app/Contents/Info.plist", "<plist/>\n")
}

func TestTargetPruneDropsAppBundlesOfIdleSlots(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_papp", false); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	run := r.finish(t, "vr_papp")
	writeSlotBundle(t, run.Dir)
	if err := r.n.target.Prune(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run.Dir, "OverSire.app")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the bundle stayed: %v", err)
	}
	if _, err := os.Stat(run.Dir); err != nil {
		t.Errorf("the slot folder went: %v", err)
	}
	if w := r.n.target.Warm(); !slices.Equal(w, []string{"o/r"}) {
		t.Fatalf("%v", w)
	}
}

func TestTargetPruneKeepsAppBundlesOfABusySlot(t *testing.T) {
	r := newTargetRig(t)
	if code := r.send(t, "vr_bapp", false); code != http.StatusAccepted {
		t.Fatalf("%d", code)
	}
	run := r.finish(t, "vr_bapp")
	writeSlotBundle(t, run.Dir)
	// From here, no finish and no idle: both wait until no slot is in use.
	r.n.target.mu.Lock()
	r.n.target.inUse[run.Dir] = true
	r.n.target.mu.Unlock()
	defer func() {
		r.n.target.mu.Lock()
		delete(r.n.target.inUse, run.Dir)
		r.n.target.mu.Unlock()
	}()
	if err := r.n.target.Prune(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run.Dir, "OverSire.app")); err != nil {
		t.Errorf("the bundle of a slot in use went: %v", err)
	}
}

// pushGit is the git that rawPush runs.
var pushGit = "git"

// useChunkingGit swaps git 2.44.0, which sends an empty chunked body for a large push, for the system git.
func useChunkingGit(t *testing.T) {
	t.Helper()
	if out, _ := exec.Command("git", "--version").Output(); !strings.Contains(string(out), "2.44.0") {
		return
	}
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		t.Skip("this git version cannot push a chunked body")
	}
	pushGit = "/usr/bin/git"
	t.Cleanup(func() { pushGit = "git" })
}

func TestGitRouteTakesAChunkedPush(t *testing.T) {
	useChunkingGit(t)
	r := newTargetRig(t)
	data := make([]byte, 3<<20)
	if _, err := crand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.src, "big.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, r.src, "add", "-A")
	git(t, r.src, "commit", "-q", "-m", "big")
	head := git(t, r.src, "rev-parse", "HEAD")
	if err := rawPush(t, r.src, r.url(), "tok-mba", head+":"+hiddenPrefix+testKey); err != nil {
		t.Fatal(err)
	}
	if got := git(t, r.bare(), "rev-parse", hiddenPrefix+testKey); got != head {
		t.Fatalf("%s != %s", got, head)
	}
	left, _ := os.ReadDir(filepath.Join(r.n.dir, "target", "uploads"))
	if len(left) != 0 {
		t.Fatalf("temp files stay: %v", left)
	}
}

// The push of the broker sends a large pack with a Content-Length, with any git on the PATH.
func TestPushSendsALargePack(t *testing.T) {
	r := newTargetRig(t)
	data := make([]byte, 3<<20)
	if _, err := crand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.src, "big.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, r.src, "add", "-A")
	git(t, r.src, "commit", "-q", "-m", "big")
	head := git(t, r.src, "rev-parse", "HEAD")
	rn := newNode(t, "mba", newLateServer(t), &fakeGroup{self: "mba", home: "mbt", homeBase: r.n.srv.URL, homeToken: "tok-mba"}, newFakeRunner(), &recGit{}, nil)
	if _, _, err := rn.b.push(context.Background(), Input{Root: r.src, Repo: "o/r", Head: head}, r.n.srv.URL, "tok-mba", testKey); err != nil {
		t.Fatal(err)
	}
	if got := git(t, r.bare(), "rev-parse", hiddenPrefix+testKey); got != head {
		t.Fatalf("%s != %s", got, head)
	}
}

func TestGitRouteRefusesAChunkedBodyOverTheLimit(t *testing.T) {
	r := newTargetRig(t)
	r.n.target.maxGitBody = 1 << 10
	req, _ := http.NewRequest("POST", r.url()+"/git-receive-pack", io.MultiReader(bytes.NewReader(make([]byte, 2<<10))))
	req.Header.Set("Authorization", "Bearer tok-mba")
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.ContentLength = -1
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(text), "The push is over 1024 bytes.") {
		t.Fatalf("%d %s", resp.StatusCode, text)
	}
	left, _ := os.ReadDir(filepath.Join(r.n.dir, "target", "uploads"))
	if len(left) != 0 {
		t.Fatalf("temp files stay: %v", left)
	}
}

func TestRemoteSetsPinnedEnv(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	f := &fakeTools{mise: &fakeMise{
		installed: []MiseTool{{Name: "node", Version: "22.19.0"}},
		bins:      map[string][]string{"node@22.19.0": {"/mise/node/22.19.0/bin"}},
	}}
	r.n.b.keyer.tools = f.toolchains()
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey); err != nil {
		t.Fatal(err)
	}
	pins := []wire.VerifyToolchain{{Name: "go", Version: "go1.26.5 darwin arm64", Source: "go.mod"}, {Name: "node", Version: "22.19.0", Source: "mise"}}
	post := func(id string, pins []wire.VerifyToolchain) (int, string) {
		rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now(), Toolchains: pins},
			Argv: []string{"sh", "-c", "true"}, Head: r.head}
		body, _ := json.Marshal(rem)
		req, _ := http.NewRequest("POST", r.n.srv.URL+"/v1/verify/remote", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok-mba")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text)
	}
	if code, text := post("vr_pinned", pins); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_pinned")
	runner.mu.Lock()
	env := runner.specs[0].Env
	runner.mu.Unlock()
	if p := envValue(env, "PATH"); !strings.HasPrefix(p, "/mise/node/22.19.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
	if envValue(env, "GOTOOLCHAIN") != "go1.26.5" {
		t.Fatalf("GOTOOLCHAIN %q", envValue(env, "GOTOOLCHAIN"))
	}
	// The version is listed as installed, but its bin folder is gone and the install fails: the requester runs the command itself.
	f.mise.mu.Lock()
	f.mise.bins, f.mise.installErr = nil, errors.New("exit status 1: mise install node\nmise ERROR no network")
	f.mise.mu.Unlock()
	if code, text := post("vr_gone", pins[1:]); code != http.StatusConflict || !strings.Contains(text, "Cannot install node 22.19.0 with mise: mise ERROR no network") {
		t.Fatalf("%d %s", code, text)
	}
}

var nodePin = wire.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}

// postPins pushes the commit and asks the target for a run with the pins. It gives the status and the body.
func (r *targetRig) postPins(t *testing.T, id string, pins ...wire.VerifyToolchain) (int, string) {
	t.Helper()
	return r.postArgv(t, id, []string{"sh", "-c", "true"}, pins...)
}

// postArgv is postPins with a command.
func (r *targetRig) postArgv(t *testing.T, id string, argv []string, pins ...wire.VerifyToolchain) (int, string) {
	t.Helper()
	rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now(), Toolchains: pins},
		Argv: argv, Head: r.head}
	body, _ := json.Marshal(rem)
	req, _ := http.NewRequest("POST", r.n.srv.URL+"/v1/verify/remote", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mba")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

func (r *targetRig) pushHead(t *testing.T) {
	t.Helper()
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteInstallsMissingPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	f := &fakeTools{mise: &fakeMise{}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postPins(t, "vr_inst", nodePin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_inst")
	if n := f.mise.count("install node@22.19.0"); n != 1 {
		t.Fatalf("installs %d: %v", n, f.mise.calls)
	}
	runner.mu.Lock()
	env := runner.specs[0].Env
	runner.mu.Unlock()
	if p := envValue(env, "PATH"); !strings.HasPrefix(p, "/mise/node/22.19.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if len(r.n.rows.tools) != 1 || r.n.rows.tools[0].machine != "mbt" || r.n.rows.tools[0].tool != nodePin || r.n.rows.tools[0].run.ID != "vr_inst" || r.n.rows.tools[0].run.Requester != "mba" {
		t.Fatalf("rows %+v", r.n.rows.tools)
	}
}

func TestRemoteInstallRefusalsLeaveNoRecord(t *testing.T) {
	r := newTargetRigWith(t, newFakeRunner())
	f := &fakeTools{mise: &fakeMise{installErr: errors.New("exit status 1: mise install node\nmise ERROR no network")}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	code, text := r.postPins(t, "vr_bad", nodePin)
	if code != http.StatusConflict || !strings.Contains(text, "Cannot install node 22.19.0 with mise: mise ERROR no network") {
		t.Fatalf("%d %s", code, text)
	}
	if _, err := r.n.ledger.Get(context.Background(), "vr_bad"); err == nil {
		t.Fatal("the target wrote a record")
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if len(r.n.rows.runs) != 0 || len(r.n.rows.tools) != 0 {
		t.Fatalf("rows %+v %+v", r.n.rows.runs, r.n.rows.tools)
	}
}

func TestRemoteInstallTimeout(t *testing.T) {
	r := newTargetRigWith(t, newFakeRunner())
	f := &fakeTools{mise: &fakeMise{waitCtx: true}}
	r.n.b.keyer.tools = f.toolchains()
	r.n.target.InstallTimeout = 50 * time.Millisecond
	r.pushHead(t)
	code, text := r.postPins(t, "vr_slow", nodePin)
	if code != http.StatusConflict || !strings.Contains(text, "The install of node 22.19.0 passed the limit of 50ms.") {
		t.Fatalf("%d %s", code, text)
	}
	if _, err := r.n.ledger.Get(context.Background(), "vr_slow"); err == nil {
		t.Fatal("the target wrote a record")
	}
}

func TestInstallRunsOnceForTwoRuns(t *testing.T) {
	r := newTargetRigWith(t, newFakeRunner())
	gate, installing := make(chan struct{}), make(chan struct{}, 4)
	f := &fakeTools{mise: &fakeMise{gate: gate, installing: installing}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	codes := make(chan int, 2)
	post := func(id string) {
		code, _ := r.postPins(t, id, nodePin)
		codes <- code
	}
	go post("vr_one")
	<-installing
	go post("vr_two")
	time.Sleep(20 * time.Millisecond) // lets the second call reach the lock; the check holds with no pause too
	close(gate)
	for range 2 {
		if code := <-codes; code != http.StatusAccepted {
			t.Fatalf("code %d", code)
		}
	}
	r.finish(t, "vr_one")
	r.finish(t, "vr_two")
	f.mise.mu.Lock()
	defer f.mise.mu.Unlock()
	if n := strings.Count(strings.Join(f.mise.calls, "\n"), "install node@22.19.0"); n != 1 || f.mise.maxFlight != 1 {
		t.Fatalf("%d installs, %d at the same time: %v", n, f.mise.maxFlight, f.mise.calls)
	}
}

func TestRemoteInstallFailureStaysOnRequester(t *testing.T) {
	home, member := pair(t, Exec{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	write(t, src, "mise.toml", "[tools]\nnode = \"22.19.0\"\n")
	hf := &fakeTools{mise: &fakeMise{installErr: errors.New("exit status 1: mise install node\nmise ERROR no network")}}
	home.b.keyer.tools = hf.toolchains()
	mf := &fakeTools{mise: &fakeMise{current: []MiseTool{nodeTool(src)}, bins: map[string][]string{"node@22.19.0": {"/mise/node/22.19.0/bin"}}}}
	member.b.keyer.tools = mf.toolchains()

	a := member.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	run, err := waitEnd(context.Background(), member.b, a.Run.ID, 30*time.Second)
	if err != nil || run.State != wire.VerifyPassed || run.Machine != "mba" || !strings.HasPrefix(run.Reason, "Ran here. mbp said: Cannot install node 22.19.0 with mise:") {
		t.Fatalf("%v %+v", err, run)
	}
	if n := hf.mise.count("install node@22.19.0"); n != 1 {
		t.Fatalf("installs on the target: %d", n)
	}
	home.b.mu.Lock()
	live := len(home.b.live)
	home.b.mu.Unlock()
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if live != 0 || len(home.rows.runs) != 0 || len(home.rows.tools) != 0 {
		t.Fatalf("the target kept a run: live %d, rows %+v %+v", live, home.rows.runs, home.rows.tools)
	}
}

// pushLink makes a repo with <name>.txt and pushes its head to link ref n of the mirror o/<name>.
func (r *targetRig) pushLink(t *testing.T, name string, n int) wire.VerifyRemoteLink {
	t.Helper()
	src := repo(t)
	write(t, src, name+".txt", name+"\n")
	write(t, src, ".gitignore", "out/\n.build/\n")
	git(t, src, "add", "-A")
	git(t, src, "commit", "-q", "-m", "link")
	head := git(t, src, "rev-parse", "HEAD")
	if err := rawPush(t, src, r.n.srv.URL+"/v1/verify/git/o/"+name+".git", "tok-mba", head+":"+linkRef(testKey, n)); err != nil {
		t.Fatal(err)
	}
	return wire.VerifyRemoteLink{Repo: "o/" + name, Path: name, Head: head}
}

// postLinked pushes the main commit and asks for a run in the slot folder r with the links. It gives the status and the body.
func (r *targetRig) postLinked(t *testing.T, id string, links []wire.VerifyRemoteLink, argv ...string) (int, string) {
	t.Helper()
	r.pushHead(t)
	if len(argv) == 0 {
		argv = []string{"sh", "-c", "true"}
	}
	rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()}, Argv: argv, Head: r.head, Links: links}
	if len(links) > 0 {
		rem.Path = "r"
	}
	return r.postRemote(t, rem)
}

func (r *targetRig) postRemote(t *testing.T, rem wire.VerifyRemote) (int, string) {
	t.Helper()
	body, _ := json.Marshal(rem)
	req, _ := http.NewRequest("POST", r.n.srv.URL+"/v1/verify/remote", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mba")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

func (r *targetRig) sendLinkFiles(t *testing.T, id, link string, body []byte) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", r.n.srv.URL+"/v1/verify/remote/"+id+"/files?link="+link, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mba")
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (r *targetRig) slots() string { return filepath.Join(r.n.dir, "target", "slots", "o", "r") }

func TestSlotDropsStaleLocks(t *testing.T) {
	for _, c := range []struct {
		name string
		lock func(r *targetRig, gitDir string) string
		age  time.Duration
		back bool
	}{
		{"index.lock in the slot", func(_ *targetRig, dir string) string { return filepath.Join(dir, "index.lock") }, 0, false},
		{"old ref lock", func(r *targetRig, _ string) string { return filepath.Join(r.bare(), "refs/heads/main.lock") }, time.Hour, false},
		{"new ref lock", func(r *targetRig, _ string) string { return filepath.Join(r.bare(), "refs/heads/main.lock") }, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTargetRig(t)
			r.pushHead(t)
			if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+baseRef(hiddenPrefix+testKey)); err != nil {
				t.Fatal(err)
			}
			run := func(id string) {
				t.Helper()
				rem := wire.VerifyRemote{Run: wire.VerifyRun{ID: id, Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()},
					Argv: []string{"sh", "-c", "true"}, Head: r.head, Base: "main", BaseHead: r.head}
				if code, text := r.postRemote(t, rem); code != http.StatusAccepted {
					t.Fatalf("%d %s", code, text)
				}
			}
			run("vr_warm")
			r.finish(t, "vr_warm")
			lock := c.lock(r, git(t, filepath.Join(r.slots(), "1"), "rev-parse", "--absolute-git-dir"))
			write(t, filepath.Dir(lock), filepath.Base(lock), "")
			at := time.Now().Add(-c.age)
			if err := os.Chtimes(lock, at, at); err != nil {
				t.Fatal(err)
			}
			run("vr_next")
			if c.back {
				r.handedBack(t, "vr_next")
			} else if got := r.finish(t, "vr_next"); got.State != wire.VerifyPassed {
				t.Fatalf("%+v", got)
			}
			if _, err := os.Stat(lock); os.IsNotExist(err) == c.back {
				t.Fatalf("lock: %v", err)
			}
		})
	}
}

// The smudge filter holds the checkout while git has index.lock.
func TestGitCancelLeavesNoLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no SIGTERM")
	}
	r := newTargetRig(t)
	if code := r.send(t, "vr_warm", false); code != http.StatusAccepted {
		t.Fatal(code)
	}
	r.finish(t, "vr_warm")
	mark := filepath.Join(t.TempDir(), "mark")
	git(t, r.bare(), "config", "filter.slow.smudge", "test -e '"+mark+"' || { : >'"+mark+"'; exec sleep 3; }; cat")
	write(t, r.src, ".gitattributes", "b.txt filter=slow\n")
	write(t, r.src, "b.txt", "other\n")
	git(t, r.src, "add", "-A")
	git(t, r.src, "commit", "-q", "-m", "slow")
	r.head = git(t, r.src, "rev-parse", "HEAD")
	gitDir := git(t, filepath.Join(r.slots(), "1"), "rev-parse", "--absolute-git-dir")
	if code := r.send(t, "vr_cancel", false); code != http.StatusAccepted {
		t.Fatal(code)
	}
	waitFor(t, func() bool { _, err := os.Stat(mark); return err == nil })
	if err := r.n.b.Cancel("vr_cancel"); err != nil {
		t.Fatal(err)
	}
	if got := r.finish(t, "vr_cancel"); got.State != wire.VerifyCancelled {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(gitDir, "index.lock")); !os.IsNotExist(err) {
		t.Fatalf("index.lock: %v", err)
	}
	if code := r.send(t, "vr_next", false); code != http.StatusAccepted {
		t.Fatal(code)
	}
	if got := r.finish(t, "vr_next"); got.State != wire.VerifyPassed {
		t.Fatalf("%+v", got)
	}
}

func TestPushLinkToItsRef(t *testing.T) {
	r := newTargetRig(t)
	rec := &recGit{}
	rn := newNode(t, "mba", newLateServer(t), &fakeGroup{self: "mba", home: "mbt", homeBase: r.n.srv.URL, homeToken: "tok-mba"}, newFakeRunner(), rec, nil)
	other := repo(t)
	head := git(t, other, "rev-parse", "HEAD")
	if err := rn.b.pushRef(context.Background(), other, "o/a", head, linkRef(testKey, 1), r.n.srv.URL, "tok-mba"); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(r.n.dir, "target", "repos", "o", "a.git")
	if got := git(t, bare, "rev-parse", hiddenPrefix+testKey+"-1"); got != head {
		t.Fatalf("%s != %s", got, head)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, a := range rec.calls[0] {
		if strings.Contains(a, "tok-mba") || strings.Contains(a, "Bearer") {
			t.Fatalf("the token is in argv: %v", rec.calls[0])
		}
	}
}

func TestSlotLaysOutLinks(t *testing.T) {
	r := newTargetRig(t)
	a, b := r.pushLink(t, "a", 1), r.pushLink(t, "b", 2)
	b.Files = true
	code, text := r.postLinked(t, "vr_lay", []wire.VerifyRemoteLink{a, b}, "sh", "-c", `test -f ../a/a.txt && test "$(cat ../b/b.txt)" = edited`)
	if code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	if code := r.sendLinkFiles(t, "vr_lay", "2", mkTar(t, map[string]string{"b.txt": "edited\n"})); code != http.StatusNoContent {
		t.Fatalf("files %d", code)
	}
	run := r.finish(t, "vr_lay")
	if run.State != wire.VerifyPassed || !strings.HasSuffix(filepath.ToSlash(run.Dir), "slots/o/r/w1/r") {
		t.Fatalf("%+v", run)
	}
	marker, err := os.ReadFile(filepath.Join(r.slots(), "w1", slotMarker))
	if err != nil || string(marker) != "a o/a\nb o/b\nr o/r\n" {
		t.Fatalf("%q %v", marker, err)
	}
}

func TestLinkedSlotStaysWarmAndResets(t *testing.T) {
	r := newTargetRig(t)
	a, b := r.pushLink(t, "a", 1), r.pushLink(t, "b", 2)
	run := func(id string, links ...wire.VerifyRemoteLink) wire.VerifyRun {
		t.Helper()
		if code, text := r.postLinked(t, id, links); code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", id, code, text)
		}
		got := r.finish(t, id)
		if got.State != wire.VerifyPassed {
			t.Fatalf("%s: %+v", id, got)
		}
		return got
	}
	w1 := filepath.Join(r.slots(), "w1")
	run("vr_w1", a, b)
	write(t, filepath.Join(w1, "a"), ".build/cache", "warm")
	if got := run("vr_w2", a, b); filepath.Dir(got.Dir) != w1 {
		t.Fatalf("%s", got.Dir)
	}
	if _, err := os.Stat(filepath.Join(w1, "a", ".build", "cache")); err != nil {
		t.Fatalf("the ignored folder went: %v", err)
	}
	run("vr_w3", a)
	if _, err := os.Stat(filepath.Join(w1, "b")); !os.IsNotExist(err) {
		t.Fatalf("b stayed: %v", err)
	}
	if got := run("vr_plain"); got.Dir != filepath.Join(r.slots(), "1") {
		t.Fatalf("%s", got.Dir)
	}
}

func TestRemoteRefusesBadLinks(t *testing.T) {
	r := newTargetRig(t)
	r.pushHead(t)
	base := wire.VerifyRemote{Run: wire.VerifyRun{ID: "vr_l", Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()},
		Argv: []string{"true"}, Head: r.head, Path: "r", Links: []wire.VerifyRemoteLink{{Repo: "o/a", Path: "a", Head: r.head}}}
	if code, text := r.postRemote(t, base); code != http.StatusConflict || !strings.Contains(text, "The commit of the link a is not on this machine.") {
		t.Fatalf("no ref: %d %s", code, text)
	}
	r.pushLink(t, "a", 1)
	link := func(f func(*wire.VerifyRemote)) wire.VerifyRemote {
		rem := base
		rem.Links = slices.Clone(base.Links)
		f(&rem)
		return rem
	}
	cases := map[string]wire.VerifyRemote{
		"up":        link(func(rem *wire.VerifyRemote) { rem.Links[0].Path = "../x" }),
		"absolute":  link(func(rem *wire.VerifyRemote) { rem.Links[0].Path = "/x" }),
		"git":       link(func(rem *wire.VerifyRemote) { rem.Links[0].Path = ".git/x" }),
		"inside":    link(func(rem *wire.VerifyRemote) { rem.Links[0].Path = "r/sub" }),
		"bad head":  link(func(rem *wire.VerifyRemote) { rem.Links[0].Head = "zz" }),
		"no links":  link(func(rem *wire.VerifyRemote) { rem.Links = nil }),
		"main is .": link(func(rem *wire.VerifyRemote) { rem.Path = "." }),
		"bad repo":  link(func(rem *wire.VerifyRemote) { rem.Links[0].Repo = "o/.github" }),
		"many links": link(func(rem *wire.VerifyRemote) {
			for i := range maxLinks {
				rem.Links = append(rem.Links, wire.VerifyRemoteLink{Repo: "o/a", Path: fmt.Sprintf("l%d", i), Head: r.head})
			}
		}),
	}
	for name, rem := range cases {
		if code, text := r.postRemote(t, rem); code != http.StatusBadRequest || !strings.Contains(text, "The links are not valid.") {
			t.Fatalf("%s: %d %s", name, code, text)
		}
	}
}

func TestFilesForALink(t *testing.T) {
	r := newTargetRig(t)
	a, b := r.pushLink(t, "a", 1), r.pushLink(t, "b", 2)
	b.Files = true
	if code, text := r.postLinked(t, "vr_lf", []wire.VerifyRemoteLink{a, b}); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	body := mkTar(t, map[string]string{"../x": "x"})
	if code := r.sendLinkFiles(t, "vr_lf", "1", body); code != http.StatusNotFound {
		t.Fatalf("link 1: %d", code)
	}
	if code := r.sendLinkFiles(t, "vr_lf", "x", body); code != http.StatusNotFound {
		t.Fatalf("link x: %d", code)
	}
	if code := r.sendLinkFiles(t, "vr_lf", "2", body); code != http.StatusBadRequest {
		t.Fatalf("link 2: %d", code)
	}
	r.handedBack(t, "vr_lf")
}

func TestTargetPruneClearsLinkWorktrees(t *testing.T) {
	r := newTargetRig(t)
	a := r.pushLink(t, "a", 1)
	if code, text := r.postLinked(t, "vr_pl", []wire.VerifyRemoteLink{a}); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_pl")
	mirror := filepath.Join(r.n.dir, "target", "repos", "o", "a.git")
	worktrees := func() int { return len(strings.Split(git(t, mirror, "worktree", "list"), "\n")) }
	if n := worktrees(); n != 2 {
		t.Fatalf("before: %d", n)
	}
	if err := r.n.target.Prune(context.Background(), time.Now().Add(slotKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.slots()); !os.IsNotExist(err) {
		t.Fatalf("the slots stayed: %v", err)
	}
	if n := worktrees(); n != 1 {
		t.Fatalf("after: %d", n)
	}
}

// A slot checkout writes each changed file with a new mtime. SwiftPM and Go then see the change.
func TestSlotCheckoutTouchesChangedFiles(t *testing.T) {
	mirror := repo(t)
	first := git(t, mirror, "rev-parse", "HEAD")
	write(t, mirror, "a.txt", "two\n")
	git(t, mirror, "commit", "-q", "-am", "second")
	second := git(t, mirror, "rev-parse", "HEAD")
	tg := &Target{git: NewGit(), mirrors: map[string]*sync.Mutex{}}
	slot := filepath.Join(t.TempDir(), "slot")
	ctx := context.Background()
	if err := tg.checkout(ctx, mirror, slot, first); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(slot, "a.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := tg.checkout(ctx, mirror, slot, second); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(slot, "a.txt"))
	if err != nil || !st.ModTime().After(old.Add(time.Minute)) {
		t.Fatalf("the changed file keeps its old mtime: %v %v", st, err)
	}
}

// slotRunner fails a command in a target slot. A command in any other folder passes.
type slotRunner struct {
	exit  int
	err   error
	out   string
	mu    sync.Mutex
	local int
}

func (r *slotRunner) Run(_ context.Context, s Spec) Result {
	if strings.Contains(filepath.ToSlash(s.Dir), "/slots/") {
		fmt.Fprintln(s.Out, r.out)
		return Result{Exit: r.exit, Err: r.err}
	}
	r.mu.Lock()
	r.local++
	r.mu.Unlock()
	return Result{}
}

func (r *slotRunner) locals() int { r.mu.Lock(); defer r.mu.Unlock(); return r.local }

// handBackRig is a pair with a repo that has an origin. The home (mbp) is the target. The member (mba) asks.
func handBackRig(t *testing.T, runner Runner) (home, member *node, src string) {
	t.Helper()
	home, member = pair(t, runner)
	home.take.Store(true)
	src = repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	return home, member, src
}

func waitRun(t *testing.T, n *node, id string) wire.VerifyRun {
	t.Helper()
	r, err := waitEnd(context.Background(), n.b, id, 30*time.Second)
	if err != nil || !r.State.Done() {
		t.Fatalf("%v %+v", err, r)
	}
	return r
}

// waitEnd waits for the end of a run that is live here: an end or a hand back, with its rows. Wait gives a run also
// when it starts or stalls. For another run it is one Wait.
func waitEnd(ctx context.Context, b *Broker, id string, max time.Duration) (wire.VerifyRun, error) {
	b.mu.Lock()
	l := b.live[id]
	b.mu.Unlock()
	if l == nil {
		return b.Wait(ctx, id, max)
	}
	select {
	case <-l.done:
	case <-time.After(max):
	case <-ctx.Done():
	}
	return b.Get(ctx, id)
}

// homeRun waits until the ledger of n has the run in a state.
func homeRun(t *testing.T, n *node, id string, state wire.VerifyRunState) wire.VerifyRun {
	t.Helper()
	var r wire.VerifyRun
	for range 500 {
		if r, _ = n.ledger.Get(context.Background(), id); r.State == state {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return r
}

func TestRemoteEnvExitsHandBack(t *testing.T) {
	for _, c := range []struct {
		exit  int
		back  bool
		state wire.VerifyRunState
	}{
		{126, true, wire.VerifyPassed}, {127, true, wire.VerifyPassed}, {128, true, wire.VerifyPassed},
		{1, false, wire.VerifyFailed}, {2, false, wire.VerifyFailed},
	} {
		t.Run(fmt.Sprint(c.exit), func(t *testing.T) {
			runner := &slotRunner{exit: c.exit, out: "start\nvitest: command not found"}
			home, member, src := handBackRig(t, runner)
			write(t, src, "a.txt", "dirty\n")
			a := member.request(t, src, true, "sh", "-c", "true")
			if a.Run.Machine != "mbp" {
				t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
			}
			r := waitRun(t, member, a.Run.ID)
			if r.State != c.state {
				t.Fatalf("%+v", r)
			}
			home.rows.mu.Lock()
			rows := len(home.rows.runs)
			home.rows.mu.Unlock()
			if !c.back {
				if r.Machine != "mbp" || runner.locals() != 0 || rows != 1 {
					t.Fatalf("local runs %d, rows %d, %+v", runner.locals(), rows, r)
				}
				return
			}
			want := fmt.Sprintf("Ran here. mbp could not run it: The command exited with %d: vitest: command not found", c.exit)
			if r.Machine != "mba" || r.Reason != want || r.EnvFault != "" || runner.locals() != 1 || rows != 0 {
				t.Fatalf("local runs %d, rows %d, %+v", runner.locals(), rows, r)
			}
			lg, err := member.b.ReadLog(context.Background(), a.Run.ID, 0, 0, time.Second)
			if err != nil || !strings.HasPrefix(lg.Data, "--- mbp could not run it. Its log: ---\nstart\nvitest: command not found\n") {
				t.Fatalf("%v %q", err, lg.Data)
			}
			// The home record ends as passed on the asker.
			if h := homeRun(t, home, a.Run.ID, wire.VerifyPassed); h.State != wire.VerifyPassed || h.Machine != "mba" || h.EnvFault != "" {
				t.Fatalf("home: %+v", h)
			}
		})
	}
}

func TestRemotePrepareFailureHandsBack(t *testing.T) {
	runner := &slotRunner{}
	home, member, src := handBackRig(t, runner)
	home.target.FilesWait = 10 * time.Millisecond
	member.b.place.client.Transport = dropFiles{http.DefaultTransport}
	write(t, src, "a.txt", "dirty\n")
	a := member.request(t, src, true, "sh", "-c", "true")
	r := waitRun(t, member, a.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mba" || r.Reason != "Ran here. mbp could not run it: The files did not arrive." || runner.locals() != 1 {
		t.Fatalf("%+v", r)
	}
	if got := homeRun(t, home, a.Run.ID, wire.VerifyPassed); got.State != wire.VerifyPassed || got.Machine != "mba" {
		t.Fatalf("home: %+v", got)
	}
}

// dropFiles answers an upload of files with 202 and sends nothing.
type dropFiles struct{ next http.RoundTripper }

func (d dropFiles) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/files") {
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return d.next.RoundTrip(r)
}

func TestRemoteStartErrorHandsBack(t *testing.T) {
	home, member, src := handBackRig(t, Exec{})
	// The file is ignored: the files of the tar do not carry it to the member.
	write(t, src, ".gitignore", "only-here\n")
	if err := os.WriteFile(filepath.Join(src, "only-here"), []byte("#!/bin/sh\necho from here\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a, err := member.b.Request(t.Context(), wire.VerifyRequest{Argv: []string{"./only-here"}, Dir: src, Full: true})
	if err != nil {
		t.Fatal(err)
	}
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	r := waitRun(t, member, a.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mba" || !strings.HasPrefix(r.Reason, "Ran here. mbp could not run it: The command ./only-here did not start: ") {
		t.Fatalf("%+v", r)
	}
	if n := backFault(t, member, "mbp", "o/r"); n != wire.EnvFaultTool {
		t.Fatalf("fault %q", n)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 0 {
		t.Fatalf("rows %+v", home.rows.runs)
	}
}

// The member does not have the tool: it refuses before it takes the run, and the requester runs the command.
func TestRemoteRefusesAMissingTool(t *testing.T) {
	home, member, src := handBackRig(t, Exec{})
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/lint-only-here", []byte("#!/bin/sh\necho from here\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a, err := member.b.Request(t.Context(), wire.VerifyRequest{Argv: []string{"lint-only-here"}, Dir: src, Env: map[string]string{"PATH": bin + ":/usr/bin:/bin"}, Full: true})
	if err != nil {
		t.Fatal(err)
	}
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	r := waitRun(t, member, a.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mba" || r.Reason != "Ran here. mbp said: The command lint-only-here is not on mbp." {
		t.Fatalf("%+v", r)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 0 {
		t.Fatalf("rows %+v", home.rows.runs)
	}
}

func TestRemoteMapsAnAbsoluteToolByName(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	r.pushHead(t)
	if code, text := r.postArgv(t, "vr_abs", []string{"/nope/bin/sh", "-c", "true"}); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_abs")
	runner.mu.Lock()
	argv := runner.specs[0].Argv
	runner.mu.Unlock()
	found, err := lookPath("sh", os.Getenv("PATH"))
	if err != nil || !slices.Equal(argv, []string{found, "-c", "true"}) {
		t.Fatalf("%v %v", argv, err)
	}
	lg, err := r.n.b.ReadLog(context.Background(), "vr_abs", 0, 0, time.Second)
	if want := "oversire: /nope/bin/sh is not on mbt. The run uses " + found + ".\n"; err != nil || !strings.HasPrefix(lg.Data, want) {
		t.Fatalf("%v %q", err, lg.Data)
	}
	// An absolute path that runs stays, and the log has no note.
	r2 := newTargetRigWith(t, runner)
	r2.pushHead(t)
	if code, text := r2.postArgv(t, "vr_same", []string{found, "-c", "true"}); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r2.finish(t, "vr_same")
	lg, _ = r2.n.b.ReadLog(context.Background(), "vr_same", 0, 0, time.Second)
	runner.mu.Lock()
	got := runner.specs[1].Argv[0]
	runner.mu.Unlock()
	if got != found || strings.Contains(lg.Data, "oversire:") {
		t.Fatalf("%q %q", got, lg.Data)
	}
}

func TestRemoteFindsAToolOfAPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/pinned-npm", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeTools{mise: &fakeMise{
		installed: []MiseTool{{Name: "node", Version: "22.19.0"}},
		bins:      map[string][]string{"node@22.19.0": {bin}},
	}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postArgv(t, "vr_nopin", []string{"pinned-npm", "ci"}); code != http.StatusConflict || !strings.Contains(text, "The command pinned-npm is not on mbt.") {
		t.Fatalf("%d %s", code, text)
	}
	if code, text := r.postArgv(t, "vr_npm", []string{"pinned-npm", "ci"}, nodePin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_npm")
	runner.mu.Lock()
	argv := runner.specs[0].Argv
	runner.mu.Unlock()
	if !slices.Equal(argv, []string{"pinned-npm", "ci"}) {
		t.Fatalf("%v", argv)
	}
}

func TestRemoteSkipsTheCheckForARelativePath(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	r.pushHead(t)
	for i, name := range []string{"./nope", "../nope", "bin/nope"} {
		id := fmt.Sprintf("vr_rel%d", i)
		if code, text := r.postArgv(t, id, []string{name, "x"}); code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", name, code, text)
		}
		r.finish(t, id)
		runner.mu.Lock()
		argv := runner.specs[i].Argv
		runner.mu.Unlock()
		if !slices.Equal(argv, []string{name, "x"}) {
			t.Fatalf("%v", argv)
		}
	}
}

func TestResolveTool(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/tool", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin+"/plain", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin}
	out, note, err := resolveTool([]string{"/gone/tool", "a"}, env, "mini")
	if want := "oversire: /gone/tool is not on mini. The run uses " + bin + "/tool."; err != nil || note != want || !slices.Equal(out, []string{bin + "/tool", "a"}) {
		t.Fatalf("%v %q %v", out, note, err)
	}
	// A file that cannot run maps by name too.
	if _, _, err = resolveTool([]string{bin + "/plain"}, env, "mini"); err == nil || err.Error() != "The command plain is not on mini." {
		t.Fatalf("%v", err)
	}
	if _, _, err = resolveTool([]string{"/gone/other"}, env, "mini"); err == nil || err.Error() != "The command other is not on mini." {
		t.Fatalf("%v", err)
	}
	if _, _, err = resolveTool([]string{"other"}, env, "mini"); err == nil || err.Error() != "The command other is not on mini." {
		t.Fatalf("%v", err)
	}
}

func TestAcceptedRunGetsNoRestart(t *testing.T) {
	r := newRig(t, nil)
	rn := run("vr_restart", "krestart", wire.VerifyQueued, t0)
	env := []string{"PATH=/usr/bin", "NO_RESTART=0"}
	if err := r.b.Accept(context.Background(), rn, []string{"go", "test"}, env, "", "", func() {}, nil); err != nil {
		t.Fatal(err)
	}
	r.finish(t, rn.ID)
	got := r.runner.specs[0].Env
	// The NO_RESTART of the caller gives one entry, and its value is 1.
	if n := envCount(got, "NO_RESTART"); n != 1 || envValue(got, "NO_RESTART") != "1" {
		t.Fatalf("NO_RESTART entries %d in the env of the run %v", n, got)
	}
	if n := envCount(got, "OVERSIRE_VERIFY_RUN"); n != 1 || envValue(got, "OVERSIRE_VERIFY_RUN") != rn.ID {
		t.Fatalf("OVERSIRE_VERIFY_RUN entries %d in the env of the run %v", n, got)
	}
	// The caller does not see the two entries.
	if !slices.Equal(env, []string{"PATH=/usr/bin", "NO_RESTART=0"}) {
		t.Fatalf("the env of the caller changed: %v", env)
	}
}

func TestRemoteArgvInsideTheRepoGoesRelative(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "w", "repo")
	at := func(dir string, argv ...string) []string { return remoteArgv(Input{Root: root, Dir: dir}, argv) }
	for _, c := range []struct {
		dir  string
		argv []string
		want []string
	}{
		{"", []string{root + "/bin/lint", "./..."}, []string{"./bin/lint", "./..."}},
		{"sub", []string{root + "/sub/run.sh"}, []string{"./run.sh"}},
		{"sub", []string{root + "/bin/lint"}, []string{"../bin/lint"}},
		{"a/b", []string{root + "/bin/lint"}, []string{"../../bin/lint"}},
		{"", []string{"/w/other/bin/lint"}, []string{"/w/other/bin/lint"}},
		{"", []string{"/w/repo2/lint"}, []string{"/w/repo2/lint"}},
		{"", []string{"go", "test"}, []string{"go", "test"}},
		{"", []string{"./x"}, []string{"./x"}},
	} {
		if got := at(c.dir, c.argv...); !slices.Equal(got, c.want) {
			t.Errorf("%q %v: got %v, want %v", c.dir, c.argv, got, c.want)
		}
	}
}

// backFault gives the fault of the last hand back that n noted for a member and repo.
func backFault(t *testing.T, n *node, machine, repo string) string {
	t.Helper()
	n.b.place.mu.Lock()
	defer n.b.place.mu.Unlock()
	return n.b.place.backs[machine+"\x00"+repo].fault
}

// The target is not home: the home is the asker. The hand back must not reach the home as an end state.
func TestHandBackIsNotPending(t *testing.T) {
	runner := &slotRunner{exit: 127, out: "no tool"}
	hs, ms := newLateServer(t), newLateServer(t)
	hg := &fakeGroup{self: "mbp", home: "mbp"}
	mg := &fakeGroup{self: "mba", home: "mbp", homeBase: hs.URL, homeToken: "tok-mba"}
	hg.addMember("mba", ms.URL)
	mg.addMember("mbp", hs.URL)
	now := time.Now()
	hg.members[0].LastSeen, mg.members[0].LastSeen = &now, &now
	asker := newNode(t, "mbp", hs, hg, runner, NewGit(), nil)
	target := newNode(t, "mba", ms, mg, runner, NewGit(), nil)
	target.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	write(t, src, "a.txt", "dirty\n")

	a := asker.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mba" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	r := waitRun(t, asker, a.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mbp" || !strings.HasPrefix(r.Reason, "Ran here. mba could not run it: The command exited with 127") {
		t.Fatalf("%+v", r)
	}
	got, err := target.ledger.Get(context.Background(), a.Run.ID)
	if err != nil || got.State != wire.VerifyQueued || got.EnvFault != wire.EnvFaultExit || got.Machine != "mba" {
		t.Fatalf("%v %+v", err, got)
	}
	if p, _ := target.ledger.Pending(context.Background(), 10); len(p) != 0 {
		t.Fatalf("pending %+v", p)
	}
	if h := homeRun(t, asker, a.Run.ID, wire.VerifyPassed); h.State != wire.VerifyPassed || h.Machine != "mbp" {
		t.Fatalf("home: %+v", h)
	}
}

func TestHandBackWhenTheTargetIsHome(t *testing.T) {
	runner := &slotRunner{exit: 127, out: "no tool"}
	home, member, src := handBackRig(t, runner)
	write(t, src, "a.txt", "dirty\n")
	a := member.request(t, src, true, "sh", "-c", "true")
	waitRun(t, member, a.Run.ID)
	h := homeRun(t, home, a.Run.ID, wire.VerifyPassed)
	if h.State != wire.VerifyPassed || h.Machine != "mba" || h.EnvFault != "" {
		t.Fatalf("home: %+v", h)
	}
}
