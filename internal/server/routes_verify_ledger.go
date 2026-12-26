package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
)

const (
	maxUnitKeys  = 2000
	maxUnitsBody = 4 << 20
)

// VerifyLedgerRoutes are the routes of the home ledger. A member daemon forwards a call from its own loopback to home.
type VerifyLedgerRoutes struct {
	l     *verify.Ledger
	fwd   *Forward
	self  func() string
	clock func() time.Time
}

// NewVerifyLedgerRoutes makes the routes. self gives the name of this machine, for a loopback caller.
func NewVerifyLedgerRoutes(l *verify.Ledger, fwd *Forward, self func() string, clock func() time.Time) *VerifyLedgerRoutes {
	if clock == nil {
		clock = time.Now
	}
	return &VerifyLedgerRoutes{l: l, fwd: fwd, self: self, clock: clock}
}

// Routes gives the routes.
func (lr *VerifyLedgerRoutes) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/verify/ledger/claim", Access: Member, Handle: lr.fwd.Wrap(lr.claim)},
		{Pattern: "PUT /v1/verify/ledger/runs/{id}", Access: Member, Handle: lr.fwd.Wrap(lr.put)},
		{Pattern: "GET /v1/verify/ledger/runs/{id}", Access: Member, Handle: lr.fwd.Wrap(lr.get)},
		{Pattern: "GET /v1/verify/ledger/runs", Access: Member, Handle: lr.fwd.Wrap(lr.list)},
	}
}

// machine gives the machine of a loopback or daemon caller. An app gives "".
func (lr *VerifyLedgerRoutes) machine(c Caller) string {
	switch {
	case c.Loopback:
		return lr.self()
	case c.IsDaemon():
		return c.Machine
	}
	return ""
}

func (lr *VerifyLedgerRoutes) claim(w http.ResponseWriter, r *http.Request) {
	var c checks.VerifyClaim
	if !Decode(w, r, maxVerifyRequest, "", &c) {
		return
	}
	from := caller(r)
	if m := lr.machine(from); m == "" || !from.Loopback && m != c.Machine {
		WriteError(w, http.StatusForbidden, "Only the machine of the claim can make it.")
		return
	}
	if c.Key == "" || c.Machine == "" {
		WriteError(w, http.StatusBadRequest, "The claim needs a key and a machine.")
		return
	}
	a, err := lr.l.Claim(r.Context(), c, lr.clock())
	if err != nil {
		Fail(w, err)
		return
	}
	if a.Run != nil {
		v := visible(from, *a.Run)
		a.Run = &v
	}
	WriteJSON(w, http.StatusOK, a)
}

func (lr *VerifyLedgerRoutes) put(w http.ResponseWriter, r *http.Request) {
	var run checks.VerifyRun
	if !Decode(w, r, maxVerifyRequest, "", &run) {
		return
	}
	id := r.PathValue("id")
	if run.ID != id || run.Machine == "" {
		WriteError(w, http.StatusBadRequest, "The record does not fit the run id.")
		return
	}
	m := lr.machine(caller(r))
	if m == "" {
		WriteError(w, http.StatusForbidden, "Only a daemon can write a run.")
		return
	}
	machine, claimed, found, err := lr.l.Owners(r.Context(), id)
	if err != nil {
		Fail(w, err)
		return
	}
	if !found {
		machine, claimed = run.Machine, run.Requester
	}
	if m != machine && m != claimed {
		WriteError(w, http.StatusForbidden, "Only the machine of the run can write it.")
		return
	}
	if err := lr.l.Merge(r.Context(), run); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (lr *VerifyLedgerRoutes) get(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxRunWait)
	if !ok {
		return
	}
	id := r.PathValue("id")
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		changed := lr.l.Changes()
		run, err := lr.l.Get(r.Context(), id)
		if err != nil {
			verifyFail(w, err)
			return
		}
		if run.State.Done() || wait <= 0 {
			WriteJSON(w, http.StatusOK, visible(caller(r), run))
			return
		}
		select {
		case <-changed:
		case <-t.C:
			WriteJSON(w, http.StatusOK, visible(caller(r), run))
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (lr *VerifyLedgerRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := runsLimit(w, r)
	if !ok {
		return
	}
	page, err := lr.l.List(r.Context(), verify.ListQuery{Repo: q.Get("repo"), Tree: q.Get("tree"), Key: q.Get("key"), State: q.Get("state"), After: q.Get("after"), Limit: limit})
	if err != nil {
		verifyFail(w, err)
		return
	}
	c := caller(r)
	for i := range page.Runs {
		page.Runs[i] = visible(c, page.Runs[i])
	}
	WriteJSON(w, http.StatusOK, page)
}

// VerifySettings gives the Verify settings of a repo (testmap.Book).
type VerifySettings interface {
	Settings(repo string) (checks.VerifyRepoSettings, error)
}

// VerifyRepoRoutes are the CI attestation routes of home: GET /v1/verify/covered and GET|POST /v1/verify/statuses.
// A member forwards them. The repo is a query value, so a path with more than two parts fits.
type VerifyRepoRoutes struct {
	l        *verify.Ledger
	settings VerifySettings
	fwd      *Forward
	self     func() string
}

// NewVerifyRepoRoutes makes the routes.
func NewVerifyRepoRoutes(l *verify.Ledger, settings VerifySettings, fwd *Forward, self func() string) *VerifyRepoRoutes {
	return &VerifyRepoRoutes{l: l, settings: settings, fwd: fwd, self: self}
}

// Routes gives the routes.
func (rr *VerifyRepoRoutes) Routes() []Route {
	return []Route{
		{Pattern: "GET /v1/verify/covered", Access: Member, Handle: rr.fwd.Wrap(rr.covered)},
		{Pattern: "GET /v1/verify/statuses", Access: Member, Handle: rr.fwd.Wrap(rr.statuses)},
		{Pattern: "POST /v1/verify/statuses", Access: Member, Handle: rr.fwd.Wrap(rr.addStatus)},
	}
}

func repoQuery(w http.ResponseWriter, r *http.Request, other string) (repo, value string, ok bool) {
	q := r.URL.Query()
	repo, value = strings.TrimSpace(q.Get("repo")), strings.TrimSpace(q.Get(other))
	if !strings.Contains(strings.Trim(repo, "/"), "/") || value == "" {
		WriteError(w, http.StatusBadRequest, "Give repo=owner/name and "+other+".")
		return "", "", false
	}
	return repo, value, true
}

func (rr *VerifyRepoRoutes) covered(w http.ResponseWriter, r *http.Request) {
	repo, tree, ok := repoQuery(w, r, "tree")
	if !ok {
		return
	}
	s, err := rr.settings.Settings(repo)
	if err != nil {
		Fail(w, err)
		return
	}
	a, err := rr.l.PushCheck(r.Context(), tree, s)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, a)
}

func (rr *VerifyRepoRoutes) statuses(w http.ResponseWriter, r *http.Request) {
	repo, sha, ok := repoQuery(w, r, "sha")
	if !ok {
		return
	}
	list, err := rr.l.Statuses(r.Context(), repo, sha)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, checks.VerifyStatusesPage{Statuses: list})
}

