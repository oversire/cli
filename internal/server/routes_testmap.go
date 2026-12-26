package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

const maxTestMapBody = 4 << 20

// TestMapRoutes are the /v1/test-maps routes and GET|PUT /v1/verify/settings.
// The map routes and the settings routes run on home; a member forwards them. Refresh, outline and explain run on the machine that has the checkout.
type TestMapRoutes struct {
	book    *testmap.Book
	sel     *testmap.Selector
	outs    testmap.Checkouts
	git     testmap.Git
	fwd     *Forward
	journal *testmap.Journal
	self    func() fleet.GroupMember
	// AI runs an AI task (ai.Client.Run). nil answers 501.
	AI func(context.Context, ai.AITask) (ai.AIResult, error)
	// Explain gives the selection of a command with no run (verify.Broker.Explain). nil answers 501.
	Explain func(ctx context.Context, dir string, argv []string) (checks.VerifySelection, error)
	// SettingsSet runs after each PUT of the Verify settings through this daemon, also when home writes them (verify.HookInstaller.Poke).
	SettingsSet func()
}

// NewTestMapRoutes makes the routes. events and changed can be nil.
func NewTestMapRoutes(book *testmap.Book, sel *testmap.Selector, outs testmap.Checkouts, git testmap.Git, fwd *Forward,
	events testmap.Events, changed func(), self func() fleet.GroupMember, clock func() time.Time) *TestMapRoutes {
	return &TestMapRoutes{book: book, sel: sel, outs: outs, git: git, fwd: fwd, self: self,
		journal: testmap.NewJournal(book, events, changed, clock)}
}

func (rt *TestMapRoutes) Routes() []Route {
	home := rt.fwd.Wrap
	return []Route{
		{Pattern: "GET /v1/test-maps", Access: Member, Handle: home(rt.list)},
		{Pattern: "PUT /v1/test-maps", Access: Member, Handle: home(rt.put)},
		{Pattern: "GET /v1/test-maps/history", Access: Member, Handle: home(rt.history)},
		{Pattern: "GET /v1/test-maps/revision", Access: Member, Handle: home(rt.revision)},
		{Pattern: "POST /v1/test-maps/restore", Access: Member, Handle: home(rt.restore)},
		{Pattern: "POST /v1/test-maps/proposal", Access: Member, Handle: home(rt.propose)},
		{Pattern: "POST /v1/test-maps/ask", Access: Member, Handle: home(rt.ask)},
		{Pattern: "POST /v1/test-maps/decide", Access: Member, Handle: home(rt.decide)},
		{Pattern: "PUT /v1/test-maps/graph", Access: Member, Handle: home(rt.graph)},
		{Pattern: "PUT /v1/test-maps/unmapped", Access: Member, Handle: home(rt.unmapped)},
		{Pattern: "POST /v1/test-maps/suspects", Access: Member, Handle: home(rt.suspect)},
		{Pattern: "GET /v1/test-maps/export", Access: Member, Handle: home(rt.export)},
		{Pattern: "POST /v1/test-maps/refresh", Access: Member, Handle: rt.refresh},
		{Pattern: "GET /v1/test-maps/outline", Access: Member, Handle: rt.outline},
		{Pattern: "POST /v1/test-maps/explain", Access: Member, Handle: rt.explain},
		{Pattern: "GET /v1/verify/settings", Access: Member, Handle: home(rt.settings)},
		{Pattern: "PUT /v1/verify/settings", Access: Member, Handle: rt.afterSettings(home(rt.putSettings))},
	}
}

func caller(r *http.Request) Caller {
	c, _ := CallerFrom(r.Context())
	return c
}

// repoParam gives the query repo=owner/name, or writes 400.
func repoParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		WriteError(w, http.StatusBadRequest, "Give the repo as repo=owner/name.")
		return "", false
	}
	return repo, true
}

