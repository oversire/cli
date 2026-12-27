package verify

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
)

const (
	refKeep    = 24 * time.Hour
	slotKeep   = 14 * 24 * time.Hour
	refLockAge = 10 * time.Minute
	filesWait  = 2 * time.Minute // how long a run waits for its files
	maxGitBody = 4 << 30
	slotMarker = ".oversire-slot" // in the slot root of a run with links: one line "<path> <owner>/<name>" for each checkout
)

var (
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	hexRe     = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	idRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// updateHook refuses each ref outside the hidden namespace.
const updateHook = `#!/bin/sh
case "$1" in
refs/oversire/verify/*) exit 0 ;;
esac
echo "Only refs/oversire/verify/* is allowed here." >&2
exit 1
`

// Target is the machine side of a placed run. It has the git route, the route that takes a run and the route that takes the files.
// <dir>/repos/<owner>/<name>.git are the mirror checkouts (bare). <dir>/slots/<owner>/<name>/<n> are the folders of the runs.
// A run with linked repos uses the slot root <dir>/slots/<owner>/<name>/w<n>, with one checkout for each repo.
type Target struct {
	dir   string
	b     *Broker
	git   Git
	log   *slog.Logger
	clock func() time.Time
	// FilesWait is how long a run waits for its files. 0 is two minutes.
	FilesWait time.Duration
	// InstallTimeout is the limit for the install of the pins of a run. 0 is five minutes.
	InstallTimeout time.Duration
	// DepsTimeout is the limit for each install of the project packages and for the prepare command. 0 is 10 min.
	DepsTimeout time.Duration
	maxGitBody  int64

	mu      sync.Mutex
	inUse   map[string]bool
	uploads map[string]*upload // by uploadKey
	mirrors map[string]*sync.Mutex
}

// checkoutPart is one checkout in a slot: the main repo or one linked repo.
type checkoutPart struct {
	repo   string // owner/name
	mirror string // t.repoDir(owner, name)
	path   string // slash path in the slot; "." for the main repo of a run with no links
	head   string
	up     *upload // nil: no files
	// base is the default branch of the requester and baseHead its tip. Both are "" for a repo with no default branch.
	base, baseHead string
}

// uploadKey is the key of an upload in t.uploads: link 0 is the main repo.
func uploadKey(id string, link int) string {
	if link == 0 {
		return id
	}
	return id + "#" + strconv.Itoa(link)
}

// lockMirror holds the worktree changes of one mirror. Two slots can link the same repo.
func (t *Target) lockMirror(mirror string) (unlock func()) {
	t.mu.Lock()
	m := t.mirrors[mirror]
	if m == nil {
		m = &sync.Mutex{}
		t.mirrors[mirror] = m
	}
	t.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// upload is the tar of the files of one run.
type upload struct {
	requester string
	path      string
	ready     chan struct{}
	err       error
}

func NewTarget(dir string, b *Broker, git Git, log *slog.Logger) *Target {
	if log == nil {
		log = slog.Default()
	}
	return &Target{dir: dir, b: b, git: git, log: log, clock: b.clock, maxGitBody: maxGitBody, inUse: map[string]bool{}, uploads: map[string]*upload{},
		mirrors: map[string]*sync.Mutex{}}
}

func (t *Target) repoDir(owner, name string) string {
	return filepath.Join(t.dir, "repos", owner, name+".git")
}

// Takes tells if this machine takes runs from other machines.
func (t *Target) Takes() bool { return t.b.o.TakeRemote != nil && t.b.o.TakeRemote() }

// Log is the log of the target.
func (t *Target) Log() *slog.Logger { return t.log }

// MaxPush is the most of a push that the git route takes.
func (t *Target) MaxPush() int64 { return t.maxGitBody }

// GitRepoPath gives the owner and the name of the path of the git route: <owner>/<name>.git/<file>.
func GitRepoPath(p string) (owner, name string, ok bool) {
	parts := strings.SplitN(p, "/", 3)
	if len(parts) < 3 || !segmentRe.MatchString(parts[0]) || !strings.HasSuffix(parts[1], ".git") || !segmentRe.MatchString(strings.TrimSuffix(parts[1], ".git")) {
		return "", "", false
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), true
}

// GitEnv is the env of git http-backend for the mirrors. user is the machine of the caller.
func (t *Target) GitEnv(user string) []string {
	return []string{"GIT_PROJECT_ROOT=" + filepath.Join(t.dir, "repos"), "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"HOME=" + t.dir, "REMOTE_USER=" + user}
}

// SpoolPush copies the body of a chunked push to a temp file, because CGI needs a Content-Length. cleanup deletes the file.
func (t *Target) SpoolPush(body io.Reader) (f *os.File, size int64, cleanup func(), err error) {
	dir := filepath.Join(t.dir, "uploads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, nil, err
	}
	f, err = os.CreateTemp(dir, "push-*.pack")
	if err != nil {
		return nil, 0, nil, err
	}
	cleanup = func() {
		f.Close()
		os.Remove(f.Name())
	}
	size, err = io.Copy(f, body)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return f, size, cleanup, nil
}

// EnsureRepo makes the bare repo of a mirror at the first call, with the receive switch and the update hook.
func (t *Target) EnsureRepo(ctx context.Context, owner, name string) error {
	repo := t.repoDir(owner, name)
	t.mu.Lock()
	defer t.mu.Unlock()
	// The hook is the last step. A repo without it is not complete.
	hook := filepath.Join(repo, "hooks", "update")
	if _, err := os.Stat(hook); err == nil {
		return nil
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		return err
	}
	if _, err := t.git.Run(ctx, repo, nil, "init", "--bare", "--quiet", "."); err != nil {
		return err
	}
	if _, err := t.git.Run(ctx, repo, nil, "config", "http.receivepack", "true"); err != nil {
		return err
	}
	return config.WriteFile(hook, []byte(updateHook), 0o700)
}

// Take takes a run that the machine requester placed here. The text of a refusal goes to that machine.
func (t *Target) Take(ctx context.Context, rem checks.VerifyRemote, requester string) (checks.VerifyRun, error) {
	run := rem.Run
	if !hexRe.MatchString(rem.Head) || !hexRe.MatchString(run.Key) || !idRe.MatchString(run.ID) || len(rem.Argv) == 0 || rem.Argv[0] == "" || run.Repo == "" {
		return checks.VerifyRun{}, app.Refuse(app.Invalid, "The run is not valid.")
	}
	if !validLinks(rem) {
		return checks.VerifyRun{}, app.Refuse(app.Invalid, "The links are not valid.")
	}
	run.Requester = requester
	parts := t.checkoutParts(rem)
	argv, env, note, err := t.admit(ctx, rem, run, parts)
	if err != nil {
		return checks.VerifyRun{}, app.Refuse(app.Conflict, "%s", err.Error())
	}
	release, ok := t.b.queue.TryAcquire()
	if !ok {
		return checks.VerifyRun{}, app.Refuse(app.Conflict, "%s", errNoFreeSlot.Error())
	}
	t.expectFiles(rem, run, parts)
	for i, p := range parts {
		ref := partRef(run.Key, i)
		t.touchRef(p.repo, ref)
		t.touchRef(p.repo, baseRef(ref))
	}
	rel := subFolder(run.Dir)
	prep := t.prepare(run, rel, parts, strings.TrimSpace(rem.Prepare), rem.Fresh)
	if err := t.b.Accept(ctx, run, argv, env, rel, note, release, prep); err != nil {
		release()
		return checks.VerifyRun{}, err
	}
	got, _ := t.b.Get(ctx, run.ID)
	return got.Summary(), nil
}

// checkoutParts gives the checkouts of a run: the main repo, then each link.
func (t *Target) checkoutParts(rem checks.VerifyRemote) []checkoutPart {
	owner, name := repoPath(rem.Run.Repo)
	parts := []checkoutPart{{repo: owner + "/" + name, mirror: t.repoDir(owner, name), path: cmp.Or(rem.Path, "."), head: rem.Head, base: rem.Base, baseHead: rem.BaseHead}}
	for _, ln := range rem.Links {
		lo, lname := repoPath(ln.Repo)
		parts = append(parts, checkoutPart{repo: lo + "/" + lname, mirror: t.repoDir(lo, lname), path: ln.Path, head: ln.Head, base: ln.Base, baseHead: ln.BaseHead})
	}
	return parts
}

// partRef is the hidden ref of checkout i of a run: 0 is the main repo.
func partRef(key string, i int) string {
	if i == 0 {
		return hiddenPrefix + key
	}
	return linkRef(key, i)
}

// admit checks that this machine can take the run, and installs its pins. argv, env and note are those of Accept.
// The text of an error goes to the asker.
func (t *Target) admit(ctx context.Context, rem checks.VerifyRemote, run checks.VerifyRun, parts []checkoutPart) (argv, env []string, note string, err error) {
	if !t.Takes() {
		return nil, nil, "", errNoFreeSlot
	}
	if why := t.b.makeRoom(ctx); why != "" {
		return nil, nil, "", errors.New(why)
	}
	if missing, _ := missingToolchains(t.b.Toolchains(ctx), run.Toolchains, t.b.Installs(ctx)); len(missing) > 0 {
		return nil, nil, "", errors.New("The toolchain differs: " + toolchainList(missing) + ".")
	}
	if env, err = t.remoteRunEnv(rem.Env); err != nil {
		return nil, nil, "", err
	}
	if err := t.hasCommits(ctx, run.Key, parts); err != nil {
		return nil, nil, "", err
	}
	// The install comes before Accept: a failure leaves no record here, and the requester runs the command.
	if err := t.b.ensurePins(ctx, run, cmp.Or(t.InstallTimeout, installTimeout)); err != nil {
		return nil, nil, "", err
	}
	// The broker puts the pins in the env of the run. This call refuses a pin that is gone now, while the requester can still run the command.
	pinned, err := t.b.pinnedEnv(ctx, run.Toolchains, env)
	if err != nil {
		return nil, nil, "", errors.New("The toolchain differs: " + err.Error())
	}
	// The check needs the PATH of the pins. The run puts the pins in its own env again.
	argv, note, err = resolveTool(rem.Argv, pinned, t.b.o.Machine)
	return argv, env, note, err
}

// remoteRunEnv is the env of the daemon with the vars of the asker. They can only be vars that the key covers.
func (t *Target) remoteRunEnv(vars map[string]string) ([]string, error) {
	names := t.b.envNames()
	env := os.Environ()
	for _, k := range slices.Sorted(mapKeys(vars)) {
		if !slices.Contains(names, k) && !slices.Contains(crossEnv, k) {
			return nil, errors.New("The env differs.") //nolint:staticcheck // a person reads the text
		}
		env = append(env, k+"="+vars[k])
	}
	return env, nil
}

// hasCommits checks that the mirrors have the commit and the base of each checkout of the run.
func (t *Target) hasCommits(ctx context.Context, key string, parts []checkoutPart) error {
	for i, p := range parts {
		ref, of := partRef(key, i), ""
		if i > 0 {
			of = " of the link " + p.path
		}
		if id, err := t.git.Run(ctx, p.mirror, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil || id != p.head {
			return errors.New("The commit" + of + " is not on this machine.")
		}
		if !t.hasBase(ctx, p.mirror, ref, p.base, p.baseHead) {
			return errors.New("The base commit" + of + " is not on this machine.")
		}
	}
	return nil
}

// expectFiles registers an upload for each checkout that gets files.
func (t *Target) expectFiles(rem checks.VerifyRemote, run checks.VerifyRun, parts []checkoutPart) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range parts {
		if i == 0 && rem.Files || i > 0 && rem.Links[i-1].Files {
			parts[i].up = &upload{requester: run.Requester, ready: make(chan struct{})}
			t.uploads[uploadKey(run.ID, i)] = parts[i].up
		}
	}
}

// resolveTool checks that the command can start with the PATH of env. A bare name must be in the PATH.
// An absolute path that cannot run maps to the file of the same name in the PATH, and note tells it.
// A relative path with a slash stays: proc.Tree checks it in the folder of the run.
func resolveTool(argv, env []string, machine string) (out []string, note string, err error) {
	name := argv[0]
	pathEnv := proc.EnvValue(env, "PATH")
	missing := func(n string) error { return fmt.Errorf("The command %s is not on %s.", n, machine) } //nolint:staticcheck // a person reads the text
	switch {
	case !strings.ContainsAny(name, "/"+string(filepath.Separator)):
		if _, err := proc.LookPathIn(name, pathEnv); err != nil {
			return nil, "", missing(name)
		}
	case filepath.IsAbs(name):
		if exit, _ := (proc.Spec{Argv: argv}).Check(); exit == 0 {
			break
		}
		base := filepath.Base(name)
		found, err := proc.LookPathIn(base, pathEnv)
		if err != nil {
			return nil, "", missing(base)
		}
		out = slices.Clone(argv)
		out[0] = found
		return out, fmt.Sprintf("oversire: %s is not on %s. The run uses %s.", name, machine, found), nil
	}
	return argv, "", nil
}

// hasBase checks the base of a repo of a run: a valid branch name, and the tip on the base ref of ref. A run with no base passes.
func (t *Target) hasBase(ctx context.Context, mirror, ref, base, baseHead string) bool {
	if base == "" && baseHead == "" {
		return true
	}
	if base == "" || !hexRe.MatchString(baseHead) {
		return false
	}
	if _, err := t.git.Run(ctx, mirror, nil, "check-ref-format", "refs/heads/"+base); err != nil {
		return false
	}
	id, err := t.git.Run(ctx, mirror, nil, "rev-parse", "--verify", "--quiet", baseRef(ref)+"^{commit}")
	return err == nil && id == baseHead
}

// setRefs points refs/heads/<base> and refs/remotes/origin/<base> of the mirror at the base tip of the requester, and
// refs/tags at the tags that came with ref. The slots of one mirror share these refs: the last run wins.
func (t *Target) setRefs(ctx context.Context, p checkoutPart, ref string) error {
	unlock := t.lockMirror(p.mirror)
	defer unlock()
	set := map[string]string{}
	if p.base != "" {
		set["refs/heads/"+p.base], set["refs/remotes/origin/"+p.base] = p.baseHead, p.baseHead
	}
	tags, err := t.git.Run(ctx, p.mirror, nil, "for-each-ref", "--format=%(refname)", tagPrefix(ref))
	if err != nil {
		return err
	}
	for _, tag := range strings.Fields(tags) {
		set["refs/tags/"+strings.TrimPrefix(tag, tagPrefix(ref))] = tag
	}
	for name, to := range set {
		if err := t.dropRefLock(p.mirror, name, t.clock()); err != nil {
			return err
		}
		if _, err := t.git.Run(ctx, p.mirror, nil, "update-ref", name, to); err != nil {
			return err
		}
	}
	return nil
}

// dropRefLock removes the lock of a ref that a dead git left. A young lock can be of a git gc that runs.
func (t *Target) dropRefLock(mirror, ref string, now time.Time) error {
	lock := filepath.Join(mirror, filepath.FromSlash(ref)+".lock")
	st, err := os.Stat(lock)
	if errors.Is(err, os.ErrNotExist) || err == nil && now.Sub(st.ModTime()) <= refLockAge {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Remove(lock)
}

// dropSlotLocks removes the locks of the checkout in a slot. Only one run has the slot, so no live git holds them.
func (t *Target) dropSlotLocks(ctx context.Context, slot string) error {
	dir, err := t.git.Run(ctx, slot, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	for _, name := range []string{"index.lock", "HEAD.lock"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// validLinks checks the slot paths and the repos of a run with links. A run with no links must have no Path.
func validLinks(rem checks.VerifyRemote) bool {
	if len(rem.Links) == 0 {
		return rem.Path == ""
	}
	cleanPath := func(p string) bool { return p != "." && p == path.Clean(p) && tarPath(p) == nil }
	if len(rem.Links) > maxLinks || !cleanPath(rem.Path) {
		return false
	}
	paths := []string{rem.Path}
	for _, ln := range rem.Links {
		if !validRepoPath(ln.Repo) || !hexRe.MatchString(ln.Head) || !cleanPath(ln.Path) {
			return false
		}
		paths = append(paths, ln.Path)
	}
	_, _, found := overlapping(paths)
	return !found
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// PutFiles takes the tar of the files that are not in the commit of a run of requester. link 0 is the main repo,
// n is the linked repo n.
func (t *Target) PutFiles(id string, link int, requester string, src io.Reader) error {
	t.mu.Lock()
	up := t.uploads[uploadKey(id, link)]
	t.mu.Unlock()
	if up == nil || up.path != "" || up.requester != requester {
		return app.Refuse(app.NotFound, "The run does not wait for files.")
	}
	fail := func(err error) {
		up.err = err
		close(up.ready)
	}
	if err := os.MkdirAll(filepath.Join(t.dir, "uploads"), 0o700); err != nil {
		fail(err)
		return err
	}
	f, err := os.CreateTemp(filepath.Join(t.dir, "uploads"), "files-*.tar")
	if err != nil {
		fail(err)
		return err
	}
	_, err = io.Copy(f, src)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = checkTar(f)
	}
	f.Close()
	if err != nil {
		os.Remove(f.Name())
		fail(err)
		return app.Refuse(app.Invalid, "%s", err.Error())
	}
	up.path = f.Name()
	close(up.ready)
	return nil
}

// tarPath checks a name of the tar: relative, inside the folder, not in .git.
func tarPath(name string) error {
	clean := path.Clean(name)
	if name == "" || path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsRune(name, 0) {
		return fmt.Errorf("The path %q is not allowed.", name) //nolint:staticcheck // a person reads the text
	}
	for _, seg := range strings.Split(clean, "/") {
		if strings.EqualFold(seg, ".git") {
			return fmt.Errorf("The path %q is not allowed.", name) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// checkTar reads all headers of a tar and refuses a bad path, a bad link or a type that is not a file, a folder or a link.
func checkTar(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("The tar is not valid: %v", err) //nolint:staticcheck // a person reads the text
		}
		if h.Name == deletedList {
			list, err := io.ReadAll(io.LimitReader(tr, 64<<20))
			if err != nil {
				return err
			}
			for _, p := range strings.Split(string(list), "\n") {
				if p != "" {
					if err := tarPath(p); err != nil {
						return err
					}
				}
			}
			continue
		}
		if err := tarPath(h.Name); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir:
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) || strings.HasPrefix(path.Join(path.Dir(h.Name), h.Linkname), "..") {
				return fmt.Errorf("The link %q is not allowed.", h.Name) //nolint:staticcheck // a person reads the text
			}
		default:
			return fmt.Errorf("The entry %q has a type that is not allowed.", h.Name) //nolint:staticcheck // a person reads the text
		}
	}
}

// prepare gives the setup of the folder of a run: a slot, the commits, then the files. parts[0] is the main repo; the command runs in its folder.
// The Setup of the result installs the packages of each checkout, then runs the prepare command in the main checkout.
func (t *Target) prepare(run checks.VerifyRun, rel string, parts []checkoutPart, prepareCmd string, fresh bool) func(context.Context) (Prepared, error) {
	owner, name := repoPath(run.Repo)
	return func(ctx context.Context) (Prepared, error) {
		slot, free := t.takeSlot(owner, name, len(parts) > 1)
		cleanup := func() { t.leaveSlot(slot, free, run.ID, parts) }
		dirs, err := t.checkoutAll(ctx, run.Key, slot, rel, parts)
		if err != nil {
			cleanup()
			return Prepared{}, fmt.Errorf("Cannot set up the folder: %v", err) //nolint:staticcheck // a person reads the text
		}
		came, err := t.takeFiles(ctx, parts, dirs)
		if err != nil {
			cleanup()
			return Prepared{}, err
		}
		tmp, err := freshTmp(slot)
		if err != nil {
			cleanup()
			return Prepared{}, fmt.Errorf("Cannot set up the temporary folder: %v", err) //nolint:staticcheck // a person reads the text
		}
		t.markRun(owner + "/" + name)
		p := Prepared{Dir: dirs[0], Cleanup: cleanup, Setup: t.setup(run, parts, dirs, rel, prepareCmd, fresh),
			Env: []string{"TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}} // TMP and TEMP are for Windows
		if len(came) > 0 {
			p.Note = "oversire: the ignored files " + shortList(came) + " came with the run."
		}
		return p, nil
	}
}

// shortList joins the names. It gives the first five and the number of the others.
func shortList(names []string) string {
	const most = 5
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:most], ", ") + " and " + strconv.Itoa(len(names)-most) + " more"
}

// leaveSlot ends the use of the slot of run id, and removes its uploads.
func (t *Target) leaveSlot(slot string, free func(), id string, parts []checkoutPart) {
	// The slot stays taken until its app bundles are gone. Thus no next run builds in the slot during the removal.
	paths, err := dropAppBundles(slot)
	switch {
	case err != nil:
		t.log.Warn("verify: cannot remove the app bundles from the slot", "slot", slot, "paths", paths, "err", err)
	case len(paths) > 0:
		t.log.Info("verify: removed app bundles from the slot", "slot", slot, "paths", paths)
	}
	if err := removeTmp(slotTmp(slot)); err != nil {
		t.log.Warn("verify: cannot remove the temporary folder of the slot", "slot", slot, "err", err)
	}
	free()
	t.mu.Lock()
	for i, p := range parts {
		if p.up != nil {
			delete(t.uploads, uploadKey(id, i))
		}
	}
	t.mu.Unlock()
	for _, p := range parts {
		if p.up != nil && p.up.path != "" {
			os.Remove(p.up.path)
		}
	}
}

// slotTmp gives the temporary folder of the runs in a slot. Each run of the slot gets the same path, because go test
// keys a cached result on it. The path is short: the path of a Unix socket has at most 104 bytes on macOS.
func slotTmp(slot string) string {
	sum := sha256.Sum256([]byte(slot))
	return filepath.Join(os.TempDir(), "ov-"+hex.EncodeToString(sum[:4]))
}

// freshTmp makes the temporary folder of a slot again, empty. Mkdir refuses a name that stays in use.
func freshTmp(slot string) (string, error) {
	dir := slotTmp(slot)
	if err := removeTmp(dir); err != nil {
		return "", err
	}
	return dir, os.Mkdir(dir, 0o700)
}

// removeTmp removes a temporary folder. It refuses a symlink, and Chmod refuses a folder of a different user.
func removeTmp(dir string) error {
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	// The module folders of go are read-only.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(path, 0o700) // RemoveAll gives the error
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// checkoutAll puts the commit of each part in its folder of the slot, and gives the folders.
func (t *Target) checkoutAll(ctx context.Context, key, slot, rel string, parts []checkoutPart) ([]string, error) {
	if len(parts) > 1 {
		if err := t.fitSlot(slot, parts); err != nil {
			return nil, err
		}
	}
	dirs := make([]string, len(parts))
	for i, p := range parts {
		dir, err := safeJoin(slot, p.path)
		if err == nil {
			err = t.setRefs(ctx, p, partRef(key, i))
		}
		if err == nil {
			err = t.dropCame(ctx, dir) // before the checkout: it puts back a file that is tracked now
		}
		if err == nil {
			err = t.checkout(ctx, p.mirror, dir, p.head)
		}
		if err != nil {
			return nil, err
		}
		dirs[i] = dir
	}
	// An ignored manifest of an old run must not stay in a warm slot.
	_, err := t.dropUntracked(ctx, dirs[0], rel)
	return dirs, err
}

// cameList is the file with the names of the ignored files that came into the checkout at dir with its last run.
// It is in the git folder of the checkout, so it goes away with the checkout.
func (t *Target) cameList(ctx context.Context, dir string) (string, error) {
	gitDir, err := t.git.Run(ctx, dir, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.FromSlash(gitDir), "oversire-came.json"), nil
}

// dropCame removes the ignored files that came with the last run in dir. git clean keeps them, and the asker can have removed one.
// A file that a prepare command made stays.
func (t *Target) dropCame(ctx context.Context, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return nil // no checkout yet
	}
	list, err := t.cameList(ctx, dir)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(list)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var names []string
	if err == nil {
		err = json.Unmarshal(b, &names)
	}
	if err != nil {
		return err
	}
	for _, n := range names {
		if tarPath(n) != nil || !plainFolder(dir, path.Dir(n)) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(n))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(list)
}

// keepCame writes the names for dropCame.
func (t *Target) keepCame(ctx context.Context, dir string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	list, err := t.cameList(ctx, dir)
	if err != nil {
		return err
	}
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return config.WriteFile(list, b, 0o600)
}

// takeFiles waits for the files of the asker and writes them. came gives the ignored files, those of a link with its path.
func (t *Target) takeFiles(ctx context.Context, parts []checkoutPart, dirs []string) (came []string, err error) {
	deadline := t.b.after(cmpDuration(t.FilesWait, filesWait))
	for i, p := range parts {
		if p.up == nil {
			continue
		}
		select {
		case <-p.up.ready:
		case <-deadline:
			return nil, errors.New("The files did not arrive.") //nolint:staticcheck // a person reads the text
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if p.up.err != nil {
			return nil, p.up.err
		}
		names, err := applyTar(p.up.path, dirs[i])
		if err = errors.Join(err, t.keepCame(ctx, dirs[i], names)); err != nil {
			return nil, fmt.Errorf("Cannot write the files: %v", err) //nolint:staticcheck // a person reads the text
		}
		for _, n := range names {
			if i > 0 {
				n = path.Join(p.path, n)
			}
			came = append(came, n)
		}
	}
	return came, nil
}

// setup gives the Setup of a run, or nil when it has nothing to install and no prepare command.
func (t *Target) setup(run checks.VerifyRun, parts []checkoutPart, dirs []string, rel, prepareCmd string, fresh bool) func(context.Context, []string, io.Writer) error {
	plan := func(path string) []DepsStep { return t.depsPlan(parts, dirs, rel, path) }
	if len(plan("")) == 0 && prepareCmd == "" {
		return nil
	}
	return func(ctx context.Context, env []string, out io.Writer) error {
		steps := plan(proc.EnvValue(env, "PATH"))
		if err := t.installDeps(ctx, run, steps, env, out); err != nil {
			return err
		}
		if prepareCmd == "" {
			return nil
		}
		var locks []string
		for _, s := range steps {
			h, _ := depsHash(s, run.Toolchains)
			locks = append(locks, h)
		}
		main := DepsStep{Dir: dirs[0], Repo: parts[0].repo, Manager: managerPrepare, Argv: []string{"sh", "-c", prepareCmd}}
		return t.runPrepare(ctx, run, main, locks, fresh, env, out)
	}
}

// subFolder cleans the folder of a command in its repo. "" is the root, also for a path that goes out of the repo.
func subFolder(dir string) string {
	rel := path.Clean(filepath.ToSlash(dir))
	if rel == "." || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
		return ""
	}
	return rel
}

// dropAppBundles removes each folder below root whose name ends in ".app". It gives the removed paths, relative to root.
// It does not follow a link, and it does not go into a ".app" folder, ".git", ".build" or "node_modules". A file or a
// link named "*.app" stays. A missing root is no error. It goes on after an error and gives the first one.
// Why each folder and not only the untracked ones: the slot is a build folder of the daemon. The next
// `checkout --detach --force` puts back a tracked file.
func dropAppBundles(root string) (removed []string, err error) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if !errors.Is(walkErr, fs.ErrNotExist) && err == nil {
				err = walkErr
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".app") {
			if rmErr := os.RemoveAll(p); rmErr != nil && err == nil {
				err = rmErr
			} else if rmErr == nil {
				rel, _ := filepath.Rel(root, p)
				removed = append(removed, rel)
			}
			return fs.SkipDir
		}
		if d.Name() == ".git" || d.Name() == ".build" || d.Name() == "node_modules" {
			return fs.SkipDir
		}
		return nil
	})
	return removed, err
}

// depsPlan gives the install steps of the checkouts of a run: the links by path, then the main repo.
// The main repo has a second set of steps in the folder of the command when that is not its root.
func (t *Target) depsPlan(parts []checkoutPart, dirs []string, rel, path string) []DepsStep {
	var steps []DepsStep
	links := make([]int, 0, len(parts))
	for i := 1; i < len(parts); i++ {
		links = append(links, i)
	}
	slices.SortFunc(links, func(a, b int) int { return strings.Compare(parts[a].path, parts[b].path) })
	for _, i := range links {
		steps = append(steps, detectDeps(dirs[i], "", parts[i].repo, path)...)
	}
	steps = append(steps, detectDeps(dirs[0], "", parts[0].repo, path)...)
	if sub := runDir(dirs[0], rel); sub != dirs[0] {
		steps = append(steps, detectDeps(sub, rel, parts[0].repo, path)...)
	}
	return steps
}

// takeSlot gives the first free slot folder of a repo. A run with links gets a slot root w<n>.
func (t *Target) takeSlot(owner, name string, linked bool) (dir string, free func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prefix := ""
	if linked {
		prefix = "w"
	}
	for n := 1; ; n++ {
		dir = filepath.Join(t.dir, "slots", owner, name, prefix+strconv.Itoa(n))
		if !t.inUse[dir] {
			t.inUse[dir] = true
			return dir, func() { t.mu.Lock(); delete(t.inUse, dir); t.mu.Unlock() }
		}
	}
}

// fitSlot keeps a slot root when its marker lists the same checkouts as parts. Else it removes the slot root and writes the new marker.
// The next worktree add prunes the stale worktree entries of the mirrors.
func (t *Target) fitSlot(slot string, parts []checkoutPart) error {
	lines := make([]string, len(parts))
	for i, p := range parts {
		lines[i] = p.path + " " + p.repo + "\n"
	}
	slices.Sort(lines)
	want := strings.Join(lines, "")
	marker := filepath.Join(slot, slotMarker)
	if got, err := os.ReadFile(marker); err == nil && string(got) == want {
		return nil
	}
	if err := os.RemoveAll(slot); err != nil {
		return err
	}
	return config.WriteFile(marker, []byte(want), 0o600)
}

// checkout puts the commit into the slot. Ignored files stay, so build folders stay warm. Other untracked files go.
func (t *Target) checkout(ctx context.Context, repo, slot, head string) error {
	if _, err := os.Stat(filepath.Join(slot, ".git")); err != nil {
		_ = os.RemoveAll(slot)
		if err := os.MkdirAll(filepath.Dir(slot), 0o700); err != nil {
			return err
		}
		unlock := t.lockMirror(repo)
		defer unlock()
		_, _ = t.git.Run(ctx, repo, nil, "worktree", "prune")
		_, err := t.git.Run(ctx, repo, nil, "worktree", "add", "--detach", "--force", slot, head)
		return err
	}
	if err := t.dropSlotLocks(ctx, slot); err != nil {
		return err
	}
	if _, err := t.git.Run(ctx, slot, nil, "checkout", "--detach", "--force", "--quiet", head); err != nil {
		return err
	}
	_, err := t.git.Run(ctx, slot, nil, "clean", "-fd", "--quiet")
	return err
}

// dropUntracked removes each file of ignoredNames in dir and in dir/rel that git does not track. It gives the removed paths.
// A stale ignored manifest of an old run stays after the checkout: git clean keeps ignored files.
func (t *Target) dropUntracked(ctx context.Context, dir, rel string) (dropped []string, err error) {
	var paths []string
	folders := []string{""}
	if rel != "" {
		folders = append(folders, rel)
	}
	for _, d := range folders {
		if d != "" && !plainFolder(dir, d) {
			continue
		}
		for _, n := range ignoredNames {
			if st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(d), n)); err == nil && !st.IsDir() {
				paths = append(paths, path.Join(d, n))
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	out, err := t.git.Run(ctx, dir, []string{"GIT_LITERAL_PATHSPECS=1"}, append([]string{"ls-files", "-z", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	for _, p := range strings.Split(out, "\x00") {
		tracked[p] = true
	}
	for _, p := range paths {
		if tracked[p] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(p))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return dropped, err
		}
		dropped = append(dropped, p)
	}
	return dropped, nil
}

// plainFolder tells that root/rel exists and no part of it is a symlink.
func plainFolder(root, rel string) bool {
	cur := root
	for _, seg := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, seg)
		if st, err := os.Lstat(cur); err != nil || !st.IsDir() {
			return false
		}
	}
	return true
}

// writeEntry writes the folder, the link or the file of a tar entry at dst. It skips each other type.
func writeEntry(dst string, h *tar.Header, content io.Reader) error {
	switch h.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(dst, 0o755)
	case tar.TypeSymlink:
		_ = os.Remove(dst)
		return os.Symlink(h.Linkname, dst)
	case tar.TypeReg:
		_ = os.Remove(dst)
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, os.FileMode(h.Mode&0o777)|0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, content)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	}
	return nil
}

// applyTar writes the files of the tar into root and removes the deleted paths. It does not follow a link in a folder path.
// It gives the paths of the files that the asker marked as ignored.
func applyTar(tarFile, root string) (ignored []string, err error) {
	f, err := os.Open(tarFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var deleted []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ignored, err
		}
		if h.Name == deletedList {
			list, err := io.ReadAll(tr)
			if err != nil {
				return ignored, err
			}
			deleted = strings.Split(string(list), "\n")
			continue
		}
		dst, err := safeJoin(root, h.Name)
		if err != nil {
			return ignored, err
		}
		if h.PAXRecords[ignoredMark] != "" {
			ignored = append(ignored, h.Name)
		}
		if err := writeEntry(dst, h, tr); err != nil {
			return ignored, err
		}
	}
	for _, p := range deleted {
		if p == "" {
			continue
		}
		dst, err := safeJoin(root, p)
		if err != nil {
			return ignored, err
		}
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ignored, err
		}
	}
	return ignored, nil
}

