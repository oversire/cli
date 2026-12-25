package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

const maxBody = 1 << 20

// Routes serves the reviews of the engine. The reads and the writes of the user are for members.
// The agent calls (reply, ready, plan) are only on loopback. A daemon of the group only reads, but the daemon of home
// sends the state of the pull requests, and its autopilot approves and merges.
// A merge with a caller is an agent call: only loopback sends it.
// A request with ?machine=<member> goes to that member (remote.go).
type Routes struct {
	engine *Engine
	d      RouteDeps
}

// RouteDeps are the parts of the routes that the engine does not have.
type RouteDeps struct {
	Machines Machines
	Acts     *action.Book // item.comment and item.setStatus, on the home
	Settings func() settings.Settings
	Arbor    func() *wire.ArborInfo // the Arbor hub of this machine, or nil
}

// NewRoutes gives the routes of the engine.
func NewRoutes(e *Engine, d RouteDeps) *Routes { return &Routes{engine: e, d: d} }

func (rt *Routes) Routes() []server.Route {
	member := func(p string, h http.HandlerFunc) server.Route {
		return server.Route{Pattern: p, Access: server.Member, Handle: h}
	}
	local := func(p string, h http.HandlerFunc) server.Route {
		return server.Route{Pattern: p, Access: server.LoopbackOnly, Handle: h}
	}
	orHome := func(h http.HandlerFunc) http.HandlerFunc {
		return server.RefuseDaemonUnlessHome(rt.home, "Only an app or the home changes a review.", h)
	}
	on := rt.onMachine
	return []server.Route{
		member("GET /v1/reviews", rt.list),
		local("POST /v1/reviews/backfill", rt.backfill),
		member("GET /v1/reviews/{key}", on(rt.get)),
		member("GET /v1/reviews/{key}/diff", on(rt.diff)),
		member("GET /v1/reviews/{key}/links", on(rt.links)),
		member("POST /v1/reviews/{key}/comments", orHome(on(rt.addComment))),
		member("PATCH /v1/reviews/{key}/comments/{id}", orHome(on(rt.editComment))),
		member("DELETE /v1/reviews/{key}/comments/{id}", orHome(on(rt.deleteComment))),
		member("PUT /v1/reviews/{key}/viewed", orHome(on(rt.viewed))),
		member("POST /v1/reviews/{key}/submit", orHome(rt.submit)),
		member("DELETE /v1/reviews/{key}/approval", orHome(on(rt.unapprove))),
		member("POST /v1/reviews/{key}/merge", orHome(rt.merge)),
		member("POST /v1/reviews/{key}/fix", orHome(on(rt.fix))),
		member("PUT /v1/reviews/{key}/prs", orHome(rt.updatePR)),
		local("POST /v1/reviews/{key}/comments/{id}/reply", rt.reply),
		local("POST /v1/reviews/{key}/ready", rt.ready),
		local("PUT /v1/reviews/{key}/plan", rt.plan),
	}
}

func pathKey(r *http.Request) string { return strings.ToUpper(r.PathValue("key")) }

func queryKind(r *http.Request) wire.ReviewKind { return wire.ReviewKind(r.URL.Query().Get("kind")) }

func (rt *Routes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("all") == "1" {
		rt.listAll(w, r)
		return
	}
	page, err := rt.listHere(r.Context(), queryKind(r), foldOf(q), q.Get("merged") == "1")
	reply(w, http.StatusOK, page, err)
}

// listHere lists the reviews of this machine, and with merged also the merged code reviews.
func (rt *Routes) listHere(ctx context.Context, kind wire.ReviewKind, f Fold, merged bool) (wire.ReviewsPage, error) {
	page, err := rt.engine.List(ctx, kind, f)
	if err == nil && merged && kind != wire.ReviewPlan {
		page.Reviews = append(page.Reviews, rt.engine.Merged(ctx)...)
	}
	return page, err
}