// failTestMap writes a book error with its status.
func failTestMap(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, testmap.ErrStale), errors.Is(err, testmap.ErrNoProposal):
		WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, testmap.ErrInvalid):
		WriteError(w, http.StatusBadRequest, strings.TrimSpace(strings.TrimPrefix(err.Error(), testmap.ErrInvalid.Error())))
	default:
		Fail(w, err)
	}
}

// human gives the actor of a change from the app. Via is app@<machine> of the caller, or cli@<machine> of a paired CLI.
func (rt *TestMapRoutes) human(r *http.Request, project string) testmap.Actor {
	c := caller(r)
	m := c.Machine
	if m == "" {
		m = c.Name
	}
	if c.Loopback || m == "" {
		m = rt.self().Machine
	}
	via := c.Via()
	if via == "" {
		via = "app@" + m
	}
	return testmap.Actor{Type: event.ActorHuman, Via: via, Project: project}
}

// systemActor is the actor of a change that a daemon makes.
func systemActor(project string) testmap.Actor {
	return testmap.Actor{Type: event.ActorSystem, Name: "oversire", Via: "daemon", Project: project}
}

func (rt *TestMapRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var maps []checks.TestMap
	switch repo, prefix := q.Get("repo"), q.Get("prefix"); {
	case repo != "":
		m, ok, err := rt.book.Map(repo)
		if err != nil {
			failTestMap(w, err)
			return
		}
		if ok {
			maps = append(maps, m)
		}
	default:
		var err error
		if maps, err = rt.book.Maps(prefix); err != nil {
			failTestMap(w, err)
			return
		}
	}
	page := checks.TestMapsPage{Maps: []checks.TestMapView{}}
	for _, m := range maps {
		v, err := rt.book.View(m)
		if err != nil {
			failTestMap(w, err)
			return
		}
		page.Maps = append(page.Maps, v)
	}
	WriteJSON(w, http.StatusOK, page)
}