// safeJoin gives root/name. It makes the folders on the way and refuses a path that goes through a link.
func safeJoin(root, name string) (string, error) {
	if err := tarPath(name); err != nil {
		return "", err
	}
	segs := strings.Split(path.Clean(name), "/")
	cur := root
	for _, s := range segs[:len(segs)-1] {
		cur = filepath.Join(cur, s)
		info, err := os.Lstat(cur)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(cur, 0o755); err != nil {
				return "", err
			}
		case err != nil:
			return "", err
		case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
			return "", fmt.Errorf("The path %q goes through a link or a file.", name) //nolint:staticcheck // a person reads the text
		}
	}
	return filepath.Join(cur, segs[len(segs)-1]), nil
}

// Warm gives the repos that have a slot folder here, as owner/name.
func (t *Target) Warm() []string {
	var out []string
	owners, _ := os.ReadDir(filepath.Join(t.dir, "slots"))
	for _, o := range owners {
		names, _ := os.ReadDir(filepath.Join(t.dir, "slots", o.Name()))
		for _, n := range names {
			if o.Name() == "_" {
				out = append(out, n.Name())
			} else {
				out = append(out, o.Name()+"/"+n.Name())
			}
		}
	}
	slices.Sort(out)
	return out
}

// targetState is what Prune needs: when a hidden ref was last used, and when a repo last ran.
type targetState struct {
	Refs    map[string]map[string]int64 `json:"refs"`    // repo -> ref -> unix seconds
	LastRun map[string]int64            `json:"lastRun"` // repo -> unix seconds
}

