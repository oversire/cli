package verify

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// depsTimeout is the limit for one install or prepare command.
const depsTimeout = 10 * time.Minute

// managerPrepare is the Manager of the prepare command of a repo.
const managerPrepare = "prepare"

// DepsStep is one install of the project packages in a checkout of a slot.
type DepsStep struct {
	Dir      string   // the absolute folder that has the lockfile
	Rel      string   // the slash path in the repo; "" for the root
	Repo     string   // owner/name of the checkout
	Lockfile string   // the file name; "" for the prepare command
	Manager  string   // npm, pnpm, yarn, bun, uv, bundler or prepare
	Argv     []string // for prepare: sh -c <command>
	Env      []string // more env vars of the command
	Output   string   // the folder that the install makes (node_modules, .venv); "" when there is none
}

// where names the checkout in the log and in the errors: <repo>/<rel>.
func (s DepsStep) where() string {
	if s.Rel == "" || s.Rel == "." {
		return s.Repo
	}
	return s.Repo + "/" + s.Rel
}

// text is the command line of the step, as the log shows it.
func (s DepsStep) text() string {
	if s.Manager == managerPrepare {
		return s.Argv[2]
	}
	return strings.Join(s.Argv, " ")
}

type jsManager struct {
	name  string
	locks []string
}

// jsManagers is the order of the JS managers when package.json names none.
var jsManagers = []jsManager{ //nolint:gochecknoglobals // a fixed table that no code changes
	{"npm", []string{"package-lock.json"}},
	{"pnpm", []string{"pnpm-lock.yaml"}},
	{"yarn", []string{"yarn.lock"}},
	{"bun", []string{"bun.lock", "bun.lockb"}},
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// detectDeps gives the install steps of a folder: at most one for JS, and one for each other manager.
// path is the PATH of the command. pnpm and yarn that are not in it run through corepack.
func detectDeps(dir, rel, repo string, path string) []DepsStep {
	var steps []DepsStep
	if s, ok := jsStep(dir, rel, repo, path); ok {
		steps = append(steps, s)
	}
	if fileExists(filepath.Join(dir, "uv.lock")) {
		steps = append(steps, DepsStep{Dir: dir, Rel: rel, Repo: repo, Lockfile: "uv.lock", Manager: "uv", Argv: []string{"uv", "sync", "--locked"}, Output: ".venv"})
	}
	if fileExists(filepath.Join(dir, "Gemfile.lock")) {
		steps = append(steps, DepsStep{Dir: dir, Rel: rel, Repo: repo, Lockfile: "Gemfile.lock", Manager: "bundler", Argv: []string{"bundle", "install"}, Env: []string{"BUNDLE_FROZEN=true"}})
	}
	return steps
}

// jsStep gives the JS install of a folder. The manager that package.json names goes before the order of jsManagers.
func jsStep(dir, rel, repo, path string) (DepsStep, bool) {
	managers := slices.Clone(jsManagers)
	name, _, _ := strings.Cut(packageManager(filepath.Join(dir, "package.json")), "@")
	if i := slices.IndexFunc(managers, func(m jsManager) bool { return m.name == name }); i > 0 {
		managers = slices.Concat(managers[i:i+1], managers[:i], managers[i+1:])
	}
	for _, m := range managers {
		i := slices.IndexFunc(m.locks, func(l string) bool { return fileExists(filepath.Join(dir, l)) })
		if i < 0 {
			continue
		}
		s := DepsStep{Dir: dir, Rel: rel, Repo: repo, Lockfile: m.locks[i], Manager: m.name, Output: "node_modules"}
		switch m.name {
		case "npm":
			s.Argv = []string{"npm", "ci"}
		case "pnpm":
			s.Argv = []string{"pnpm", "install", "--frozen-lockfile"}
		case "yarn":
			if fileExists(filepath.Join(dir, ".yarnrc.yml")) {
				s.Argv, s.Output = []string{"yarn", "install", "--immutable"}, "" // Yarn 2+ can use Plug'n'Play
			} else {
				s.Argv = []string{"yarn", "install", "--frozen-lockfile"}
			}
		case "bun":
			s.Argv = []string{"bun", "install", "--frozen-lockfile"}
		}
		if _, err := proc.LookPathIn(m.name, path); err != nil && (m.name == "pnpm" || m.name == "yarn") {
			s.Argv = slices.Insert(s.Argv, 0, "corepack")
		}
		return s, true
	}
	return DepsStep{}, false
}

// depsHash is the key of an install: the lockfile, the command, the pins and the platform. An install that has the same key is not done again.
func depsHash(s DepsStep, pins []checks.VerifyToolchain) (string, error) {
	lock, err := os.ReadFile(filepath.Join(s.Dir, s.Lockfile))
	if err != nil {
		return "", err
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]any{s.Manager, s.Argv, s.Env, pins, runtime.GOOS, runtime.GOARCH})
	h.Write(lock)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// depsMarker records the last install of a folder. It is outside the checkout, because git clean removes untracked files.
type depsMarker struct {
	Dir  string    `json:"dir"`
	Hash string    `json:"hash"`
	At   time.Time `json:"at"`
}

// depsMarkerPath gives <dir>/deps/<32 hex of sha256(folder and manager)>.json. A folder can have an install of more than one manager.
func (t *Target) depsMarkerPath(dir, manager string) string {
	sum := sha256.Sum256([]byte(dir + "\x00" + manager))
	return filepath.Join(t.dir, "deps", hex.EncodeToString(sum[:])[:32]+".json")
}

func (t *Target) readMarker(s DepsStep) (depsMarker, bool) {
	var m depsMarker
	b, err := os.ReadFile(t.depsMarkerPath(s.Dir, s.Manager))
	return m, err == nil && json.Unmarshal(b, &m) == nil && m.Dir == s.Dir
}

func (t *Target) writeMarker(s DepsStep, hash string) {
	p := t.depsMarkerPath(s.Dir, s.Manager)
	b, err := json.Marshal(depsMarker{Dir: s.Dir, Hash: hash, At: t.clock()})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err == nil {
		tmp := p + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, p)
		}
	}
	if err != nil {
		t.log.Warn("verify: cannot write the install marker", "dir", s.Dir, "err", err)
	}
}

