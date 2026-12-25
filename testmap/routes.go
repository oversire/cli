package testmap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 4 << 20

// Events writes event rows. capture.Writer implements it.
type Events interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

// Routes are the /v1/test-maps routes and GET|PUT /v1/verify/settings.
// The map routes and the settings routes run on home; a member forwards them. Refresh, outline and explain run on the machine that has the checkout.
type Routes struct {
	book   *Book
	sel    *Selector
	outs   Checkouts
	git    Git
	fwd    *ci.Forward
	events Events
	notify func(any)
	self   func() wire.GroupMember
	clock  func() time.Time
	// AI runs an AI task (ai.Client.Run). nil answers 501.
	AI func(context.Context, wire.AITask) (wire.AIResult, error)
	// Explain gives the selection of a command with no run (verify.Broker.Explain). nil answers 501.
	Explain func(ctx context.Context, dir string, argv []string) (wire.VerifySelection, error)
	// SettingsSet runs after each PUT of the Verify settings through this daemon, also when home writes them (verify.HookInstaller.Poke).
	SettingsSet func()
}

// NewRoutes makes the routes. events and notify can be nil.
func NewRoutes(book *Book, sel *Selector, outs Checkouts, git Git, fwd *ci.Forward, events Events, notify func(any), self func() wire.GroupMember, clock func() time.Time) *Routes {
	if clock == nil {
		clock = time.Now
	}
	return &Routes{book: book, sel: sel, outs: outs, git: git, fwd: fwd, events: events, notify: notify, self: self, clock: clock}
}

func (rt *Routes) Routes() []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc { return rt.fwd.Wrap(h) }
	return []server.Route{
		{Pattern: "GET /v1/test-maps", Access: server.Member, Handle: home(rt.list)},
		{Pattern: "PUT /v1/test-maps", Access: server.Member, Handle: home(rt.put)},
		{Pattern: "GET /v1/test-maps/history", Access: server.Member, Handle: home(rt.history)},
		{Pattern: "GET /v1/test-maps/revision", Access: server.Member, Handle: home(rt.revision)},
		{Pattern: "POST /v1/test-maps/restore", Access: server.Member, Handle: home(rt.restore)},
		{Pattern: "POST /v1/test-maps/proposal", Access: server.Member, Handle: home(rt.propose)},
		{Pattern: "POST /v1/test-maps/ask", Access: server.Member, Handle: home(rt.ask)},
		{Pattern: "POST /v1/test-maps/decide", Access: server.Member, Handle: home(rt.decide)},
		{Pattern: "PUT /v1/test-maps/graph", Access: server.Member, Handle: home(rt.graph)},
		{Pattern: "PUT /v1/test-maps/unmapped", Access: server.Member, Handle: home(rt.unmapped)},
		{Pattern: "POST /v1/test-maps/suspects", Access: server.Member, Handle: home(rt.suspect)},
		{Pattern: "GET /v1/test-maps/export", Access: server.Member, Handle: home(rt.export)},
		{Pattern: "POST /v1/test-maps/refresh", Access: server.Member, Handle: rt.refresh},
		{Pattern: "GET /v1/test-maps/outline", Access: server.Member, Handle: rt.outline},
		{Pattern: "POST /v1/test-maps/explain", Access: server.Member, Handle: rt.explain},
		{Pattern: "GET /v1/verify/settings", Access: server.Member, Handle: home(rt.settings)},
		{Pattern: "PUT /v1/verify/settings", Access: server.Member, Handle: rt.afterSettings(home(rt.putSettings))},
	}
}

func caller(r *http.Request) server.Caller {
	c, _ := server.CallerFrom(r.Context())
	return c
}

// repoParam gives the query repo=owner/name, or writes 400.
func repoParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		server.WriteError(w, http.StatusBadRequest, "Give the repo as repo=owner/name.")
		return "", false
	}
	return repo, true
}

// fail writes a book error with its status.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNoProposal):
		server.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, strings.TrimSpace(strings.TrimPrefix(err.Error(), ErrInvalid.Error())))
	default:
		server.Fail(w, err)
	}
}

// human gives the actor of a change from the app. Via is app@<machine> of the caller, or cli@<machine> of a paired CLI.
func (rt *Routes) human(r *http.Request, project string) Actor {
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
	return Actor{Type: wire.ActorHuman, Via: via, Project: project}
}

var system = Actor{Type: wire.ActorSystem, Name: "oversire", Via: "daemon"}

