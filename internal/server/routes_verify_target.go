package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"slices"
	"strconv"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/proc"
)

const (
	maxRemoteIn      = 1 << 20
	maxVerifyMachine = 4 << 10
)

// VerifyTargetRoutes are the routes of a machine that takes runs: the git route, the route that takes a run and the
// route that takes the files.
type VerifyTargetRoutes struct {
	t *verify.Target
	b *verify.Broker
}

// NewVerifyTargetRoutes makes the routes. b is the broker that runs the runs of t.
func NewVerifyTargetRoutes(t *verify.Target, b *verify.Broker) *VerifyTargetRoutes {
	return &VerifyTargetRoutes{t: t, b: b}
}

// Routes gives the routes.
func (v *VerifyTargetRoutes) Routes() []Route {
	daemon := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !caller(r).IsDaemon() {
				WriteError(w, http.StatusForbidden, "Only a daemon of the group can call this route.")
				return
			}
			next(w, r)
		}
	}
	return []Route{
		{Pattern: "GET /v1/verify/git/{path...}", Access: Member, Handle: daemon(v.git)},
		{Pattern: "POST /v1/verify/git/{path...}", Access: Member, Handle: daemon(v.git)},
		{Pattern: "POST /v1/verify/remote", Access: Member, Handle: daemon(v.take)},
		{Pattern: "PUT /v1/verify/remote/{id}/files", Access: Member, Handle: daemon(v.putFiles)},
		{Pattern: "POST /v1/verify/remote/{id}/cancel", Access: Member, Handle: daemon(v.cancel)},
	}
}

// git serves git smart HTTP for the mirror checkouts. It makes the bare repo at the first call.
func (v *VerifyTargetRoutes) git(w http.ResponseWriter, r *http.Request) {
	if !v.t.Takes() {
		WriteError(w, http.StatusForbidden, "This machine does not take runs from other machines.")
		return
	}
	owner, name, ok := verify.GitRepoPath(r.PathValue("path"))
	if !ok {
		WriteError(w, http.StatusBadRequest, "The repo path is not valid.")
		return
	}
	bin, err := proc.LookPath("git")
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "git is not installed.")
		return
	}
	if err := v.t.EnsureRepo(r.Context(), owner, name); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cleanup, ok := v.spool(w, r)
	if !ok {
		return
	}
	defer cleanup()
	env := v.t.GitEnv(caller(r).Machine)
	h := &cgi.Handler{Path: bin, Args: []string{"http-backend"}, Root: "/v1/verify/git", Env: env,
		Logger: slog.NewLogLogger(v.t.Log().Handler(), slog.LevelDebug)}
	h.ServeHTTP(w, r)
}

// spool limits the body of a push, and puts a chunked body in a temp file. ok false: the answer is written.
func (v *VerifyTargetRoutes) spool(w http.ResponseWriter, r *http.Request) (cleanup func(), ok bool) {
	limit := v.t.MaxPush()
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if r.ContentLength >= 0 && !slices.Contains(r.TransferEncoding, "chunked") {
		return func() {}, true
	}
	f, size, cleanup, err := v.t.SpoolPush(r.Body)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		over := fmt.Sprintf("%d bytes", limit)
		if limit%(1<<30) == 0 {
			over = fmt.Sprintf("%d GB", limit>>30)
		}
		WriteError(w, http.StatusRequestEntityTooLarge, "The push is over "+over+".")
		return nil, false
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	r.Body, r.ContentLength, r.TransferEncoding = f, size, nil
	return cleanup, true
}

// take takes a run that another machine placed here.
func (v *VerifyTargetRoutes) take(w http.ResponseWriter, r *http.Request) {
	var rem checks.VerifyRemote
	if !Decode(w, r, maxRemoteIn, "", &rem) {
		return
	}
	run, err := v.t.Take(r.Context(), rem, caller(r).Machine)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, run)
}

func (v *VerifyTargetRoutes) cancel(w http.ResponseWriter, r *http.Request) {
	if err := v.b.Cancel(r.PathValue("id")); err != nil {
		verifyFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putFiles takes the tar of the files that are not in the commit. The query link=<n> names a linked repo; no link is the main repo.
func (v *VerifyTargetRoutes) putFiles(w http.ResponseWriter, r *http.Request) {
	id, link := r.PathValue("id"), 0
	if q := r.URL.Query().Get("link"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 {
			WriteError(w, http.StatusNotFound, "The run does not wait for files.")
			return
		}
		link = n
	}
	if err := v.t.PutFiles(id, link, caller(r).Machine, http.MaxBytesReader(w, r.Body, verify.MaxFilesTar)); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// VerifyMachineRoutes are GET and PUT /v1/verify/machine, the Verify settings of this machine.
type VerifyMachineRoutes struct{ m *verify.MachineSettings }

// NewVerifyMachineRoutes makes the routes.
func NewVerifyMachineRoutes(m *verify.MachineSettings) *VerifyMachineRoutes {
	return &VerifyMachineRoutes{m: m}
}

// Routes gives the routes.
func (v *VerifyMachineRoutes) Routes() []Route {
	trusted := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !caller(r).Trusted() {
				WriteError(w, http.StatusForbidden, "Only an app can change this setting.")
				return
			}
			next(w, r)
		}
	}
	return []Route{
		{Pattern: "GET /v1/verify/machine", Access: Member, Handle: trusted(v.get)},
		{Pattern: "PUT /v1/verify/machine", Access: Member, Handle: trusted(v.put)},
	}
}

func (v *VerifyMachineRoutes) get(w http.ResponseWriter, _ *http.Request) {
	s, err := v.m.Get()
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

func (v *VerifyMachineRoutes) put(w http.ResponseWriter, r *http.Request) {
	var in checks.VerifyMachineSettings
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxVerifyMachine))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		WriteError(w, http.StatusBadRequest, "The body is not valid: "+err.Error())
		return
	}
	s, err := v.m.Set(in)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

// VerifyHookRoute is GET /v1/verify/push-check, on the loopback only: it shows local folders.
func VerifyHookRoute(h *verify.HookInstaller) Route {
	return Route{Pattern: "GET /v1/verify/push-check", Access: LoopbackOnly, Handle: func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, verify.HookStatusPage{Repos: h.Status()})
	}}
}
