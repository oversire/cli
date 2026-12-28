package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// FS reads and writes the config files of the harnesses, and finds the binary that the hooks call.
type FS interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Executable(path string) bool
	Remove(path string) error
	IsDir(path string) bool
}

// OSFS writes through a temporary file and a rename, and keeps the mode of the old file.
type OSFS struct{}

func (OSFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// Executable is true for a regular file with an x bit. Windows has no x bit, so there a regular file is enough.
func (OSFS) Executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode().Perm()&0o111 != 0)
}

// Remove deletes the file. A missing file is no error.
func (OSFS) Remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (OSFS) IsDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func (OSFS) WriteFile(path string, data []byte) error {
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".oversire.tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RemovedStore keeps the harnesses whose hooks the user removed. The daemon does not install them again.
type RemovedStore interface {
	Removed() ([]string, error)
	SetRemoved(harness string, removed bool) error
}

// EventAdder takes the event rows of the hooks (session.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d event.Draft)
}

// Installer adds and removes our entries in the hook configs of the harnesses. It never writes the Codex trust.
type Installer struct {
	home, exe string
	harnesses []Harness
	fs        FS
	watch     *Watch
	events    EventAdder
	removed   RemovedStore

	mu       sync.Mutex // the daemon calls Status from many goroutines
	warnings []string
}

// Repair is one harness that RefreshOutdated installed. Reason is "outdated", "exe-missing" or "added".
// Exe is the missing binary, or "".
type Repair struct {
	Harness, Reason, Exe string
}

// NewInstaller uses OSFS. exe is the absolute path of the oversire binary that the hooks call.
func NewInstaller(home, exe string, hs ...Harness) *Installer {
	if len(hs) == 0 {
		hs = Harnesses()
	}
	return &Installer{home: home, exe: exe, harnesses: hs, fs: OSFS{}}
}

// WithWatch adds the stale check and the last hook call to Status. nil turns it off.
func (i *Installer) WithWatch(w *Watch) *Installer {
	i.watch = w
	return i
}

// WithEvents writes a hooks.repaired row for each repair of RefreshOutdated. nil turns it off.
func (i *Installer) WithEvents(a EventAdder) *Installer {
	i.events = a
	return i
}

// NewKeepingInstaller is the installer that keeps the hooks that the user removed out of the harnesses.
func NewKeepingInstaller(home, exe string, paths config.Paths) *Installer {
	return NewInstaller(home, exe).WithRemoved(NewSettings(paths))
}

// WithRemoved keeps the record of the removed harnesses in r. nil turns it off.
func (i *Installer) WithRemoved(r RemovedStore) *Installer {
	i.removed = r
	return i
}

// WithFS sets the file system, for tests.
func (i *Installer) WithFS(f FS) *Installer {
	i.fs = f
	return i
}

// Install adds or updates our entries. No names means all harnesses, but an Optional harness only when its agent is here.
// It gives the status after the change.
func (i *Installer) Install(names ...string) ([]session.HarnessHooks, error) {
	i.clearWarnings()
	if err := i.install(names); err != nil {
		return nil, err
	}
	return i.status(), nil
}

// Warnings gives the companion problems of the last call, once each.
func (i *Installer) Warnings() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.warnings...)
}

func (i *Installer) clearWarnings() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.warnings = nil
}

func (i *Installer) warn(err error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if s := err.Error(); !slices.Contains(i.warnings, s) {
		i.warnings = append(i.warnings, s)
	}
}

func (i *Installer) install(names []string) error {
	hs, err := i.pick(names)
	if err != nil {
		return err
	}
	removed := i.removedSet()
	for _, h := range hs {
		if o, ok := h.(Optional); ok && len(names) == 0 && !i.fs.IsDir(o.AgentDir(i.home)) {
			continue
		}
		if err := i.edit(h, func(cfg []byte) ([]byte, error) { return h.Install(cfg, i.exe) }); err != nil {
			if errors.Is(err, ErrForeignFile) && len(names) == 0 {
				continue
			}
			return err
		}
		if c, ok := h.(Companion); ok {
			for _, f := range c.Companions(i.home) {
				err := i.editFile(f.Path, func(cur []byte) ([]byte, error) { return f.Install(cur, i.exe) })
				if errors.Is(err, ErrBadScreenConfig) {
					i.warn(err)
					continue
				}
				if err != nil {
					return err
				}
			}
		}
		if removed[h.Name()] {
			if err := i.removed.SetRemoved(h.Name(), false); err != nil {
				return err
			}
		}
	}
	return nil
}