func (t *Target) statePath() string { return filepath.Join(t.dir, "state.json") }

// update reads the state, changes it and writes it back. The caller does not hold t.mu.
func (t *Target) update(f func(*targetState)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := targetState{Refs: map[string]map[string]int64{}, LastRun: map[string]int64{}}
	if b, err := os.ReadFile(t.statePath()); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Refs == nil {
		st.Refs = map[string]map[string]int64{}
	}
	if st.LastRun == nil {
		st.LastRun = map[string]int64{}
	}
	f(&st)
	b, err := json.Marshal(st)
	if err == nil {
		err = os.MkdirAll(t.dir, 0o700)
	}
	if err == nil {
		tmp := t.statePath() + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, t.statePath())
		}
	}
	if err != nil {
		t.log.Warn("verify: cannot write the target state", "err", err)
	}
}

func (t *Target) touchRef(repo, ref string) {
	now := t.clock().Unix()
	t.update(func(s *targetState) {
		if s.Refs[repo] == nil {
			s.Refs[repo] = map[string]int64{}
		}
		s.Refs[repo][ref] = now
	})
}

func (t *Target) markRun(repo string) {
	now := t.clock().Unix()
	t.update(func(s *targetState) { s.LastRun[repo] = now })
}

// Prune deletes the hidden refs that are older than 24 h and runs git gc. It removes the slot folders of a repo that
// has not run for 14 days, and the app bundles of each slot that no run holds.
// The slots go first: then the worktree prune of each mirror also drops the checkouts of the linked repos in those slots.
func (t *Target) Prune(ctx context.Context, now time.Time) error {
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	note(t.cleanIdleSlots()) // before pruneSlots: a slot that goes away leaves no temporary folder
	note(t.pruneSlots(now))
	t.pruneDeps()
	owners, _ := os.ReadDir(filepath.Join(t.dir, "repos"))
	for _, o := range owners {
		repos, _ := os.ReadDir(filepath.Join(t.dir, "repos", o.Name()))
		for _, rp := range repos {
			name := strings.TrimSuffix(rp.Name(), ".git")
			repo, key := t.repoDir(o.Name(), name), o.Name()+"/"+name
			if o.Name() == "_" {
				key = name
			}
			note(t.pruneRefs(ctx, repo, key, now))
			t.pruneWorktrees(ctx, repo)
			_, err := t.git.Run(ctx, repo, nil, "gc", "--auto", "--quiet")
			note(err)
		}
	}
	return firstErr
}

