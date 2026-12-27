package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/gitremote"
)

// NotRepoError means that the folder of a request is not in a git repository.
type NotRepoError struct{ Dir string }

func (e *NotRepoError) Error() string { return e.Dir + " is not in a git repository." }

// Input is all that a key covers. It holds no env value, only hashes.
type Input struct {
	Root, Dir  string // the repo root, and Dir relative to it
	Argv       []string
	Repo       string // owner/name from origin, else the base name of Root
	Head, Tree string // HEAD commit, tree ID of the working tree
	Branch     string // the current branch; "" on a detached HEAD. Not in the key.
	Clean      bool
	Toolchains []checks.VerifyToolchain
	Locks      map[string]string // path -> blob ID
	Links      map[string]string // owner/name or path -> LinkedRepo.content of that repo
	Ignored    map[string]string // slash path in the repo -> blob ID of each file that git ignores and the build reads (see Keyer.ignored); sent to a member
	Env        map[string]string // name -> sha256 of the value; "" when not set
	Full       bool              // true for each run in T2: no test selection yet
	Linked     []LinkedRepo      // the linked repos, one for each Top, for a run on another machine; not in the key
	OS         []string          // the system list of the repo settings; the daemon toolchain holds it in the key
}

// LinkState tells what a link points to.
type LinkState string

const (
	LinkRepo    LinkState = "repo"
	LinkMissing LinkState = "missing"
	LinkNotRepo LinkState = "not-repo"
)

// LinkedRepo is a repo outside root that the run links to. It is not part of the key.
type LinkedRepo struct {
	Path  string // the link as Links gives it: absolute, symlinks not resolved
	Top   string // the folder of the linked checkout as the link reaches it; "" when the sub folder goes through a symlink, or State is not LinkRepo
	Root  string // the real toplevel; git runs here
	Repo  string // repoName(Root)
	Named bool   // true when Repo comes from origin
	Head  string // HEAD commit; "" when the repo has no commit
	Tree  string // the tree ID of the working tree
	Clean bool   // Tree equals HEAD^{tree}
	State LinkState
	// Ignored is as Input.Ignored, for the root of the linked repo.
	Ignored map[string]string
}

// content identifies the files of the repo that a run reads: the tree ID, and a hash of the ignored files when there are some.
func (l LinkedRepo) content() string {
	if len(l.Ignored) == 0 {
		return l.Tree
	}
	b, _ := json.Marshal(l.Ignored)
	sum := sha256.Sum256(b)
	return l.Tree + "+" + hex.EncodeToString(sum[:])
}