// changed writes the verify.map.changed row and sends the testMap frame.
func (rt *Routes) changed(ctx context.Context, m wire.TestMap, by Actor, action wire.TestMapAction, source wire.TestMapSource, ch Change, newRev bool, onBehalf string) {
	if rt.events != nil {
		id := fmt.Sprintf("testmap:%s:%d", m.Repo, m.Revision)
		if !newRev {
			id = fmt.Sprintf("testmap:%s:%s:%d", m.Repo, action, rt.clock().UnixMilli())
		}
		var graphs []wire.TestGraph
		if rt.book != nil {
			graphs, _ = rt.book.Graphs(m.Repo)
		}
		payload, _ := json.Marshal(map[string]any{
			"repo": m.Repo, "revision": m.Revision, "action": action, "source": source,
			"suites": len(m.Suites), "units": unitCount(m, graphs), "added": nonNil(ch.Added()), "removed": nonNil(ch.Removed()),
		})
		summary := fmt.Sprintf("Test map of %s: %s", m.Repo, actionText(action, ch))
		if newRev {
			summary += fmt.Sprintf(" (rev %d)", m.Revision)
		}
		rt.events.AddFor(ctx, wire.DaemonSession{}, wire.EventDraft{
			ID: id, At: rt.clock(), Kind: wire.KindVerifyMapChanged, Project: by.Project, Repo: m.Repo,
			ActorType: by.Type, Actor: by.Name, OnBehalf: onBehalf, Via: "verify", Summary: summary, Payload: payload,
		})
	}
	if rt.notify != nil {
		rt.notify(wire.TestMapFrame{Type: "testMap", Repo: m.Repo, Revision: m.Revision})
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func actionText(a wire.TestMapAction, ch Change) string {
	switch a {
	case wire.MapCreated:
		return "made"
	case wire.MapProposed:
		return "AI draft waits"
	case wire.MapRejected:
		return "AI draft rejected"
	case wire.MapApproved:
		return "AI draft approved, " + ch.Summary()
	case wire.MapRestored:
		return "restored, " + ch.Summary()
	}
	return ch.Summary()
}

func (rt *Routes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var maps []wire.TestMap
	switch repo, prefix := q.Get("repo"), q.Get("prefix"); {
	case repo != "":
		m, ok, err := rt.book.Map(repo)
		if err != nil {
			fail(w, err)
			return
		}
		if ok {
			maps = append(maps, m)
		}
	default:
		var err error
		if maps, err = rt.book.Maps(prefix); err != nil {
			fail(w, err)
			return
		}
	}
	page := wire.TestMapsPage{Maps: []wire.TestMapView{}}
	for _, m := range maps {
		v, err := rt.book.View(m)
		if err != nil {
			fail(w, err)
			return
		}
		page.Maps = append(page.Maps, v)
	}
	server.WriteJSON(w, http.StatusOK, page)
}

func (rt *Routes) put(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body wire.TestMapPut
	if !server.Decode(w, r, maxBody, "", &body) {
		return
	}
	by := rt.human(r, body.Project)
	if r.URL.Query().Get("actor") == "system" {
		c := caller(r)
		if !c.Loopback && !c.IsDaemon() {
			server.WriteError(w, http.StatusForbidden, "Only a daemon can change a map as the system.")
			return
		}
		by = system
		by.Project = body.Project
	}
	action := wire.MapEdited
	if body.Base == 0 {
		action = wire.MapCreated
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		fail(w, err)
		return
	}
	m, err := rt.book.Put(repo, body.Base, wire.TestMap{State: body.State, Suites: body.Suites}, by, action)
	if err != nil {
		fail(w, err)
		return
	}
	source := wire.SourceUser
	if by.Type == wire.ActorSystem {
		source = wire.SourceDefault
	}
	rt.changed(r.Context(), m, by, action, source, Diff(old, m), true, "")
	server.WriteJSON(w, http.StatusOK, m)
}

func (rt *Routes) history(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	revs, err := rt.book.History(repo, limit)
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, wire.TestMapHistory{Revisions: revs})
}

func (rt *Routes) revision(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	rev, err := strconv.Atoi(r.URL.Query().Get("rev"))
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, "Give the revision as rev=<n>.")
		return
	}
	got, found, err := rt.book.Revision(repo, rev)
	if err != nil {
		fail(w, err)
		return
	}
	if !found {
		server.WriteError(w, http.StatusNotFound, fmt.Sprintf("The revision %d of %s is not kept.", rev, repo))
		return
	}
	server.WriteJSON(w, http.StatusOK, got)
}