func (t *Target) pruneRefs(ctx context.Context, repo, key string, now time.Time) error {
	out, err := t.git.Run(ctx, repo, nil, "for-each-ref", "--format=%(refname)", hiddenPrefix)
	if err != nil {
		return err
	}
	var stale []string
	live := map[string]int64{}
	t.update(func(s *targetState) {
		seen := s.Refs[key]
		for _, ref := range strings.Fields(out) {
			at, ok := seen[ref]
			if !ok {
				at = now.Unix() // first seen now: it lives 24 h from here
			}
			if now.Sub(time.Unix(at, 0)) > refKeep {
				stale = append(stale, ref)
				continue
			}
			live[ref] = at
		}
		if len(live) == 0 {
			delete(s.Refs, key)
		} else {
			s.Refs[key] = live
		}
	})
	for _, ref := range stale {
		if _, err := t.git.Run(ctx, repo, nil, "update-ref", "-d", ref); err != nil {
			return err
		}
	}
	return nil
}

func (t *Target) pruneSlots(now time.Time) error {
	var old []string // owner/name
	t.update(func(s *targetState) {
		for _, w := range t.Warm() {
			at, ok := s.LastRun[w]
			if !ok {
				s.LastRun[w] = now.Unix()
				continue
			}
			if now.Sub(time.Unix(at, 0)) > slotKeep {
				old = append(old, w)
				delete(s.LastRun, w)
			}
		}
	})
	var firstErr error
	for _, w := range old {
		owner, name := repoPath(w)
		slots := filepath.Join(t.dir, "slots", owner, name)
		entries, _ := os.ReadDir(slots)
		t.mu.Lock()
		busy := false
		for _, e := range entries {
			busy = busy || t.inUse[filepath.Join(slots, e.Name())]
		}
		t.mu.Unlock()
		if busy {
			continue
		}
		if err := os.RemoveAll(slots); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// cleanIdleSlots removes the app bundles and the temporary folder of each slot that no run holds. It holds t.mu during
// the removal, so takeSlot waits and no run builds in that slot at the same time. An old build of an app then cannot
// start through LaunchServices. A temporary folder stays only after a stop of the daemon.
func (t *Target) cleanIdleSlots() error {
	var firstErr error
	owners, _ := os.ReadDir(filepath.Join(t.dir, "slots"))
	for _, o := range owners {
		names, _ := os.ReadDir(filepath.Join(t.dir, "slots", o.Name()))
		for _, n := range names {
			entries, _ := os.ReadDir(filepath.Join(t.dir, "slots", o.Name(), n.Name()))
			for _, e := range entries {
				dir := filepath.Join(t.dir, "slots", o.Name(), n.Name(), e.Name())
				t.mu.Lock()
				if !t.inUse[dir] {
					paths, err := dropAppBundles(dir)
					if tmpErr := removeTmp(slotTmp(dir)); firstErr == nil {
						firstErr = tmpErr
					}
					switch {
					case err != nil:
						if firstErr == nil {
							firstErr = err
						}
					case len(paths) > 0:
						t.log.Info("verify: removed app bundles from an idle slot", "slot", dir, "paths", paths)
					}
				}
				t.mu.Unlock()
			}
		}
	}
	return firstErr
}

// pruneWorktrees drops the worktree entries of a mirror whose folder is gone.
func (t *Target) pruneWorktrees(ctx context.Context, mirror string) {
	unlock := t.lockMirror(mirror)
	defer unlock()
	_, _ = t.git.Run(ctx, mirror, nil, "worktree", "prune")
}

// Accept starts a run that another machine placed here. The caller holds the slot already (Queue.TryAcquire).
// prepare sets up the folder of the run when the run starts; relDir is the folder of the command inside it.
// preface is the first line of the log.
func (b *Broker) Accept(ctx context.Context, run checks.VerifyRun, argv, env []string, relDir, preface string, slot func(), prepare func(context.Context) (Prepared, error)) error {
	run.Machine, run.State, run.QueuedAt = b.o.Machine, checks.VerifyQueued, b.clock()
	run.StartedAt, run.EndedAt, run.Exit, run.Answers, run.DurationMs, run.Waiters, run.Dir, run.Stall = nil, nil, nil, nil, 0, 0, "", nil
	env = runEnv(env, run.ID)
	if err := b.ledger.Merge(ctx, run); err != nil {
		return err
	}
	rctx, cancel := context.WithCancel(obs.WithTrace(b.base, obs.Trace(ctx)))
	// The run has no waiter of this machine. The requester follows it, and Cancel stops it.
	l := &liveRun{trace: obs.Trace(ctx), run: run, argv: argv, env: env, relDir: relDir, preface: preface, slot: slot, prepare: prepare, placed: true,
		waiters: map[string]bool{"remote": true}, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	b.mu.Lock()
	b.live[run.ID] = l
	b.wg.Add(1)
	b.mu.Unlock()
	go b.execute(rctx, l)
	if b.home != nil {
		b.wg.Add(1)
		go b.heartbeat(rctx, l)
	}
	return nil
}