// removedSet gives the harnesses that the user removed.
func (i *Installer) removedSet() map[string]bool {
	out := map[string]bool{}
	if i.removed == nil {
		return out
	}
	list, _ := i.removed.Removed()
	for _, n := range list {
		out[n] = true
	}
	return out
}

// consented tells that the user uses the OverSire hooks: a harness that is not Optional has them.
func (i *Installer) consented(st []session.HarnessHooks) bool {
	for _, s := range st {
		h, ok := i.byName(s.Name)
		if _, optional := h.(Optional); !ok || optional {
			continue
		}
		if s.Hooks == session.HooksInstalled || s.Hooks == session.HooksOutdated || s.Hooks == session.HooksUntrusted {
			return true
		}
	}
	return false
}

func (i *Installer) byName(name string) (Harness, bool) {
	for _, h := range i.harnesses {
		if h.Name() == name {
			return h, true
		}
	}
	return nil, false
}

// RefreshOutdated installs again the harnesses whose state is outdated: an old hook table or a missing binary.
// So an update gets the new hook table, and the hooks call this binary again.
// It skips a harness that needs the trust of the user (Codex): the user must approve the new entries there.
// It also adds an Optional harness whose agent is on this machine, when the user uses the other hooks and did not remove it.
func (i *Installer) RefreshOutdated() ([]Repair, error) {
	i.clearWarnings()
	status := i.status()
	done, err := i.repairOutdated(status)
	if err != nil || !i.consented(status) {
		return done, err
	}
	added, err := i.addMissing(status)
	return append(done, added...), err
}

func (i *Installer) repairOutdated(status []session.HarnessHooks) ([]Repair, error) {
	var done []Repair
	for _, st := range status {
		if st.Hooks != session.HooksOutdated {
			continue
		}
		for _, h := range i.harnesses {
			if _, trusting := h.(Trusting); trusting || h.Name() != st.Name {
				continue
			}
			if err := i.install([]string{h.Name()}); err != nil {
				return done, err
			}
			r := Repair{Harness: h.Name(), Reason: "outdated"}
			if st.Problem == session.HookExeMissing {
				r.Reason, r.Exe = string(session.HookExeMissing), st.Exe
			}
			done = append(done, r)
			i.record(r)
		}
	}
	return done, nil
}

// addMissing adds each Optional harness that is missing, when its agent is here and the user did not remove it.
func (i *Installer) addMissing(status []session.HarnessHooks) ([]Repair, error) {
	var done []Repair
	removed := i.removedSet()
	for _, st := range status {
		h, ok := i.byName(st.Name)
		o, optional := h.(Optional)
		if !ok || !optional || st.Hooks != session.HooksMissing || removed[st.Name] || !i.fs.IsDir(o.AgentDir(i.home)) {
			continue
		}
		if err := i.install([]string{st.Name}); errors.Is(err, ErrForeignFile) {
			continue
		} else if err != nil {
			return done, err
		}
		r := Repair{Harness: st.Name, Reason: "added"}
		done = append(done, r)
		i.record(r)
	}
	return done, nil
}

// Adopt points the hooks of each harness that call the binary old to this binary. It skips a harness
// that needs the trust of the user (Codex), as RefreshOutdated does. It writes no row: daemon.moved tells.
func (i *Installer) Adopt(old string) ([]Repair, error) {
	i.clearWarnings()
	var done []Repair
	for _, h := range i.harnesses {
		if _, trusting := h.(Trusting); trusting {
			continue
		}
		cfg, err := i.fs.ReadFile(h.ConfigPath(i.home))
		if err != nil || !slices.Contains(h.Exes(cfg), old) {
			continue
		}
		if err := i.install([]string{h.Name()}); err != nil {
			return done, err
		}
		done = append(done, Repair{Harness: h.Name(), Reason: "moved", Exe: old})
	}
	return done, nil
}

func (i *Installer) record(r Repair) {
	if i.events == nil {
		return
	}
	summary := "Installed the " + r.Harness + " hooks again: the hook table was old"
	switch r.Reason {
	case string(session.HookExeMissing):
		summary = "Installed the " + r.Harness + " hooks again: the binary was missing"
	case "added":
		summary = "Installed the " + r.Harness + " hooks: the agent is on this machine and you use the OverSire hooks"
	}
	pl, _ := json.Marshal(map[string]string{"harness": r.Harness, "reason": r.Reason, "exe": i.exe})
	now := time.Now()
	i.events.AddSession(context.Background(), "", event.Draft{ID: "hooks:repaired:" + r.Harness + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
		Kind: session.KindHooksRepaired, Via: "daemon", ActorType: event.ActorSystem,
		Summary: summary, Payload: pl})
}