func (rt *TestMapRoutes) put(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body checks.TestMapPut
	if !Decode(w, r, maxTestMapBody, "", &body) {
		return
	}
	by := rt.human(r, body.Project)
	if r.URL.Query().Get("actor") == "system" {
		c := caller(r)
		if !c.Loopback && !c.IsDaemon() {
			WriteError(w, http.StatusForbidden, "Only a daemon can change a map as the system.")
			return
		}
		by = systemActor(body.Project)
	}
	action := checks.MapEdited
	if body.Base == 0 {
		action = checks.MapCreated
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	m, err := rt.book.Put(repo, body.Base, checks.TestMap{State: body.State, Suites: body.Suites}, by, action)
	if err != nil {
		failTestMap(w, err)
		return
	}
	source := checks.SourceUser
	if by.Type == event.ActorSystem {
		source = checks.SourceDefault
	}
	rt.journal.MapChanged(r.Context(), m, by, action, source, testmap.Diff(old, m), true)
	WriteJSON(w, http.StatusOK, m)
}

func (rt *TestMapRoutes) history(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	revs, err := rt.book.History(repo, limit)
	if err != nil {
		failTestMap(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, checks.TestMapHistory{Revisions: revs})
}

func (rt *TestMapRoutes) revision(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	rev, err := strconv.Atoi(r.URL.Query().Get("rev"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "Give the revision as rev=<n>.")
		return
	}
	got, found, err := rt.book.Revision(repo, rev)
	if err != nil {
		failTestMap(w, err)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, fmt.Sprintf("The revision %d of %s is not kept.", rev, repo))
		return
	}
	WriteJSON(w, http.StatusOK, got)
}

func (rt *TestMapRoutes) restore(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body checks.TestMapRestore
	if !Decode(w, r, maxTestMapBody, "", &body) {
		return
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	by := rt.human(r, body.Project)
	m, err := rt.book.Restore(repo, body.Revision, body.Base, by)
	if err != nil {
		failTestMap(w, err)
		return
	}
	rt.journal.MapChanged(r.Context(), m, by, checks.MapRestored, checks.SourceUser, testmap.Diff(old, m), true)
	WriteJSON(w, http.StatusOK, m)
}

func (rt *TestMapRoutes) propose(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var p checks.TestMapProposal
	if !Decode(w, r, maxTestMapBody, "", &p) {
		return
	}
	if p.Mode != "draft" && p.Mode != "check" {
		WriteError(w, http.StatusBadRequest, `The mode of a proposal is "draft" or "check".`)
		return
	}
	rt.keep(w, r, repo, p)
}

// keep saves a proposal of the AI and answers with the map.
func (rt *TestMapRoutes) keep(w http.ResponseWriter, r *http.Request, repo string, p checks.TestMapProposal) {
	old, existed, err := rt.book.Map(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	project := r.URL.Query().Get("project")
	by := testmap.Actor{Type: event.ActorSystem, Name: "ai:" + strings.TrimPrefix(p.Engine, "ai:"), Via: "verify", Project: project}
	if p.Engine == "" {
		by.Name = "ai"
	}
	m, err := rt.book.Propose(repo, p, by)
	if err != nil {
		failTestMap(w, err)
		return
	}
	ch := testmap.Diff(old, checks.TestMap{Suites: p.Suites})
	if !existed {
		ch = testmap.Diff(checks.TestMap{}, checks.TestMap{Suites: p.Suites})
	}
	rt.journal.MapChanged(r.Context(), m, by, checks.MapProposed, checks.SourceAI, ch, false)
	WriteJSON(w, http.StatusOK, m)
}

// ask makes an AI draft, or a check, of the map of a repo and keeps it as the proposal. It ports TestMapPrompts of
// the app.
func (rt *TestMapRoutes) ask(w http.ResponseWriter, r *http.Request) {
	if rt.AI == nil {
		WriteError(w, http.StatusNotImplemented, "This daemon has no AI engine.")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "draft"
	}
	if mode != "draft" && mode != "check" {
		WriteError(w, http.StatusBadRequest, `The mode is "draft" or "check".`)
		return
	}
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	outline, err := testmap.Outline(r.Context(), rt.git, dir, 0)
	if err != nil {
		Fail(w, err)
		return
	}
	current, _, err := rt.book.Map(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	graphs, err := rt.book.Graphs(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	suspects, err := rt.book.Suspects(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	res, err := rt.AI(r.Context(), ai.AITask{Schema: 1, ID: "testMap:" + repo, Kind: "testMap",
		Input: testmap.AskInput(outline, current.Suites, graphs, suspects, mode)})
	if err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	suites, notes, err := testmap.ParseSuites(res.Text, graphs)
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	rt.keep(w, r, repo, checks.TestMapProposal{Mode: mode, Base: current.Revision, Suites: suites, Notes: notes, Engine: res.Engine})
}

func (rt *TestMapRoutes) decide(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body checks.TestMapDecide
	if !Decode(w, r, maxTestMapBody, "", &body) {
		return
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	by := rt.human(r, body.Project)
	m, err := rt.book.Decide(repo, body.Base, body.Approve, body.Suites, by)
	if err != nil {
		failTestMap(w, err)
		return
	}
	if body.Approve {
		rt.journal.MapChanged(r.Context(), m, by, checks.MapApproved, checks.SourceAI, testmap.Diff(old, m), true)
	} else {
		rt.journal.MapChanged(r.Context(), m, by, checks.MapRejected, checks.SourceAI, testmap.Change{}, false)
	}
	WriteJSON(w, http.StatusOK, m)
}

func (rt *TestMapRoutes) graph(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var g checks.TestGraph
	if !Decode(w, r, maxTestMapBody, "", &g) {
		return
	}
	g.Repo = repo
	ch, err := rt.book.PutGraph(g)
	if err != nil {
		failTestMap(w, err)
		return
	}
	if !ch.Empty() {
		if m, ok, err := rt.book.Map(repo); err == nil && ok {
			rt.journal.MapChanged(r.Context(), m, systemActor(""), checks.MapRefreshed, checks.SourceDefault, ch, false)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *TestMapRoutes) unmapped(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var u checks.TestUnmapped
	if !Decode(w, r, maxTestMapBody, "", &u) {
		return
	}
	if err := rt.book.PutUnmapped(repo, u); err != nil {
		failTestMap(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *TestMapRoutes) suspect(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var s checks.TestSuspect
	if !Decode(w, r, maxTestMapBody, "", &s) {
		return
	}
	if s.Suite == "" || s.Unit == "" {
		WriteError(w, http.StatusBadRequest, "A suspect needs a suite and a unit.")
		return
	}
	if err := rt.book.AddSuspect(s, repo); err != nil {
		failTestMap(w, err)
		return
	}
	rt.journal.Tell()
	w.WriteHeader(http.StatusNoContent)
}

func (rt *TestMapRoutes) export(w http.ResponseWriter, r *http.Request) {
	if c := caller(r); !c.Loopback && !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "Only a daemon can read the export.")
		return
	}
	e, err := rt.book.Export()
	if err != nil {
		failTestMap(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, e)
}

// checkout finds the checkout of the query repo on this machine, or writes 404.
func (rt *TestMapRoutes) checkout(w http.ResponseWriter, r *http.Request) (repo, dir string, ok bool) {
	if repo, ok = repoParam(w, r); !ok {
		return "", "", false
	}
	if dir, ok = rt.outs.Find(r.Context(), repo); !ok {
		WriteError(w, http.StatusNotFound, fmt.Sprintf("There is no checkout of %s on %s.", repo, rt.self().Machine))
		return "", "", false
	}
	return repo, dir, true
}

func (rt *TestMapRoutes) refresh(w http.ResponseWriter, r *http.Request) {
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	v, err := rt.sel.Refresh(r.Context(), repo, dir)
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt *TestMapRoutes) outline(w http.ResponseWriter, r *http.Request) {
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	o, err := testmap.Outline(r.Context(), rt.git, dir, 0)
	if err != nil {
		Fail(w, err)
		return
	}
	o.Repo = repo
	WriteJSON(w, http.StatusOK, o)
}

func (rt *TestMapRoutes) explain(w http.ResponseWriter, r *http.Request) {
	if !caller(r).Loopback {
		WriteError(w, http.StatusForbidden, "Explain runs only from this machine.")
		return
	}
	var body checks.TestMapExplain
	if !Decode(w, r, maxTestMapBody, "", &body) {
		return
	}
	if body.Dir == "" || len(body.Argv) == 0 {
		WriteError(w, http.StatusBadRequest, "Give the folder and the test command.")
		return
	}
	if rt.Explain == nil {
		WriteError(w, http.StatusNotImplemented, "This daemon has no Verify broker.")
		return
	}
	sel, err := rt.Explain(r.Context(), body.Dir, body.Argv)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, sel)
}

func (rt *TestMapRoutes) afterSettings(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r)
		if rt.SettingsSet != nil {
			rt.SettingsSet()
		}
	}
}

func (rt *TestMapRoutes) settings(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	s, err := rt.book.Settings(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

// putSettings writes the Verify settings of a repo. With project=<KEY>, it writes a project.settings_changed row.
func (rt *TestMapRoutes) putSettings(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var s checks.VerifyRepoSettings
	if !Decode(w, r, maxTestMapBody, "", &s) {
		return
	}
	if s.Repo == "" {
		s.Repo = repo
	}
	if s.Repo != repo {
		WriteError(w, http.StatusBadRequest, "The body names another repo.")
		return
	}
	old, err := rt.book.Settings(repo)
	if err != nil {
		failTestMap(w, err)
		return
	}
	project := r.URL.Query().Get("project")
	out, err := rt.book.PutSettings(s, rt.human(r, project))
	if err != nil {
		failTestMap(w, err)
		return
	}
	rt.journal.SettingsChanged(r.Context(), project, old, out)
	WriteJSON(w, http.StatusOK, out)
}
