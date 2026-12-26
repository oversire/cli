package verify

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/gitremote"
	"github.com/oversire/cli/server"
)

// PrePushMarker marks the pre-push hook of OverSire. The daemon changes or removes only a hook with this line.
const PrePushMarker = "# oversire verify push-check v1"

// PushCheckLine is the line to add to a hook that another tool owns.
const PushCheckLine = `oversire verify push-check "$@" || exit $?`

const prePushScript = "#!/bin/sh\n" + PrePushMarker + "\n" +
	"command -v oversire >/dev/null 2>&1 || exit 0\n" +
	"exec oversire verify push-check \"$@\"\n"

const hookEvery = 10 * time.Minute

type HookState string

const (
	HookInstalled HookState = "installed"
	HookRemoved   HookState = "removed"
	HookForeign   HookState = "foreign" // another hook or core.hooksPath has the slot
	HookNone      HookState = "none"
)

// HookStatus is the pre-push hook state of one repo, for oversire verify push-check status.
type HookStatus struct {
	GitDir string                 `json:"gitDir"`
	Repo   string                 `json:"repo"`
	Mode   checks.VerifyPushCheck `json:"mode"`
	State  HookState              `json:"state"`
	Hint   string                 `json:"hint,omitempty"`
}

// HookStatusPage is the answer of GET /v1/verify/push-check.
type HookStatusPage struct {
	Repos []HookStatus `json:"repos"`
}

// HookInstaller writes the pre-push hook of the push check where the hook slot is free.
type HookInstaller struct {
	git  Git
	log  *slog.Logger
	poke chan struct{}

	mu     sync.Mutex
	status map[string]HookStatus // by git folder
}

func NewHookInstaller(git Git, log *slog.Logger) *HookInstaller {
	if log == nil {
		log = slog.Default()
	}
	return &HookInstaller{git: git, log: log, poke: make(chan struct{}, 1), status: map[string]HookStatus{}}
}

// Poke makes Run check all repos now, for example after a change of the settings.
func (h *HookInstaller) Poke() {
	select {
	case h.poke <- struct{}{}:
	default:
	}
}

// hooksPath gives core.hooksPath of the repo, or "".
func (h *HookInstaller) hooksPath(ctx context.Context, gitdir string) string {
	out, err := h.git.Run(ctx, gitdir, nil, "config", "--get", "core.hooksPath")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Ensure makes the hook of gitdir (the common git folder) agree with mode. warn and block write the hook when the slot is free.
// off removes it when it is ours. A hook without the marker, or core.hooksPath, gives HookForeign and no write.
func (h *HookInstaller) Ensure(ctx context.Context, gitdir string, mode checks.VerifyPushCheck) (HookState, error) {
	file := filepath.Join(gitdir, "hooks", "pre-push")
	body, err := os.ReadFile(file)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return HookNone, err
	}
	ours := exists && strings.Contains(string(body), PrePushMarker)
	if mode == checks.PushCheckOff {
		switch {
		case ours:
			if err := os.Remove(file); err != nil {
				return HookNone, err
			}
			return HookRemoved, nil
		case exists:
			return HookForeign, nil
		}
		return HookNone, nil
	}
	if h.hooksPath(ctx, gitdir) != "" || exists && !ours {
		return HookForeign, nil
	}
	if ours && string(body) == prePushScript {
		return HookInstalled, nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return HookNone, err
	}
	if err := os.WriteFile(file, []byte(prePushScript), 0o755); err != nil {
		return HookNone, err
	}
	return HookInstalled, os.Chmod(file, 0o755)
}

// hint tells where to add the push check when the slot is not free.
func (h *HookInstaller) hint(ctx context.Context, gitdir string) string {
	if p := h.hooksPath(ctx, gitdir); p != "" {
		return "core.hooksPath is " + p + ". Add this line to its pre-push hook: " + PushCheckLine
	}
	return filepath.Join(gitdir, "hooks", "pre-push") + " has another hook. Add this line to it: " + PushCheckLine
}

// Run checks the hook of each repo at the start, each 10 min and after Poke. gitDirs gives the common git folders
// (gitwatch.Watcher.GitDirs). mode gives the push check of a repo; an error keeps the hook as it is.
func (h *HookInstaller) Run(ctx context.Context, gitDirs func() []string, mode func(ctx context.Context, repo string) (checks.VerifyPushCheck, error)) error {
	t := time.NewTimer(time.Minute) // the git watcher scans first
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-h.poke:
		}
		h.check(ctx, gitDirs(), mode)
		t.Reset(hookEvery)
	}
}

func (h *HookInstaller) check(ctx context.Context, dirs []string, mode func(ctx context.Context, repo string) (checks.VerifyPushCheck, error)) {
	for _, gitdir := range dirs {
		remote, err := h.git.Run(ctx, gitdir, nil, "remote", "get-url", "origin")
		if err != nil {
			continue
		}
		repo, ok := gitremote.ParseRemote(remote)
		if !ok {
			continue
		}
		m, err := mode(ctx, repo)
		if err != nil {
			continue
		}
		m = cmpMode(m)
		state, err := h.Ensure(ctx, gitdir, m)
		if err != nil {
			h.log.Warn("verify: cannot write the pre-push hook", "dir", gitdir, "err", err)
			continue
		}
		st := HookStatus{GitDir: gitdir, Repo: repo, Mode: m, State: state}
		if state == HookForeign && m != checks.PushCheckOff {
			st.Hint = h.hint(ctx, gitdir)
		}
		h.mu.Lock()
		old := h.status[gitdir]
		h.status[gitdir] = st
		h.mu.Unlock()
		if old.State != state && (state == HookInstalled || state == HookRemoved) {
			h.log.Info("verify: pre-push hook "+string(state), "dir", gitdir, "mode", m)
		}
	}
}

func cmpMode(m checks.VerifyPushCheck) checks.VerifyPushCheck {
	if m == "" {
		return checks.PushCheckWarn
	}
	return m
}

// Status gives the hook state of each repo of the last check, by repo.
func (h *HookInstaller) Status() []HookStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]HookStatus, 0, len(h.status))
	for _, s := range h.status {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b HookStatus) int { return strings.Compare(a.Repo+a.GitDir, b.Repo+b.GitDir) })
	return out
}

// Routes is GET /v1/verify/push-check, on the loopback only: it shows local folders.
func (h *HookInstaller) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/verify/push-check", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		server.WriteJSON(w, http.StatusOK, HookStatusPage{Repos: h.Status()})
	}}}
}