func (rt *Routes) backfill(w http.ResponseWriter, r *http.Request) {
	var req wire.BackfillRequest
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &req) {
		return
	}
	res, err := rt.engine.Backfill(r.Context(), req)
	reply(w, http.StatusOK, res, err)
}

func (rt *Routes) get(w http.ResponseWriter, r *http.Request) {
	d, err := rt.engine.Get(r.Context(), pathKey(r), queryKind(r), foldOf(r.URL.Query()))
	reply(w, http.StatusOK, d, err)
}

func (rt *Routes) diff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("repo") == "" || q.Get("path") == "" {
		server.WriteError(w, http.StatusBadRequest, "Give the repo and the path of the file.")
		return
	}
	c := q.Get("context")
	if c != "" && c != "full" {
		server.WriteError(w, http.StatusBadRequest, "The context can only be full.")
		return
	}
	d, err := rt.engine.Diff(r.Context(), pathKey(r), q.Get("repo"), q.Get("path"), c == "full")
	reply(w, http.StatusOK, d, err)
}

func (rt *Routes) addComment(w http.ResponseWriter, r *http.Request) {
	var d wire.CommentDraft
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &d) {
		return
	}
	c, err := rt.engine.AddComment(r.Context(), pathKey(r), d)
	reply(w, http.StatusCreated, c, err)
}

func (rt *Routes) editComment(w http.ResponseWriter, r *http.Request) {
	var ed wire.CommentEdit
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &ed) {
		return
	}
	c, err := rt.engine.EditComment(pathKey(r), r.PathValue("id"), ed)
	reply(w, http.StatusOK, c, err)
}

func (rt *Routes) deleteComment(w http.ResponseWriter, r *http.Request) {
	none(w, rt.engine.DeleteComment(pathKey(r), r.PathValue("id"), queryKind(r)))
}

func (rt *Routes) viewed(w http.ResponseWriter, r *http.Request) {
	var m wire.ViewedMark
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &m) {
		return
	}
	none(w, rt.engine.MarkViewed(r.Context(), pathKey(r), m))
}

func (rt *Routes) submit(w http.ResponseWriter, r *http.Request) {
	var s wire.SubmitReview
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &s) {
		return
	}
	// This daemon does the writes: the daemon that has the review must not do them too.
	write := s.WriteTracker
	s.WriteTracker = false
	key := pathKey(r)
	round, ok := call(rt, w, r, remoteLimit, s, func() (wire.ReviewRound, error) { return rt.engine.Submit(r.Context(), key, s) })
	if !ok {
		return
	}
	if rt.member(r) != "" {
		rt.changed(r, wire.EventReviewChanged, s.Kind)
	}
	if write {
		if d, err := rt.detail(r, key, s.Kind, url.Values{}); err != nil {
			round.TrackerError = err.Error()
		} else {
			round.TrackerError = rt.write(r, SubmitWrites(d, round, s.PostToTracker, d.Summary.Machine))
		}
	}
	server.WriteJSON(w, http.StatusOK, round)
}

func (rt *Routes) unapprove(w http.ResponseWriter, r *http.Request) {
	none(w, rt.engine.Unapprove(r.Context(), pathKey(r)))
}

func (rt *Routes) merge(w http.ResponseWriter, r *http.Request) {
	var m wire.MergeRequest
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &m) {
		return
	}
	if c, _ := server.CallerFrom(r.Context()); m.Caller != nil && !c.Loopback {
		server.WriteError(w, http.StatusForbidden, "Only an agent on this machine names its session.")
		return
	}
	done, key := m.SetDone, pathKey(r)
	m.SetDone = false
	var before wire.ReviewDetail // the bases and the parts, which the merge changes
	var beforeErr error
	if done {
		before, beforeErr = rt.detail(r, key, wire.ReviewCode, url.Values{"fold": {"1"}})
	}
	res, ok := call(rt, w, r, mergeLimit, m, func() (wire.MergeResult, error) { return rt.engine.Merge(r.Context(), key, m) })
	if !ok {
		return
	}
	if rt.member(r) != "" {
		event := wire.EventReviewChanged
		if res.Merged {
			event = wire.EventReviewMerged
		} else if slices.ContainsFunc(res.Repos, func(m wire.RepoMerge) bool { return m.Result == wire.MergeStopped }) {
			event = wire.EventReviewConflict
		}
		rt.changed(r, event, wire.ReviewCode)
	}
	if done && res.Merged {
		if beforeErr != nil {
			res.TrackerError = beforeErr.Error()
		} else {
			res.TrackerError = rt.write(r, MergeWrites(before, res, m.Items, before.Summary.Machine))
		}
	}
	server.WriteJSON(w, http.StatusOK, res)
}

