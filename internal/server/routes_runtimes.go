package server

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The limits of POST /v1/files.
const (
	maxFiles     = 20
	maxFileBytes = 25 << 20 // all files of one call together
	filesMaxAge  = 7 * 24 * time.Hour
)

// Runtimes serves the runtimes of the registry on the local API.
type Runtimes struct {
	log   *slog.Logger
	reg   *runtime.Registry
	files string // the folder of POST /v1/files
	now   func() time.Time

	mu      sync.Mutex
	failing map[string]string // the last workspaces error of each runtime
	extra   []string
}

// NewRuntimes gives the routes of reg. POST /v1/files writes into a new folder in files for each call.
func NewRuntimes(reg *runtime.Registry, files string, log *slog.Logger, now func() time.Time) *Runtimes {
	return &Runtimes{log: log, reg: reg, files: files, now: now, failing: map[string]string{}}
}

// AddCapabilities adds caps to each reachable runtime of GET /v1/runtimes: parts that the daemon gives, not the runtime.
func (a *Runtimes) AddCapabilities(caps ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.extra = append(a.extra, caps...)
}

func (a *Runtimes) Routes() []Route {
	return []Route{
		{Pattern: "GET /v1/runtimes", Access: Member, Handle: a.runtimes},
		{Pattern: "POST /v1/runtimes/{id}/retry", Access: Member, Handle: a.retry},
		{Pattern: "POST /v1/runtimes/{id}/pair", Access: Member, Handle: a.pair},
		{Pattern: "DELETE /v1/runtimes/{id}/pair", Access: Member, Handle: a.unpair},
		{Pattern: "GET /v1/runtimes/{id}/agents", Access: Member, Handle: a.agents},
		{Pattern: "GET /v1/runtimes/{id}/agents/{agent}/models", Access: Member, Handle: a.agentModels},
		{Pattern: "GET /v1/repos", Access: Member, Handle: a.repos},
		{Pattern: "GET /v1/workspaces", Access: Member, Handle: a.workspaces},
		{Pattern: "DELETE /v1/workspaces/{id}", Access: Member, Handle: a.removeWorkspace},
		{Pattern: "POST /v1/files", Access: Member, Handle: a.writeFiles},
		{Pattern: "POST /v1/sessions/{id}/handover", Access: Member, Handle: a.handover},
		// Only the user at this machine sees the runtime UI.
		{Pattern: "POST /v1/reveal", Access: LoopbackOnly, Handle: a.reveal},
	}
}

func (a *Runtimes) runtimes(w http.ResponseWriter, r *http.Request) {
	list := a.reg.Status(r.Context())
	a.mu.Lock()
	for i := range list {
		if list[i].Reachable {
			list[i].Capabilities = append(list[i].Capabilities, a.extra...)
		}
	}
	a.mu.Unlock()
	WriteJSON(w, http.StatusOK, session.DaemonRuntimesPage{Runtimes: list})
}

func (a *Runtimes) retry(w http.ResponseWriter, r *http.Request) {
	d, err := a.reg.Retry(r.Context(), r.PathValue("id"))
	if err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, d)
}

func (a *Runtimes) pair(w http.ResponseWriter, r *http.Request) {
	var p session.RuntimePair
	if err := ReadJSON(r, 256<<10, &p); err != nil || strings.TrimSpace(p.Link) == "" {
		WriteError(w, http.StatusBadRequest, "The body needs a pairing link.")
		return
	}
	d, err := a.reg.Pair(r.Context(), r.PathValue("id"), p.Link)
	if err != nil {
		code := runtimeStatus(err)
		if errors.As(err, new(runtime.ErrPair)) {
			code = http.StatusBadRequest
		}
		WriteError(w, code, err.Error())
		return
	}
	a.log.InfoContext(r.Context(), "runtime paired", "runtime", d.ID)
	WriteJSON(w, http.StatusOK, d)
}

func (a *Runtimes) unpair(w http.ResponseWriter, r *http.Request) {
	d, err := a.reg.Unpair(r.Context(), r.PathValue("id"))
	if err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	a.log.InfoContext(r.Context(), "runtime unpaired", "runtime", d.ID)
	WriteJSON(w, http.StatusOK, d)
}

func (a *Runtimes) repos(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, a.reg.Repos(r.Context()))
}

