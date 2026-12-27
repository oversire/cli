//go:build !windows

package verify

import (
	"archive/tar"
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// ignoreHere makes git ignore the pattern with .git/info/exclude.
func ignoreHere(t *testing.T, dir, pattern string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, ".git", "info", "exclude"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(pattern + "\n"); err != nil {
		t.Fatal(err)
	}
}

func blob(t *testing.T, dir, rel string) string {
	t.Helper()
	return git(t, dir, "hash-object", "--", rel)
}

func TestKeyIgnoredGoWork(t *testing.T) {
	dir, k := repo(t), keyer(t)
	ignoreHere(t, dir, "go.work*")
	plain := input(t, k, dir, nil)
	write(t, dir, "go.work", "go 1.26.0\nuse .\n")
	write(t, dir, "go.work.sum", "x\n")
	in := input(t, k, dir, nil)
	want := map[string]string{"go.work": blob(t, dir, "go.work"), "go.work.sum": blob(t, dir, "go.work.sum")}
	if len(in.Ignored) != 2 || in.Ignored["go.work"] != want["go.work"] || in.Ignored["go.work.sum"] != want["go.work.sum"] {
		t.Fatalf("%v", in.Ignored)
	}
	if !in.Clean || in.Tree != git(t, dir, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("clean %v tree %s", in.Clean, in.Tree)
	}
	if in.Key() == plain.Key() {
		t.Fatal("the key does not cover the ignored files")
	}
	write(t, dir, "go.work", "go 1.26.0\nuse .\nuse ./sub\n")
	again := input(t, k, dir, nil)
	if !maps.Equal(again.Links, in.Links) || again.Key() == in.Key() {
		t.Fatalf("links %v key same %v", again.Links, again.Key() == in.Key())
	}
	os.Remove(filepath.Join(dir, "go.work"))
	os.Remove(filepath.Join(dir, "go.work.sum"))
	gone := input(t, k, dir, nil)
	if gone.Ignored != nil || gone.Key() != plain.Key() {
		t.Fatalf("%v", gone.Ignored)
	}
}

func TestKeyTwoAskersWithDifferentIgnoredGoWork(t *testing.T) {
	a, b, k := repo(t), repo(t), keyer(t)
	for _, d := range []string{a, b} {
		ignoreHere(t, d, "go.work*")
		write(t, d, "go.work", "go 1.26.0\nuse .\n")
	}
	write(t, b, "go.work", "go 1.26.0\ngodebug x=1\nuse .\n")
	ia, ib := input(t, k, a, nil), input(t, k, b, nil)
	ib.Repo, ib.Head = ia.Repo, ia.Head
	if ia.Tree != ib.Tree || len(ia.Links) != len(ib.Links) {
		t.Fatalf("%s %s", ia.Tree, ib.Tree)
	}
	if ia.Key() == ib.Key() {
		t.Fatal("the keys are the same")
	}
}

func TestKeyTrackedOrUntrackedManifestIsNotIgnored(t *testing.T) {
	dir, k := repo(t), keyer(t)
	write(t, dir, "go.work", "use .\n")
	git(t, dir, "add", "go.work")
	git(t, dir, "commit", "-q", "-m", "work")
	write(t, dir, "sub/package.json", "{}\n")
	if in := input(t, k, dir, nil); in.Ignored != nil {
		t.Fatalf("%v", in.Ignored)
	}
}

func TestKeyIgnoredManifestInRunFolder(t *testing.T) {
	dir, k := repo(t), keyer(t)
	ignoreHere(t, dir, "go.work")
	write(t, dir, "go.work", "use .\n")
	write(t, dir, "sub/go.work", "use .\n")
	in := input(t, k, filepath.Join(dir, "sub"), nil)
	if len(in.Ignored) != 2 || in.Ignored["go.work"] == "" || in.Ignored["sub/go.work"] == "" {
		t.Fatalf("%v", in.Ignored)
	}
}

func TestKeyIgnoredLockFile(t *testing.T) {
	dir, k := repo(t), keyer(t)
	write(t, dir, ".gitignore", "out/\npackage-lock.json\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "ignore")
	write(t, dir, "package-lock.json", "{}\n")
	in := input(t, k, dir, nil)
	if in.Ignored["package-lock.json"] == "" || in.Ignored["package-lock.json"] != in.Locks["package-lock.json"] {
		t.Fatalf("%v %v", in.Ignored, in.Locks)
	}
}

func TestKeyIgnoredFieldChangesTheKey(t *testing.T) {
	in := Input{Dir: "sub", Argv: []string{"npm", "test"}, Repo: "oversire/cloud", Tree: "abc123",
		Toolchains: []checks.VerifyToolchain{{Name: "daemon", Version: "darwin/arm64"}, {Name: "node", Version: "v22.19.0"}},
		Locks:      map[string]string{"package-lock.json": "b1"}, Env: map[string]string{"MODE": ""}, Full: true}
	const want = "8e48a5fe5ce17b07e72b52046e81149a99999a539a0d3a7a2e51e9cddbf06806"
	in.Ignored = map[string]string{}
	if in.Key() != want {
		t.Fatal("an empty map changes the key")
	}
	in.Ignored = map[string]string{"go.work": "b2"}
	if in.Key() == want {
		t.Fatal("an ignored file does not change the key")
	}
}

func tarNames(t *testing.T, path string) (names []string, marked map[string]bool, deleted string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(data))
	marked = map[string]bool{}
	for {
		h, err := tr.Next()
		if err != nil {
			return
		}
		if h.Name == deletedList {
			var b bytes.Buffer
			_, _ = b.ReadFrom(tr)
			deleted = b.String()
			continue
		}
		names = append(names, h.Name)
		marked[h.Name] = h.PAXRecords[ignoredMark] != ""
	}
}

func TestPackFilesAddsIgnoredFiles(t *testing.T) {
	src := repo(t)
	ignoreHere(t, src, "go.work")
	write(t, src, "go.work", "use .\n")
	write(t, src, "out/x", "junk")
	b := newNode(t, "mba", newLateServer(t), &fakeGroup{self: "mba", home: "mba"}, newFakeRunner(), NewGit(), nil).b
	p, err := b.packFiles(context.Background(), src, []string{"go.work"})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	names, marked, deleted := tarNames(t, p)
	if !slices.Equal(names, []string{"go.work"}) || !marked["go.work"] || deleted != "" {
		t.Fatalf("%v %v %q", names, marked, deleted)
	}
	p2, err := b.packFiles(context.Background(), src, []string{"go.work", "go.work.sum"})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p2)
	if _, _, deleted = tarNames(t, p2); deleted != "go.work.sum" {
		t.Fatalf("deleted %q", deleted)
	}
}