func (rt *Routes) restore(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body wire.TestMapRestore
	if !server.Decode(w, r, maxBody, "", &body) {
		return
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		fail(w, err)
		return
	}
	by := rt.human(r, body.Project)
	m, err := rt.book.Restore(repo, body.Revision, body.Base, by)
	if err != nil {
		fail(w, err)
		return
	}
	rt.changed(r.Context(), m, by, wire.MapRestored, wire.SourceUser, Diff(old, m), true, "")
	server.WriteJSON(w, http.StatusOK, m)
}

func (rt *Routes) propose(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var p wire.TestMapProposal
	if !server.Decode(w, r, maxBody, "", &p) {
		return
	}
	if p.Mode != "draft" && p.Mode != "check" {
		server.WriteError(w, http.StatusBadRequest, `The mode of a proposal is "draft" or "check".`)
		return
	}
	rt.keep(w, r, repo, p)
}

// keep saves a proposal of the AI and answers with the map.
func (rt *Routes) keep(w http.ResponseWriter, r *http.Request, repo string, p wire.TestMapProposal) {
	old, existed, err := rt.book.Map(repo)
	if err != nil {
		fail(w, err)
		return
	}
	project := r.URL.Query().Get("project")
	by := Actor{Type: wire.ActorSystem, Name: "ai:" + strings.TrimPrefix(p.Engine, "ai:"), Via: "verify", Project: project}
	if p.Engine == "" {
		by.Name = "ai"
	}
	m, err := rt.book.Propose(repo, p, by)
	if err != nil {
		fail(w, err)
		return
	}
	ch := Diff(old, wire.TestMap{Suites: p.Suites})
	if !existed {
		ch = Diff(wire.TestMap{}, wire.TestMap{Suites: p.Suites})
	}
	rt.changed(r.Context(), m, by, wire.MapProposed, wire.SourceAI, ch, false, "")
	server.WriteJSON(w, http.StatusOK, m)
}

func (rt *Routes) decide(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var body wire.TestMapDecide
	if !server.Decode(w, r, maxBody, "", &body) {
		return
	}
	old, _, err := rt.book.Map(repo)
	if err != nil {
		fail(w, err)
		return
	}
	by := rt.human(r, body.Project)
	m, err := rt.book.Decide(repo, body.Base, body.Approve, body.Suites, by)
	if err != nil {
		fail(w, err)
		return
	}
	if body.Approve {
		rt.changed(r.Context(), m, by, wire.MapApproved, wire.SourceAI, Diff(old, m), true, "")
	} else {
		rt.changed(r.Context(), m, by, wire.MapRejected, wire.SourceAI, Change{}, false, "")
	}
	server.WriteJSON(w, http.StatusOK, m)
}

func (rt *Routes) graph(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var g wire.TestGraph
	if !server.Decode(w, r, maxBody, "", &g) {
		return
	}
	g.Repo = repo
	ch, err := rt.book.PutGraph(g)
	if err != nil {
		fail(w, err)
		return
	}
	if !ch.Empty() {
		if m, ok, err := rt.book.Map(repo); err == nil && ok {
			rt.changed(r.Context(), m, system, wire.MapRefreshed, wire.SourceDefault, ch, false, "")
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) unmapped(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var u wire.TestUnmapped
	if !server.Decode(w, r, maxBody, "", &u) {
		return
	}
	if err := rt.book.PutUnmapped(repo, u); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) suspect(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var s wire.TestSuspect
	if !server.Decode(w, r, maxBody, "", &s) {
		return
	}
	if s.Suite == "" || s.Unit == "" {
		server.WriteError(w, http.StatusBadRequest, "A suspect needs a suite and a unit.")
		return
	}
	if err := rt.book.AddSuspect(s, repo); err != nil {
		fail(w, err)
		return
	}
	if rt.notify != nil {
		m, _, _ := rt.book.Map(repo)
		rt.notify(wire.TestMapFrame{Type: "testMap", Repo: repo, Revision: m.Revision})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) export(w http.ResponseWriter, r *http.Request) {
	if c := caller(r); !c.Loopback && !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "Only a daemon can read the export.")
		return
	}
	e, err := rt.book.Export()
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, e)
}