// depsDone tells if the last install of the folder has the same hash and its output is still there.
func (t *Target) depsDone(s DepsStep, hash string) bool {
	m, ok := t.readMarker(s)
	if !ok || m.Hash != hash {
		return false
	}
	if s.Output == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(s.Dir, s.Output))
	return err == nil
}

// installDeps runs the install of each step, in order, unless its lockfile has not changed since the last install.
// The command writes into out. An error stops the run of the steps.
func (t *Target) installDeps(ctx context.Context, run checks.VerifyRun, steps []DepsStep, env []string, out io.Writer) error {
	for _, s := range steps {
		hash, err := depsHash(s, run.Toolchains)
		if err != nil {
			return fmt.Errorf("Cannot read %s in %s: %v", s.Lockfile, s.where(), err) //nolint:staticcheck // a person reads the text
		}
		if t.depsDone(s, hash) {
			fmt.Fprintf(out, "oversire: %s in %s has not changed. No install.\n", s.Lockfile, s.where())
			continue
		}
		if err := t.runDeps(ctx, run, s, hash, env, out); err != nil {
			return err
		}
	}
	return nil
}

// runPrepare runs the prepare command of the repo in the main checkout. It runs again only when the command or a lockfile changed, or when fresh is set.
func (t *Target) runPrepare(ctx context.Context, run checks.VerifyRun, s DepsStep, locks []string, fresh bool, env []string, out io.Writer) error {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{s.text(), locks})
	hash := hex.EncodeToString(h.Sum(nil))
	if m, ok := t.readMarker(s); ok && m.Hash == hash && !fresh {
		fmt.Fprintf(out, "oversire: the prepare command in %s has not changed. Not run.\n", s.where())
		return nil
	}
	return t.runDeps(ctx, run, s, hash, env, out)
}

// runDeps runs the command of a step, writes the marker and the row.
func (t *Target) runDeps(ctx context.Context, run checks.VerifyRun, s DepsStep, hash string, env []string, out io.Writer) error {
	limit := cmp.Or(t.DepsTimeout, depsTimeout)
	fmt.Fprintf(out, "oversire: %s in %s\n", s.text(), s.where())
	tail := &tailWriter{w: out}
	start := t.clock()
	env = append(slices.Clone(env), "CI=1")
	res := t.b.runner.Run(ctx, proc.Spec{Dir: s.Dir, Argv: s.Argv, Env: append(env, s.Env...), Out: tail, Timeout: limit, Background: t.b.o.Background})
	switch {
	case res.Cancelled || ctx.Err() != nil:
		return ctx.Err()
	case res.TimedOut:
		return fmt.Errorf("%s in %s passed the limit of %s.", s.text(), s.where(), limitText(limit)) //nolint:staticcheck // a person reads the text
	case res.Err != nil && res.Exit == 127:
		return fmt.Errorf("%s is not on this machine.", s.Argv[0]) //nolint:staticcheck // a person reads the text
	case res.Err != nil:
		return fmt.Errorf("Cannot run %s in %s: %v", s.text(), s.where(), res.Err) //nolint:staticcheck // a person reads the text
	case res.Exit != 0:
		msg := fmt.Sprintf("%s in %s exited with %d", s.text(), s.where(), res.Exit)
		if last := tail.last(); last != "" {
			msg += ": " + last
		}
		return fmt.Errorf("%s", msg)
	}
	t.writeMarker(s, hash)
	if rows, ok := t.b.rows.(DepsRows); ok {
		rows.OnDepsInstalled(ctx, run, t.b.o.Machine, s.Repo, s.Rel, s.Manager, s.Lockfile, t.clock().Sub(start))
	}
	return nil
}

// tailWriter passes the output on and keeps the end of it.
type tailWriter struct {
	w   io.Writer
	mu  sync.Mutex
	buf string
}

const tailKeep = 4 << 10

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf += string(p)
	if len(w.buf) > tailKeep {
		w.buf = w.buf[len(w.buf)-tailKeep:]
	}
	w.mu.Unlock()
	return w.w.Write(p)
}

// last gives the last line that has text.
func (w *tailWriter) last() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := strings.Split(strings.TrimRight(w.buf, " \t\r\n"), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// pruneDeps removes the markers of a folder that is gone.
func (t *Target) pruneDeps() {
	files, _ := os.ReadDir(filepath.Join(t.dir, "deps"))
	for _, f := range files {
		p := filepath.Join(t.dir, "deps", f.Name())
		var m depsMarker
		b, err := os.ReadFile(p)
		if err == nil && json.Unmarshal(b, &m) == nil && m.Dir != "" {
			if _, err := os.Stat(m.Dir); err == nil {
				continue
			}
		}
		_ = os.Remove(p)
	}
}