// git lists the old path of a move as deleted and the new file there as untracked.
func TestPackFilesKeepsANewFileAtAnOldPath(t *testing.T) {
	src := repo(t)
	git(t, src, "mv", "a.txt", "moved.txt")
	write(t, src, "a.txt", "new\n")
	b := newNode(t, "mba", newLateServer(t), &fakeGroup{self: "mba", home: "mba"}, newFakeRunner(), NewGit(), nil).b
	p, err := b.packFiles(context.Background(), src, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	names, _, deleted := tarNames(t, p)
	slices.Sort(names)
	if !slices.Equal(names, []string{"a.txt", "moved.txt"}) || deleted != "" {
		t.Fatalf("%v %q", names, deleted)
	}
}

func TestPackFilesSkipsOutsideNodeModules(t *testing.T) {
	src := repo(t)
	for name, target := range map[string]string{"node_modules": "../deps", "other": "../deps", "web/node_modules": "../a.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(src, name)); err != nil {
			t.Skip(err)
		}
	}
	b := newNode(t, "mba", newLateServer(t), &fakeGroup{self: "mba", home: "mba"}, newFakeRunner(), NewGit(), nil).b
	p, err := b.packFiles(context.Background(), src, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	names, _, _ := tarNames(t, p)
	slices.Sort(names)
	if !slices.Equal(names, []string{"other", "web/node_modules"}) {
		t.Fatalf("%v", names)
	}
}

// ignoredTar is a tar with ignored files that carry the ignored mark.
func ignoredTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for n, body := range files {
		h := &tar.Header{Name: n, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, PAXRecords: map[string]string{ignoredMark: "1"}}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.WriteHeader(&tar.Header{Name: deletedList, Mode: 0o600, Typeflag: tar.TypeReg})
	tw.Close()
	return buf.Bytes()
}

// sendWith runs a command on the target with the head of the rig and a tar (nil: no files).
func (r *targetRig) sendWith(t *testing.T, id string, body []byte, script string) {
	t.Helper()
	if code := r.send(t, id, body != nil, "sh", "-c", script); code != 202 {
		t.Fatalf("%d", code)
	}
	if body != nil {
		if code := r.sendFiles(t, id, body); code != 204 {
			t.Fatalf("files %d", code)
		}
	}
}

func TestSlotDropsAStaleIgnoredManifest(t *testing.T) {
	r := newTargetRig(t)
	write(t, r.src, ".gitignore", "out/\n.build/\ngo.work\n")
	git(t, r.src, "add", "-A")
	git(t, r.src, "commit", "-q", "-m", "ignore go.work")
	r.head = git(t, r.src, "rev-parse", "HEAD")

	r.sendWith(t, "vr_i1", ignoredTar(t, map[string]string{"go.work": "use .\n"}), "test -f go.work")
	first := r.finish(t, "vr_i1")
	if first.State != checks.VerifyPassed {
		t.Fatalf("%+v", first)
	}
	write(t, first.Dir, ".build/cache", "warm")

	r.sendWith(t, "vr_i2", nil, "test ! -e go.work")
	if second := r.finish(t, "vr_i2"); second.State != checks.VerifyPassed || second.Dir != first.Dir {
		t.Fatalf("%+v", second)
	}
	if _, err := os.Stat(filepath.Join(first.Dir, ".build", "cache")); err != nil {
		t.Fatalf("the ignored folder went: %v", err)
	}

	write(t, r.src, "go.work", "use .\n")
	git(t, r.src, "add", "-f", "go.work")
	git(t, r.src, "commit", "-q", "-m", "track go.work")
	r.head = git(t, r.src, "rev-parse", "HEAD")
	r.sendWith(t, "vr_i3", nil, "test -f go.work")
	if third := r.finish(t, "vr_i3"); third.State != checks.VerifyPassed {
		t.Fatalf("%+v", third)
	}
}

func TestDropUntrackedInRunFolder(t *testing.T) {
	r := newTargetRig(t)
	tg := r.n.target
	ctx := context.Background()
	dir := repoAt(t, t.TempDir())
	write(t, dir, ".gitignore", "go.work\n")
	write(t, dir, "sub/keep.txt", "k\n")
	write(t, dir, "tracked/go.mod", "module m\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "x")
	write(t, dir, "go.work", "x")
	write(t, dir, "sub/go.work", "x")
	got, err := tg.dropUntracked(ctx, dir, "sub")
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"go.work", "sub/go.work"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, p := range []string{"go.work", "sub/go.work"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			t.Fatalf("%s stays", p)
		}
	}
	// A tracked file stays.
	if got, err = tg.dropUntracked(ctx, dir, "tracked"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tracked", "go.mod")); err != nil {
		t.Fatal(err)
	}
	// A folder that is a symlink: no file outside goes.
	outside := t.TempDir()
	write(t, outside, "go.work", "x")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got, err = tg.dropUntracked(ctx, dir, "link"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "go.work")); err != nil {
		t.Fatal("the file outside went")
	}
	// A missing folder: no error, no folder.
	if got, err = tg.dropUntracked(ctx, dir, "nope"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("a folder came")
	}
}

