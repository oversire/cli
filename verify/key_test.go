package verify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

// repo makes a git repo with one commit.
func repo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "one\n")
	write(t, dir, ".gitignore", "out/\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "first")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func keyer(t *testing.T) *Keyer { return NewKeyer(NewGit(), nil, t.TempDir()) }

func input(t *testing.T, k *Keyer, dir string, env map[string]string, names ...string) Input {
	t.Helper()
	in, err := k.Input(context.Background(), wire.VerifyRequest{Argv: []string{"go", "test"}, Dir: dir, Env: env}, names)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestKeySameForSameInput(t *testing.T) {
	dir, k := repo(t), keyer(t)
	a, b := input(t, k, dir, nil), input(t, k, dir, nil)
	if a.Key() != b.Key() || a.Key() == "" {
		t.Fatalf("%s %s", a.Key(), b.Key())
	}
	if !a.Clean || a.Head == "" || !samePath(a.Root, dir) || a.Dir != "." || a.Repo != filepath.Base(dir) || !a.Full {
		t.Fatalf("input %+v", a)
	}
}

func TestKeyChangesWithAnEdit(t *testing.T) {
	dir, k := repo(t), keyer(t)
	clean := input(t, k, dir, nil)
	write(t, dir, "a.txt", "two\n")
	edited := input(t, k, dir, nil)
	if edited.Key() == clean.Key() || edited.Clean || edited.Tree == clean.Tree {
		t.Fatalf("edit gave the same key: %+v", edited)
	}
	write(t, dir, "new.txt", "x\n")
	if input(t, k, dir, nil).Key() == edited.Key() {
		t.Fatal("an untracked file gave the same key")
	}
	// The command is part of the key.
	other, err := k.Input(context.Background(), wire.VerifyRequest{Argv: []string{"go", "vet"}, Dir: dir}, nil)
	if err != nil || other.Key() == edited.Key() {
		t.Fatal("another command gave the same key")
	}
}

func TestKeyNotARepo(t *testing.T) {
	_, err := keyer(t).Input(context.Background(), wire.VerifyRequest{Argv: []string{"x"}, Dir: t.TempDir()}, nil)
	var nr *NotRepoError
	if !errorsAs(err, &nr) || !strings.HasSuffix(err.Error(), " is not in a git repository.") {
		t.Fatalf("err %v", err)
	}
}

func TestKeyCommitKeepsTheTree(t *testing.T) {
	dir, k := repo(t), keyer(t)
	write(t, dir, "a.txt", "two\n")
	write(t, dir, "new.txt", "x\n")
	before := input(t, k, dir, nil)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "second")
	after := input(t, k, dir, nil)
	if before.Tree != after.Tree || before.Key() != after.Key() || !after.Clean || before.Clean {
		t.Fatalf("before %+v after %+v", before, after)
	}
	if got := git(t, dir, "rev-parse", "HEAD^{tree}"); got != after.Tree {
		t.Fatalf("head tree %s, key tree %s", got, after.Tree)
	}
}

func TestKeyIgnoresIgnoredFiles(t *testing.T) {
	dir, k := repo(t), keyer(t)
	before := input(t, k, dir, nil)
	write(t, dir, "out/build.bin", "junk")
	if input(t, k, dir, nil).Key() != before.Key() {
		t.Fatal("an ignored file changed the key")
	}
}

func TestKeyEnvValueIsHashed(t *testing.T) {
	dir, k := repo(t), keyer(t)
	a := input(t, k, dir, map[string]string{"MODE": "secret-1", "OTHER": "x"}, "MODE")
	b := input(t, k, dir, map[string]string{"MODE": "secret-2"}, "MODE")
	none := input(t, k, dir, nil, "MODE")
	for _, in := range []Input{a, b, none} {
		for _, v := range in.Env {
			if strings.Contains(v, "secret") {
				t.Fatalf("value in the input: %+v", in.Env)
			}
		}
		if len(in.Env) != 1 {
			t.Fatalf("only the listed names: %+v", in.Env)
		}
	}
	if a.Key() == b.Key() || a.Key() == none.Key() || none.Env["MODE"] != "" {
		t.Fatal("env value does not change the key")
	}
	if a.Key() != input(t, k, dir, map[string]string{"MODE": "secret-1", "UNLISTED": "y"}, "MODE").Key() {
		t.Fatal("an unlisted var changed the key")
	}
}

func TestKeyToolchainChange(t *testing.T) {
	a := Input{Argv: []string{"go", "test"}, Toolchains: []wire.VerifyToolchain{{Name: "go", Version: "go1.26.0"}}}
	b := a
	b.Toolchains = []wire.VerifyToolchain{{Name: "go", Version: "go1.26.1"}}
	if a.Key() == b.Key() {
		t.Fatal("a new toolchain gave the same key")
	}
	c := a
	c.Root, c.Head, c.Clean = "/other/folder", "abc", true
	if a.Key() != c.Key() {
		t.Fatal("Root, Head and Clean must stay out of the key")
	}
}

func TestKeyLeavesTheIndex(t *testing.T) {
	dir, k := repo(t), keyer(t)
	write(t, dir, "new.txt", "x\n")
	idx := filepath.Join(dir, ".git", "index")
	before, _ := os.ReadFile(idx)
	st, _ := os.Stat(idx)
	input(t, k, dir, nil)
	after, _ := os.ReadFile(idx)
	st2, _ := os.Stat(idx)
	if string(before) != string(after) || !st.ModTime().Equal(st2.ModTime()) {
		t.Fatal("the real index changed")
	}
	if status := git(t, dir, "status", "--porcelain"); !strings.Contains(status, "?? new.txt") {
		t.Fatalf("new.txt is staged: %q", status)
	}
	if left, _ := os.ReadDir(k.tmp); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestKeySubfolderAndLinks(t *testing.T) {
	dir, k := repo(t), keyer(t)
	write(t, dir, "sub/go.mod", "module x\nreplace y => ../../link\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "sub")
	link := filepath.Join(filepath.Dir(dir), "link")
	write(t, link, "f.txt", "1")
	in := input(t, k, filepath.Join(dir, "sub"), nil)
	if in.Dir != "sub" || len(in.Links) != 1 {
		t.Fatalf("input %+v", in)
	}
	before := in.Key()
	write(t, link, "f.txt", "2")
	if input(t, k, filepath.Join(dir, "sub"), nil).Key() == before {
		t.Fatal("a change in a linked folder gave the same key")
	}
}

func errorsAs(err error, target **NotRepoError) bool {
	e, ok := err.(*NotRepoError)
	if ok {
		*target = e
	}
	return ok
}

// samePath compares two paths by the files they name. Git gives forward slashes on Windows.
func samePath(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

func TestKeyUnchangedWithoutPins(t *testing.T) {
	in := Input{Dir: "sub", Argv: []string{"npm", "test"}, Repo: "oversire/cloud", Tree: "abc123",
		Toolchains: []wire.VerifyToolchain{{Name: "daemon", Version: "darwin/arm64"}, {Name: "node", Version: "v22.19.0"}},
		Locks:      map[string]string{"package-lock.json": "b1"}, Env: map[string]string{"MODE": ""}, Full: true}
	// The value comes from the code before the Source field.
	const want = "8e48a5fe5ce17b07e72b52046e81149a99999a539a0d3a7a2e51e9cddbf06806"
	if got := in.Key(); got != want {
		t.Fatalf("key %s", got)
	}
	in.Toolchains[1] = wire.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}
	if in.Key() == want {
		t.Fatal("a pin does not change the key")
	}
}