func (rr *VerifyRepoRoutes) addStatus(w http.ResponseWriter, r *http.Request) {
	c := caller(r)
	if !c.Loopback && !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "Only a daemon can write a status record.")
		return
	}
	var s checks.VerifyStatus
	if !Decode(w, r, maxVerifyRequest, "", &s) {
		return
	}
	if s.Repo == "" || s.SHA == "" || s.Job == "" || s.Run == "" || s.At.IsZero() {
		WriteError(w, http.StatusBadRequest, "The status record needs a repo, a sha, a job, a run and a time.")
		return
	}
	if s.Machine == "" {
		if c.Loopback {
			s.Machine = rr.self()
		} else {
			s.Machine = c.Machine
		}
	}
	added, err := rr.l.AddStatus(r.Context(), s)
	if err != nil {
		Fail(w, err)
		return
	}
	if !added {
		WriteError(w, http.StatusConflict, "A daemon posted this status before.")
		return
	}
	WriteJSON(w, http.StatusCreated, s)
}

// VerifyUnitPassRoutes are POST /v1/verify/unit-passes/query and POST /v1/verify/unit-passes, on home. A member
// forwards them.
type VerifyUnitPassRoutes struct {
	l   *verify.Ledger
	fwd *Forward
}

// NewVerifyUnitPassRoutes makes the routes.
func NewVerifyUnitPassRoutes(l *verify.Ledger, fwd *Forward) *VerifyUnitPassRoutes {
	return &VerifyUnitPassRoutes{l: l, fwd: fwd}
}

// Routes gives the routes.
func (ur *VerifyUnitPassRoutes) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/verify/unit-passes/query", Access: Member, Handle: ur.fwd.Wrap(ur.query)},
		{Pattern: "POST /v1/verify/unit-passes", Access: Member, Handle: ur.fwd.Wrap(ur.add)},
	}
}

func (ur *VerifyUnitPassRoutes) query(w http.ResponseWriter, r *http.Request) {
	var q checks.UnitPassQuery
	if !Decode(w, r, maxVerifyRequest, "", &q) {
		return
	}
	if len(q.Keys) > maxUnitKeys {
		WriteError(w, http.StatusBadRequest, "Ask for at most 2000 keys.")
		return
	}
	got, err := ur.l.UnitPasses(r.Context(), q.Keys)
	if err != nil {
		Fail(w, err)
		return
	}
	page := checks.UnitPassesPage{Passes: []checks.UnitPass{}}
	for _, k := range q.Keys {
		if p, ok := got[k]; ok {
			page.Passes = append(page.Passes, p)
			delete(got, k)
		}
	}
	WriteJSON(w, http.StatusOK, page)
}

func (ur *VerifyUnitPassRoutes) add(w http.ResponseWriter, r *http.Request) {
	c := caller(r)
	if !c.Loopback && !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "Only a daemon can write unit passes.")
		return
	}
	var page checks.UnitPassesPage
	if !Decode(w, r, maxUnitsBody, "", &page) {
		return
	}
	for _, p := range page.Passes {
		if p.Key == "" || p.Machine == "" {
			WriteError(w, http.StatusBadRequest, "Each pass needs a key and a machine.")
			return
		}
	}
	if err := ur.l.AddUnitPasses(r.Context(), page.Passes); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