func TestIgnoredFilesLogLine(t *testing.T) {
	r := newTargetRig(t)
	r.sendWith(t, "vr_il", ignoredTar(t, map[string]string{"go.work": "use .\n"}), "true")
	r.finish(t, "vr_il")
	lg, err := r.n.b.ReadLog(context.Background(), "vr_il", 0, 0, time.Second)
	if err != nil || !strings.Contains(lg.Data, "oversire: the ignored files go.work came with the run.\n") {
		t.Fatalf("%v %q", err, lg.Data)
	}
}

// loosePair makes the repos o/app and o/lib side by side. app links to lib. Git ignores "*..go" in both, and scratch/.
func loosePair(t *testing.T) (app, lib string) {
	t.Helper()
	ws := realTemp(t)
	for name, mod := range map[string]string{"app": "module app\n\nreplace lib => ../lib\n", "lib": "module lib\n"} {
		dir := repoAt(t, filepath.Join(ws, name))
		write(t, dir, ".gitignore", "*..go\nscratch/\nmade.go\n")
		write(t, dir, "go.mod", mod)
		write(t, dir, "p/a.go", "package p\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "x")
		git(t, dir, "remote", "add", "origin", "https://github.com/o/"+name+".git")
		write(t, dir, "p/b..go", "package p // one\n")
	}
	return filepath.Join(ws, "app"), filepath.Join(ws, "lib")
}

func TestKeyCoversIgnoredGoFiles(t *testing.T) {
	app, lib := loosePair(t)
	k := keyer(t)
	last := input(t, k, app, nil).Key()
	for _, c := range []struct {
		name, dir, file string
		changes         bool
	}{
		{"main repo", app, "p/b..go", true},
		{"link", lib, "p/b..go", true},
		{"folder with no tracked Go file in the main repo", app, "scratch/x.go", false},
		{"folder with no tracked Go file in a link", lib, "scratch/x.go", false},
	} {
		write(t, c.dir, c.file, "package p // "+c.name+"\n")
		now := input(t, k, app, nil).Key()
		if (now != last) != c.changes {
			t.Errorf("%s: the key changed: %v", c.name, now != last)
		}
		last = now
	}
}

func TestEndToEndIgnoredGoFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	app, lib := loosePair(t)
	ctx := context.Background()
	run := func(script string) string {
		t.Helper()
		h := member.request(t, app, true, "sh", "-c", script)
		r, err := waitEnd(ctx, member.b, h.Run.ID, 30*time.Second)
		if err != nil || r.State != checks.VerifyPassed || r.Machine != "mbp" {
			t.Fatalf("%v %+v", err, r)
		}
		log, err := member.b.ReadLog(ctx, h.Run.ID, 0, 0, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return log.Data
	}
	// made.go is a file of a command on the target, as a prepare command makes it.
	log := run("grep -q one p/b..go && grep -q one ../lib/p/b..go && test ! -e scratch && touch p/made.go ../lib/p/made.go")
	if !strings.Contains(log, "the ignored files p/b..go, lib/p/b..go came with the run.") {
		t.Fatal(log)
	}
	for _, dir := range []string{app, lib} {
		if err := os.Remove(filepath.Join(dir, "p", "b..go")); err != nil {
			t.Fatal(err)
		}
	}
	run("test ! -e p/b..go && test ! -e ../lib/p/b..go && test -e p/made.go && test -e ../lib/p/made.go")
}

func TestEndToEndIgnoredGoWork(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	ws := realTemp(t)
	app := repoAt(t, filepath.Join(ws, "app"))
	write(t, app, "go.mod", "module app\n")
	git(t, app, "add", "-A")
	git(t, app, "commit", "-q", "-m", "mod")
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	ignoreHere(t, app, "go.work*")
	lib := repoAt(t, filepath.Join(ws, "lib"))
	write(t, lib, "l.txt", "one\n")
	git(t, lib, "add", "-A")
	git(t, lib, "commit", "-q", "-m", "l")
	git(t, lib, "remote", "add", "origin", "https://github.com/o/lib.git")
	write(t, app, "go.work", "use .\nuse ../lib\n")
	ctx := context.Background()

	h := member.request(t, app, true, "sh", "-c", "test -f go.work && test -f ../lib/l.txt && echo ignored-ok")
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	r, err := waitEnd(ctx, member.b, h.Run.ID, 30*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "mbp" {
		t.Fatalf("%v %+v", err, r)
	}
	if !strings.HasSuffix(filepath.ToSlash(r.Dir), "slots/o/app/w1/app") {
		t.Fatalf("dir %s", r.Dir)
	}
	log, err := member.b.ReadLog(ctx, h.Run.ID, 0, 0, 5*time.Second)
	if err != nil || !strings.Contains(log.Data, "ignored-ok") || !strings.Contains(log.Data, "the ignored files go.work came with the run.") {
		t.Fatalf("%v %+v", err, log)
	}

	write(t, app, "go.work", "use .\n")
	h2 := member.request(t, app, true, "sh", "-c", "! grep -q lib go.work && echo plain-ok")
	if h2.Run.ID == h.Run.ID || h2.Run.Machine != "mbp" {
		t.Fatalf("%+v", h2.Run)
	}
	r2, err := waitEnd(ctx, member.b, h2.Run.ID, 30*time.Second)
	if err != nil || r2.State != checks.VerifyPassed || !strings.HasSuffix(filepath.ToSlash(r2.Dir), "slots/o/app/1") {
		t.Fatalf("%v %+v", err, r2)
	}
}