// Key is the sha256 of the fields that make a result the same. Root, Head and Clean stay out:
// the key must not change with the folder, or after a commit of the same tree.
func (i Input) Key() string {
	b, _ := json.Marshal(struct {
		V          int                      `json:"v"`
		Dir        string                   `json:"dir"`
		Argv       []string                 `json:"argv"`
		Repo       string                   `json:"repo"`
		Tree       string                   `json:"tree"`
		Toolchains []checks.VerifyToolchain `json:"toolchains"`
		Locks      map[string]string        `json:"locks"`
		Links      map[string]string        `json:"links"`
		Ignored    map[string]string        `json:"ignored,omitempty"`
		Env        map[string]string        `json:"env"`
		Full       bool                     `json:"full"`
	}{1, i.Dir, i.Argv, i.Repo, i.Tree, i.Toolchains, i.Locks, i.Links, i.Ignored, i.Env, i.Full})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Globals is the key of the inputs that are the same for each test unit: all but the tree and the command.
// The test map selection puts it in each unit key.
func (i Input) Globals() string {
	i.Tree, i.Argv, i.Full = "", nil, false
	return i.Key()
}

var lockFiles = []string{"go.sum", "Package.resolved", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb", //nolint:gochecknoglobals // a fixed table that no code changes
	"Cargo.lock", "poetry.lock", "uv.lock", "Gemfile.lock", "Podfile.lock"}

// ignoredNames are the manifests and lock files that change a run. The asker sends them when git ignores them.
var ignoredNames = append([]string{"go.mod", "go.work", "go.work.sum", "package.json", "Package.swift"}, lockFiles...) //nolint:gochecknoglobals // a fixed table that no code changes

// Keyer makes the Input of a request.
type Keyer struct {
	git   Git
	tools *Toolchains
	tmp   string
	// Settings gives the Verify settings of a repo. nil: no settings.
	Settings func(ctx context.Context, repo string) checks.VerifyRepoSettings
}

// NewKeyer makes a keyer. tmp holds the temp index files. tools can be nil.
func NewKeyer(git Git, tools *Toolchains, tmp string) *Keyer {
	return &Keyer{git: git, tools: tools, tmp: tmp}
}

// Input reads the repo state of req.Dir. envNames are the env vars that the key covers.
func (k *Keyer) Input(ctx context.Context, req checks.VerifyRequest, envNames []string) (Input, error) {
	dir, err := filepath.Abs(req.Dir)
	if err != nil {
		return Input{}, err
	}
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	root, err := k.git.Run(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil || root == "" {
		return Input{}, &NotRepoError{Dir: req.Dir}
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return Input{}, &NotRepoError{Dir: req.Dir}
	}
	in := Input{Root: filepath.Clean(filepath.FromSlash(root)), Dir: filepath.ToSlash(rel), Argv: slices.Clone(req.Argv), Full: true}
	in.Repo = k.repoName(ctx, root)
	var settings checks.VerifyRepoSettings
	if k.Settings != nil {
		settings = k.Settings(ctx, in.Repo)
	}
	var headTree string
	if out, err := k.git.Run(ctx, root, nil, "rev-parse", "HEAD", "HEAD^{tree}"); err == nil {
		in.Head, headTree, _ = strings.Cut(out, "\n")
	}
	if in.Tree, err = k.treeID(ctx, root); err != nil {
		return Input{}, err
	}
	in.Clean = headTree != "" && in.Tree == headTree
	if out, err := k.git.Run(ctx, root, nil, "branch", "--show-current"); err == nil {
		in.Branch = strings.TrimSpace(out)
	}
	in.OS = settings.OS
	if k.tools != nil {
		in.Toolchains = acrossOS(k.tools.For(ctx, root, dir, req.Env, settingsPins(settings)...), in.OS, req.Env)
	}
	in.Locks = k.locks(ctx, root, dir)
	if in.Ignored, err = k.ignored(ctx, root, dir); err != nil {
		return Input{}, err
	}
	if in.Links, in.Linked, err = k.links(ctx, root, dir, settings.Links); err != nil {
		return Input{}, err
	}
	in.Env = envHashes(req.Env, envNames)
	return in, nil
}

// envHashes gives the hash of each named env var, "" for one that is not set.
func envHashes(env map[string]string, names []string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		v, ok := env[n]
		if !ok {
			out[n] = ""
			continue
		}
		sum := sha256.Sum256([]byte(v))
		out[n] = hex.EncodeToString(sum[:])
	}
	return out
}

// acrossOS makes the toolchains the same on all systems of the list, when this machine is in it.
// A Go build for a set GOOS or GOARCH keeps its target.
func acrossOS(ts []checks.VerifyToolchain, oses []string, env map[string]string) []checks.VerifyToolchain {
	if !slices.Contains(oses, checks.VerifyOSName(runtime.GOOS)) {
		return ts
	}
	cross := slices.ContainsFunc(crossEnv, func(n string) bool { return goEnv(env, n, "") != "" })
	for i, t := range ts {
		switch {
		case t.Name == "daemon":
			ts[i].Version = strings.Join(oses, ",")
		case t.Name == "go" && (t.Source == "go.mod" || t.Source == "go.work") && !cross:
			ts[i].Version, _, _ = strings.Cut(t.Version, " ")
		}
	}
	return ts
}

// settingsPins reads the pins of the repo settings. It skips a pin that does not parse.
func settingsPins(s checks.VerifyRepoSettings) []checks.VerifyToolchain {
	var out []checks.VerifyToolchain
	for _, p := range s.Pins {
		if t, err := checks.ParseVerifyPin(p); err == nil {
			out = append(out, t)
		}
	}
	return out
}

func (k *Keyer) repoName(ctx context.Context, root string) string {
	if repo, ok := k.origin(ctx, root); ok {
		return repo
	}
	return filepath.Base(root)
}

// origin gives the owner/name of origin. ok is false when there is no origin or it does not parse.
func (k *Keyer) origin(ctx context.Context, root string) (repo string, ok bool) {
	out, err := k.git.Run(ctx, root, nil, "remote", "get-url", "origin")
	if err != nil {
		return "", false
	}
	return gitremote.ParseRemote(out)
}

// treeID gives the tree ID of the working tree of root. It adds all files to a copy of the index, so the real index stays as it is.
// A file that .gitignore names is not in the tree.
func (k *Keyer) treeID(ctx context.Context, root string) (string, error) {
	if err := os.MkdirAll(k.tmp, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(k.tmp, "index-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	f.Close()
	defer os.Remove(tmp)
	idx, err := k.git.Run(ctx, root, nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(idx) {
		idx = filepath.Join(root, idx)
	}
	if err := copyFile(idx, tmp); err != nil {
		// No index yet: git makes a new one in the temp file.
		if !os.IsNotExist(err) {
			return "", err
		}
		os.Remove(tmp)
	} else if st, err := os.Stat(idx); err == nil {
		// Git finds a racy file (edited in the second of the index write) from the mtime of the index.
		// The copy keeps the mtime, or an edit with the same size could look unchanged.
		_ = os.Chtimes(tmp, st.ModTime(), st.ModTime())
	}
	env := []string{"GIT_INDEX_FILE=" + tmp}
	if _, err := k.git.Run(ctx, root, env, "add", "-A"); err != nil {
		return "", fmt.Errorf("Cannot read the working tree: %w", err) //nolint:staticcheck // a person reads the text
	}
	return k.git.Run(ctx, root, env, "write-tree")
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// locks gives the blob ID of each lock file in root and dir.
func (k *Keyer) locks(ctx context.Context, root, dir string) map[string]string {
	var paths []string
	for _, d := range uniq(dir, root) {
		for _, n := range lockFiles {
			if st, err := os.Stat(filepath.Join(d, n)); err == nil && st.Mode().IsRegular() {
				r, _ := filepath.Rel(root, filepath.Join(d, n))
				paths = append(paths, filepath.ToSlash(r))
			}
		}
	}
	out := map[string]string{}
	if len(paths) == 0 {
		return out
	}
	res, err := k.git.Run(ctx, root, nil, append([]string{"hash-object", "--"}, paths...)...)
	if ids := strings.Split(res, "\n"); err == nil && len(ids) == len(paths) {
		for i, p := range paths {
			out[p] = ids[i]
		}
	}
	return out
}

// ignored gives the blob ID of each file that git ignores and does not track, and that the build reads: a file of
// ignoredNames in root and dir, and a Go file in a folder with a tracked Go file. The tree ID does not cover such a file.
func (k *Keyer) ignored(ctx context.Context, root, dir string) (map[string]string, error) {
	var paths []string
	for _, d := range uniq(dir, root) {
		for _, n := range ignoredNames {
			if st, err := os.Lstat(filepath.Join(d, n)); err == nil && st.Mode().IsRegular() {
				r, _ := filepath.Rel(root, filepath.Join(d, n))
				paths = append(paths, filepath.ToSlash(r))
			}
		}
	}
	loose, err := k.looseGoFiles(ctx, root)
	if err != nil {
		return nil, err
	}
	if paths = append(paths, loose...); len(paths) == 0 {
		return nil, nil
	}
	literal := []string{"GIT_LITERAL_PATHSPECS=1"}
	res, err := k.git.Run(ctx, root, literal, append([]string{"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	var hit []string
	for _, p := range strings.Split(res, "\x00") {
		if p != "" {
			hit = append(hit, p)
		}
	}
	if len(hit) == 0 {
		return nil, nil
	}
	res, err = k.git.Run(ctx, root, nil, append([]string{"hash-object", "--"}, hit...)...)
	if err != nil {
		return nil, err
	}
	ids := strings.Split(res, "\n")
	if len(ids) != len(hit) {
		return nil, errors.New("Cannot read the ignored files.") //nolint:staticcheck // a person reads the text
	}
	out := make(map[string]string, len(hit))
	for i, p := range hit {
		out[p] = ids[i]
	}
	return out, nil
}

// looseGoFiles gives the Go files that git does not track, in the folders of root that have a tracked Go file.
func (k *Keyer) looseGoFiles(ctx context.Context, root string) ([]string, error) {
	res, err := k.git.Run(ctx, root, nil, "ls-files", "-z", "--", "*.go")
	if err != nil {
		return nil, err
	}
	tracked, folders := map[string]bool{}, map[string]bool{}
	for p := range strings.SplitSeq(res, "\x00") {
		if p != "" {
			tracked[p], folders[path.Dir(p)] = true, true
		}
	}
	var loose []string
	for d := range folders {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(d)))
		if err != nil {
			continue // the working tree does not have the folder
		}
		for _, e := range entries {
			if p := path.Join(d, e.Name()); e.Type().IsRegular() && strings.HasSuffix(p, ".go") && !tracked[p] {
				loose = append(loose, p)
			}
		}
	}
	return loose, nil
}

// links gives the content of each repo that root or dir link to. A path that is not a repo gets a hash of its files and mtimes.
// extra are the links of the repo settings. It also gives one LinkedRepo for each Top (for a path with no Top, one for each path).
func (k *Keyer) links(ctx context.Context, root, dir string, extra []string) (map[string]string, []LinkedRepo, error) {
	out := map[string]string{}
	var linked []LinkedRepo
	seen := map[string]bool{}
	add := func(id string, l LinkedRepo) {
		if !seen[id] {
			seen[id] = true
			linked = append(linked, l)
		}
	}
	paths, unresolved, err := k.linkPaths(ctx, root, dir, extra)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range paths {
		if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
			continue // inside the repo: the tree covers it
		}
		if _, err := os.Stat(p); err != nil || unresolved[p] {
			out[p] = "missing"
			add("path:"+p, LinkedRepo{Path: p, State: LinkMissing})
			continue
		}
		top, err := k.git.Run(ctx, p, nil, "rev-parse", "--show-toplevel")
		if err != nil || top == "" {
			out[p] = fileListHash(p)
			add("path:"+p, LinkedRepo{Path: p, State: LinkNotRepo})
			continue
		}
		l, err := k.linkedRepo(ctx, p, top)
		if err != nil {
			return nil, nil, err
		}
		out[l.Repo] = l.content()
		if l.Top != "" {
			add("top:"+l.Top, l)
		} else {
			add("path:"+p, l)
		}
	}
	return out, linked, nil
}

// linkPaths gives the link paths of dir, of root and of extra. unresolved marks an extra entry with no folder.
func (k *Keyer) linkPaths(ctx context.Context, root, dir string, extra []string) (paths []string, unresolved map[string]bool, err error) {
	for _, d := range uniq(dir, root) {
		l, err := Links(d)
		if err != nil {
			return nil, nil, err
		}
		paths = append(paths, l...)
	}
	unresolved = map[string]bool{}
	for _, e := range extra {
		p, found := k.resolveExtra(ctx, root, strings.TrimSpace(e))
		if p == "" || slices.Contains(paths, p) {
			continue
		}
		paths = append(paths, p)
		if !found {
			unresolved[p] = true
		}
	}
	return paths, unresolved, nil
}

// linkedRepo gives the state of the repo at top, which the link p reaches.
func (k *Keyer) linkedRepo(ctx context.Context, p, top string) (LinkedRepo, error) {
	id, err := k.treeID(ctx, top)
	if err != nil {
		return LinkedRepo{}, err
	}
	l := LinkedRepo{Path: p, Root: filepath.Clean(filepath.FromSlash(top)), Tree: id, State: LinkRepo}
	if l.Repo, l.Named = k.origin(ctx, top); !l.Named {
		l.Repo = filepath.Base(top)
	}
	if l.Top, err = linkTop(p, l.Root); err != nil {
		l.Top = ""
	}
	var headTree string
	if res, err := k.git.Run(ctx, top, nil, "rev-parse", "HEAD", "HEAD^{tree}"); err == nil {
		l.Head, headTree, _ = strings.Cut(res, "\n")
	}
	l.Clean = headTree != "" && id == headTree
	l.Ignored, err = k.ignored(ctx, l.Root, l.Root)
	return l, err
}

// resolveExtra gives the path of a link of the repo settings. An owner/name entry is a folder one or two levels above root
// with that origin. found is false when there is none: the path is then the first guess, and it stays missing.
func (k *Keyer) resolveExtra(ctx context.Context, root, entry string) (path string, found bool) {
	if entry == "" {
		return "", false
	}
	if strings.HasPrefix(entry, ".") {
		return filepath.Join(root, entry), true
	}
	_, name, ok := strings.Cut(entry, "/")
	if !ok || name == "" {
		return "", false
	}
	first := filepath.Join(filepath.Dir(root), name)
	for _, c := range []string{first, filepath.Join(filepath.Dir(filepath.Dir(root)), name)} {
		real, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		if top, err := k.git.Run(ctx, c, nil, "rev-parse", "--show-toplevel"); err != nil || filepath.Clean(top) != real {
			continue
		}
		if repo, ok := k.origin(ctx, c); ok && strings.EqualFold(repo, entry) {
			return c, true
		}
	}
	return first, false
}

// linkTop gives the folder of the linked checkout as path reaches it: path less its sub folder in the repo at root.
func linkTop(path, root string) (string, error) {
	errLink := errors.New("the link goes through a symlink in its repo")
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	sub, err := filepath.Rel(root, resolved)
	if err != nil || sub == ".." || strings.HasPrefix(sub, ".."+string(filepath.Separator)) {
		return "", errLink
	}
	if sub == "." {
		return path, nil
	}
	top, ok := strings.CutSuffix(path, string(filepath.Separator)+sub)
	if !ok || top == "" {
		return "", errLink
	}
	return top, nil
}

// fileListHash hashes the paths, sizes and mtimes of the files under dir. It skips .git and gives up after 50000 files.
func fileListHash(dir string) string {
	h := sha256.New()
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			if n++; n > 50000 {
				return filepath.SkipAll
			}
			if info, err := d.Info(); err == nil {
				r, _ := filepath.Rel(dir, p)
				fmt.Fprintf(h, "%s\x00%d\x00%d\n", r, info.Size(), info.ModTime().UnixNano())
			}
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}