// detail reads the review of key on the machine that r names. q can hold fold=1.
func (rt *Routes) detail(r *http.Request, key string, kind wire.ReviewKind, q url.Values) (d wire.ReviewDetail, err error) {
	machine := rt.member(r)
	if machine == "" {
		return rt.engine.Get(r.Context(), key, kind, foldOf(q))
	}
	if kind != "" {
		q.Set("kind", string(kind))
	}
	ctx, cancel := context.WithTimeout(r.Context(), remoteLimit)
	defer cancel()
	err = rt.d.Machines.Call(ctx, machine, http.MethodGet, "/v1/reviews/"+url.PathEscape(key)+"?"+q.Encode(), nil, &d)
	return d, err
}

// write runs the tracker writes on this machine. Only the home has the actions. It gives the failures as one text.
func (rt *Routes) write(r *http.Request, writes []Write) string {
	if home := rt.home(); home != "" && home != rt.d.Machines.Self().Machine {
		return "Only the home writes to the tracker. The home is " + home + "."
	}
	who := server.WhoCalls(r, rt.engine.d.Machine)
	ctx := context.WithoutCancel(r.Context()) // a closed page does not stop the writes
	return Apply(writes, func(w Write) error {
		args, err := json.Marshal(w.Args)
		if err != nil {
			return err
		}
		_, err = rt.d.Acts.Run(ctx, w.Action, action.Call{Who: who, Door: action.DoorCLI, Args: args})
		return err
	})
}

func (rt *Routes) updatePR(w http.ResponseWriter, r *http.Request) {
	var u wire.PRUpdate
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &u) {
		return
	}
	res, err := rt.engine.UpdatePR(r.Context(), pathKey(r), u)
	reply(w, http.StatusOK, res, err)
}

func (rt *Routes) fix(w http.ResponseWriter, r *http.Request) {
	if k := queryKind(r); k != "" && k != wire.ReviewCode {
		server.WriteError(w, http.StatusBadRequest, "Only a code review has a merge conflict to fix.")
		return
	}
	round, err := rt.engine.Fix(r.Context(), pathKey(r), nil)
	reply(w, http.StatusOK, round, err)
}

func (rt *Routes) reply(w http.ResponseWriter, r *http.Request) {
	var rp wire.CommentReply
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &rp) {
		return
	}
	c, err := rt.engine.Reply(pathKey(r), r.PathValue("id"), rp)
	reply(w, http.StatusOK, c, err)
}

func (rt *Routes) ready(w http.ResponseWriter, r *http.Request) {
	var rd wire.ReviewReady
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &rd) {
		return
	}
	s, err := rt.engine.Ready(r.Context(), pathKey(r), rd)
	reply(w, http.StatusOK, s, err)
}

func (rt *Routes) plan(w http.ResponseWriter, r *http.Request) {
	var p wire.PlanDoc
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &p) {
		return
	}
	out, err := rt.engine.PutPlan(pathKey(r), p)
	reply(w, http.StatusOK, out, err)
}

func none(w http.ResponseWriter, err error) {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	reply[any](w, 0, nil, err)
}

func reply[T any](w http.ResponseWriter, code int, v T, err error) {
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, code, v)
}