func (a *Runtimes) agents(w http.ResponseWriter, r *http.Request) {
	page, err := a.reg.Agents(r.Context(), r.PathValue("id"))
	if err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (a *Runtimes) agentModels(w http.ResponseWriter, r *http.Request) {
	m, err := a.reg.AgentModels(r.Context(), r.PathValue("id"), r.PathValue("agent"), r.URL.Query().Get("repo"))
	if err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, m)
}

func (a *Runtimes) workspaces(w http.ResponseWriter, r *http.Request) {
	page := a.reg.Workspaces(r.Context())
	a.logErrors(page.Errors)
	WriteJSON(w, http.StatusOK, page)
}

// logErrors writes a runtime error of the workspaces page when it is new, and a line when the runtime works again.
// The app asks for the page often, so the same error again writes nothing.
func (a *Runtimes) logErrors(errs map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, e := range errs {
		if a.failing[id] != e {
			a.log.Warn("runtime workspaces", "runtime", id, "err", e)
		}
	}
	for id := range a.failing {
		if _, ok := errs[id]; !ok {
			a.log.Info("runtime workspaces work again", "runtime", id)
		}
	}
	a.failing = maps.Clone(errs)
	if a.failing == nil {
		a.failing = map[string]string{}
	}
}

func (a *Runtimes) removeWorkspace(w http.ResponseWriter, r *http.Request) {
	var rm session.WorkspaceRemove
	if err := ReadJSON(r, 1<<16, &rm); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.reg.RemoveWorkspace(r.Context(), r.PathValue("id"), rm)
	if err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

func (a *Runtimes) handover(w http.ResponseWriter, r *http.Request) {
	var h session.SessionHandover
	if err := ReadJSON(r, 1<<10, &h); err != nil || (h.View != session.SessionViewChat && h.View != session.SessionViewTerminal) {
		WriteError(w, http.StatusBadRequest, "The body needs the view chat or terminal.")
		return
	}
	if err := a.reg.Handover(r.Context(), r.PathValue("id"), h.View); err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusAccepted, struct{}{})
}

func (a *Runtimes) reveal(w http.ResponseWriter, r *http.Request) {
	var s session.SessionRef
	if err := ReadJSON(r, 1<<16, &s); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.reg.Reveal(r.Context(), s); err != nil {
		WriteError(w, runtimeStatus(err), err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Runtimes) writeFiles(w http.ResponseWriter, r *http.Request) {
	var fs session.WorkspaceFiles
	// base64 makes the body 4/3 of the data.
	if err := ReadJSON(r, maxFileBytes/3*4+1<<16, &fs); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := checkFiles(fs.Files); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.prune()
	dir := filepath.Join(a.files, app.RandomHex(8))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res := session.WorkspaceFilesResult{Paths: []string{}}
	for _, f := range fs.Files {
		p := filepath.Join(dir, f.Name)
		if err := os.WriteFile(p, f.Data, 0o600); err != nil {
			WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		res.Paths = append(res.Paths, p)
	}
	WriteJSON(w, http.StatusOK, res)
}

// checkFiles refuses a count or size over the limits, and a name that is not a plain file name.
func checkFiles(files []session.WorkspaceFile) error {
	if len(files) == 0 || len(files) > maxFiles {
		return fmt.Errorf("send 1 to %d files", maxFiles)
	}
	total := 0
	seen := map[string]bool{}
	for _, f := range files {
		n := f.Name
		if n == "" || len(n) > 255 || strings.HasPrefix(n, ".") || strings.ContainsAny(n, "/\\\x00") {
			return fmt.Errorf("bad file name %q", n)
		}
		if seen[n] {
			return fmt.Errorf("two files have the name %q", n)
		}
		seen[n] = true
		total += len(f.Data)
	}
	if total > maxFileBytes {
		return fmt.Errorf("the files are larger than %d MB", maxFileBytes>>20)
	}
	return nil
}

// prune removes the folders of calls older than filesMaxAge.
func (a *Runtimes) prune() {
	entries, err := os.ReadDir(a.files)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.IsDir() || a.now().Sub(info.ModTime()) < filesMaxAge {
			continue
		}
		_ = os.RemoveAll(filepath.Join(a.files, e.Name()))
	}
}

func runtimeStatus(err error) int {
	switch {
	case errors.Is(err, runtime.ErrNotFound), errors.Is(err, runtime.ErrNoRuntime):
		return http.StatusNotFound
	case errors.Is(err, runtime.ErrUnsupported):
		return http.StatusNotImplemented
	case errors.Is(err, runtime.ErrConflict):
		return http.StatusConflict
	}
	return http.StatusBadGateway
}