// checkout finds the checkout of the query repo on this machine, or writes 404.
func (rt *Routes) checkout(w http.ResponseWriter, r *http.Request) (repo, dir string, ok bool) {
	if repo, ok = repoParam(w, r); !ok {
		return "", "", false
	}
	if dir, ok = rt.outs.Find(r.Context(), repo); !ok {
		server.WriteError(w, http.StatusNotFound, fmt.Sprintf("There is no checkout of %s on %s.", repo, rt.self().Machine))
		return "", "", false
	}
	return repo, dir, true
}

func (rt *Routes) refresh(w http.ResponseWriter, r *http.Request) {
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	v, err := rt.sel.Refresh(r.Context(), repo, dir)
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func (rt *Routes) outline(w http.ResponseWriter, r *http.Request) {
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	o, err := Outline(r.Context(), rt.git, dir, outlineLimit)
	if err != nil {
		server.Fail(w, err)
		return
	}
	o.Repo = repo
	server.WriteJSON(w, http.StatusOK, o)
}

func (rt *Routes) explain(w http.ResponseWriter, r *http.Request) {
	if !caller(r).Loopback {
		server.WriteError(w, http.StatusForbidden, "Explain runs only from this machine.")
		return
	}
	var body wire.TestMapExplain
	if !server.Decode(w, r, maxBody, "", &body) {
		return
	}
	if body.Dir == "" || len(body.Argv) == 0 {
		server.WriteError(w, http.StatusBadRequest, "Give the folder and the test command.")
		return
	}
	if rt.Explain == nil {
		server.WriteError(w, http.StatusNotImplemented, "This daemon has no Verify broker.")
		return
	}
	sel, err := rt.Explain(r.Context(), body.Dir, body.Argv)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, sel)
}

func (rt *Routes) afterSettings(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r)
		if rt.SettingsSet != nil {
			rt.SettingsSet()
		}
	}
}

func (rt *Routes) settings(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	s, err := rt.book.Settings(repo)
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, s)
}

// putSettings writes the Verify settings of a repo. With project=<KEY>, it writes a project.settings_changed row.
func (rt *Routes) putSettings(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoParam(w, r)
	if !ok {
		return
	}
	var s wire.VerifyRepoSettings
	if !server.Decode(w, r, maxBody, "", &s) {
		return
	}
	if s.Repo == "" {
		s.Repo = repo
	}
	if s.Repo != repo {
		server.WriteError(w, http.StatusBadRequest, "The body names another repo.")
		return
	}
	old, err := rt.book.Settings(repo)
	if err != nil {
		fail(w, err)
		return
	}
	project := r.URL.Query().Get("project")
	out, err := rt.book.PutSettings(s, rt.human(r, project))
	if err != nil {
		fail(w, err)
		return
	}
	if fields := settingsFields(old, out); rt.events != nil && project != "" && len(fields) > 0 {
		payload, _ := json.Marshal(map[string]any{"project": project, "fields": fields, "label": "Verify of " + repo})
		rt.events.AddFor(r.Context(), wire.DaemonSession{}, wire.EventDraft{
			ID: fmt.Sprintf("verifysettings:%s:%d", repo, rt.clock().UnixMilli()), At: rt.clock(), Kind: "project.settings_changed",
			Project: project, Repo: repo, ActorType: wire.ActorHuman, Via: "verify",
			Summary: fmt.Sprintf("Verify settings of %s changed: %s", repo, strings.Join(fields, ", ")), Payload: payload,
		})
	}
	server.WriteJSON(w, http.StatusOK, out)
}

func settingsFields(a, b wire.VerifyRepoSettings) []string {
	var out []string
	eq := func(x, y any) bool {
		xa, _ := json.Marshal(x)
		ya, _ := json.Marshal(y)
		return string(xa) == string(ya)
	}
	for _, f := range []struct {
		name string
		x, y any
	}{{"verify.pushCheck", a.PushCheck, b.PushCheck}, {"verify.jobs", a.Jobs, b.Jobs}, {"verify.env", a.Env, b.Env},
		{"verify.links", a.Links, b.Links}, {"verify.runOn", a.RunOn, b.RunOn}, {"verify.prepare", a.Prepare, b.Prepare},
		{"verify.pins", a.Pins, b.Pins}, {"verify.wrappers", a.Wrappers, b.Wrappers}, {"verify.os", a.OS, b.OS}} {
		if !eq(f.x, f.y) {
			out = append(out, f.name)
		}
	}
	return slices.Clip(out)
}