// Remove takes out only our entries. No names means all harnesses. It records each harness as removed.
func (i *Installer) Remove(names ...string) error {
	i.clearWarnings()
	hs, err := i.pick(names)
	if err != nil {
		return err
	}
	for _, h := range hs {
		path := h.ConfigPath(i.home)
		if _, err := i.fs.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
			if err := i.edit(h, h.Remove); err != nil {
				return err
			}
		}
		if c, ok := h.(Companion); ok {
			for _, f := range c.Companions(i.home) {
				err := i.editFile(f.Path, f.Remove)
				if errors.Is(err, ErrBadScreenConfig) {
					i.warn(err)
					continue
				}
				if err != nil {
					return err
				}
			}
		}
		if i.removed != nil {
			if err := i.removed.SetRemoved(h.Name(), true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Status gives the hook state of each harness. An Optional harness is left out when its agent and its file are missing.
// A missing harness that the user removed has the problem "removed".
func (i *Installer) Status() []session.HarnessHooks {
	i.clearWarnings()
	return i.status()
}

func (i *Installer) status() []session.HarnessHooks {
	out := make([]session.HarnessHooks, 0, len(i.harnesses))
	removed := i.removedSet()
	for _, h := range i.harnesses {
		if st, ok := i.harnessStatus(h, removed[h.Name()]); ok {
			out = append(out, st)
		}
	}
	return i.watch.Annotate(out)
}

// harnessStatus gives the state of one harness. ok is false for a harness that Status leaves out.
func (i *Installer) harnessStatus(h Harness, removed bool) (st session.HarnessHooks, ok bool) {
	cfg, err := i.fs.ReadFile(h.ConfigPath(i.home))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return session.HarnessHooks{Name: h.Name(), Hooks: session.HooksMissing}, true
	}
	if o, optional := h.(Optional); optional && err != nil && !i.fs.IsDir(o.AgentDir(i.home)) {
		return st, false
	}
	var trust []byte
	if t, ok := h.(Trusting); ok {
		trust, _ = i.fs.ReadFile(t.TrustPath(i.home))
	}
	st = h.Status(cfg, trust)
	if st.Hooks != session.HooksMissing {
		for _, exe := range h.Exes(cfg) {
			if !i.fs.Executable(exe) {
				st.Hooks, st.Problem, st.Exe = session.HooksOutdated, session.HookExeMissing, exe
				break
			}
		}
	} else if removed {
		st.Problem = session.HookRemoved
	}
	if st.Hooks == session.HooksInstalled && !i.companionsReady(h) {
		st.Hooks = session.HooksOutdated
	}
	return st, true
}

// companionsReady is false when a companion file needs an install. A file that it cannot check gives a warning.
func (i *Installer) companionsReady(h Harness) bool {
	c, ok := h.(Companion)
	if !ok {
		return true
	}
	for _, f := range c.Companions(i.home) {
		cur, err := i.fs.ReadFile(f.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			i.warn(fmt.Errorf("%s: %w", f.Path, err))
			continue
		}
		ready, err := f.State(cur, i.exe)
		if err != nil {
			i.warn(fmt.Errorf("%s: %w", f.Path, err))
			continue
		}
		if !ready {
			return false
		}
	}
	return true
}

func (i *Installer) edit(h Harness, change func([]byte) ([]byte, error)) error {
	return i.editFile(h.ConfigPath(i.home), change)
}

func (i *Installer) editFile(path string, change func([]byte) ([]byte, error)) error {
	cfg, err := i.fs.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, err := change(cfg)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if bytes.Equal(out, cfg) {
		return nil
	}
	if out == nil {
		return i.fs.Remove(path)
	}
	return i.fs.WriteFile(path, out)
}

func (i *Installer) pick(names []string) ([]Harness, error) {
	if len(names) == 0 {
		return i.harnesses, nil
	}
	var out []Harness
	for _, n := range names {
		found := false
		for _, h := range i.harnesses {
			if h.Name() == n {
				out, found = append(out, h), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("The harness %q has no hook support.", n) //nolint:staticcheck // a person reads the text
		}
	}
	return out, nil
}
