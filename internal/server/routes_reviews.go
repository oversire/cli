package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/settings"
)

const maxReviewBody = 1 << 20

// ReviewRoutes serves the reviews of the engine. The reads and the writes of the user are for members.
// The agent calls (reply, ready, plan) are only on loopback. A daemon of the group only reads, but the daemon of home
// sends the state of the pull requests, and its autopilot approves and merges.
// A merge with a caller is an agent call: only loopback sends it.
// A request with ?machine=<member> goes to that member (routes_reviews_remote.go).
type ReviewRoutes struct {
	engine *review.Engine
	d      ReviewDeps
}

// ReviewDeps are the parts of the routes that the engine does not have.
type ReviewDeps struct {
	Machines reviewMachines
	Acts     actionRunner // item.comment and item.setStatus, on the home
	Settings func() settings.Settings
	Arbor    func() *arbor.ArborInfo // the Arbor hub of this machine, or nil
}

// actionRunner runs one action of the daemon (server.ActionBook).
type actionRunner interface {
	Run(ctx context.Context, id string, c Call) (Answer, error)
}

func NewReviewRoutes(e *review.Engine, d ReviewDeps) *ReviewRoutes {
	return &ReviewRoutes{engine: e, d: d}
}

// Routes gives the routes of the reviews.
func (rt *ReviewRoutes) Routes() []Route {
	member := func(p string, h http.HandlerFunc) Route {
		return Route{Pattern: p, Access: Member, Handle: h}
	}
	local := func(p string, h http.HandlerFunc) Route {
		return Route{Pattern: p, Access: LoopbackOnly, Handle: h}
	}
	orHome := func(h http.HandlerFunc) http.HandlerFunc {
		return RefuseDaemonUnlessHome(rt.home, "Only an app or the home changes a review.", h)
	}
	on := rt.onMachine
	return []Route{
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

func reviewKey(r *http.Request) string { return strings.ToUpper(r.PathValue("key")) }

func reviewKind(r *http.Request) review.ReviewKind {
	return review.ReviewKind(r.URL.Query().Get("kind"))
}

func (rt *ReviewRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("all") == "1" {
		rt.listAll(w, r)
		return
	}
	page, err := rt.listHere(r.Context(), reviewKind(r), review.FoldOf(q), q.Get("merged") == "1")
	page.Reviews = withKeys(page.Reviews, q.Get("keys"))
	replyReview(w, http.StatusOK, page, err)
}

// withKeys keeps the reviews of the query keys=K1,K2. No keys gives all.
func withKeys(list []review.ReviewSummary, keys string) []review.ReviewSummary {
	if keys == "" {
		return list
	}
	want := map[string]bool{}
	for key := range strings.SplitSeq(keys, ",") {
		want[strings.ToUpper(key)] = true
	}
	out := []review.ReviewSummary{}
	for _, row := range list {
		if want[strings.ToUpper(row.Key)] {
			out = append(out, row)
		}
	}
	return out
}

// listHere lists the reviews of this machine, and with merged also the merged code reviews.
func (rt *ReviewRoutes) listHere(ctx context.Context, kind review.ReviewKind, f review.Fold, merged bool) (review.ReviewsPage, error) {
	page, err := rt.engine.List(ctx, kind, f)
	if err == nil && merged && kind != review.ReviewPlan {
		page.Reviews = append(page.Reviews, rt.engine.Merged(ctx)...)
	}
	return page, err
}

func (rt *ReviewRoutes) backfill(w http.ResponseWriter, r *http.Request) {
	var req review.BackfillRequest
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &req) {
		return
	}
	res, err := rt.engine.Backfill(r.Context(), req)
	replyReview(w, http.StatusOK, res, err)
}

func (rt *ReviewRoutes) get(w http.ResponseWriter, r *http.Request) {
	d, err := rt.engine.Get(r.Context(), reviewKey(r), reviewKind(r), review.FoldOf(r.URL.Query()))
	replyReview(w, http.StatusOK, d, err)
}

func (rt *ReviewRoutes) diff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("repo") == "" || q.Get("path") == "" {
		WriteError(w, http.StatusBadRequest, "Give the repo and the path of the file.")
		return
	}
	c := q.Get("context")
	if c != "" && c != "full" {
		WriteError(w, http.StatusBadRequest, "The context can only be full.")
		return
	}
	d, err := rt.engine.Diff(r.Context(), reviewKey(r), q.Get("repo"), q.Get("path"), c == "full")
	replyReview(w, http.StatusOK, d, err)
}

// links gives the Arbor addresses of a review.
func (rt *ReviewRoutes) links(w http.ResponseWriter, r *http.Request) {
	c, _ := CallerFrom(r.Context())
	out, err := rt.engine.Links(r.Context(), reviewKey(r), reviewKind(r), review.FoldOf(r.URL.Query()), c.Loopback && !c.IsDaemon(), rt.d.Arbor)
	replyReview(w, http.StatusOK, out, err)
}

func (rt *ReviewRoutes) addComment(w http.ResponseWriter, r *http.Request) {
	var d review.CommentDraft
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &d) {
		return
	}
	c, err := rt.engine.AddComment(r.Context(), reviewKey(r), d)
	replyReview(w, http.StatusCreated, c, err)
}

func (rt *ReviewRoutes) editComment(w http.ResponseWriter, r *http.Request) {
	var ed review.CommentEdit
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &ed) {
		return
	}
	c, err := rt.engine.EditComment(reviewKey(r), r.PathValue("id"), ed)
	replyReview(w, http.StatusOK, c, err)
}

func (rt *ReviewRoutes) deleteComment(w http.ResponseWriter, r *http.Request) {
	noContent(w, rt.engine.DeleteComment(reviewKey(r), r.PathValue("id"), reviewKind(r)))
}

func (rt *ReviewRoutes) viewed(w http.ResponseWriter, r *http.Request) {
	var m review.ViewedMark
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &m) {
		return
	}
	noContent(w, rt.engine.MarkViewed(r.Context(), reviewKey(r), m))
}

func (rt *ReviewRoutes) submit(w http.ResponseWriter, r *http.Request) {
	var s review.SubmitReview
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &s) {
		return
	}
	// This daemon does the writes: the daemon that has the review must not do them too.
	write := s.WriteTracker
	s.WriteTracker = false
	key := reviewKey(r)
	round, ok := callReview(rt, w, r, reviewCallLimit, s, func() (review.ReviewRound, error) { return rt.engine.Submit(r.Context(), key, s) })
	if !ok {
		return
	}
	if rt.member(r) != "" {
		rt.changed(r, review.EventReviewChanged, s.Kind)
	}
	if write {
		if d, err := rt.detail(r, key, s.Kind, url.Values{}); err != nil {
			round.TrackerError = err.Error()
		} else {
			round.TrackerError = rt.write(r, review.SubmitWrites(d, round, s.PostToTracker, d.Summary.Machine))
		}
	}
	WriteJSON(w, http.StatusOK, round)
}

func (rt *ReviewRoutes) unapprove(w http.ResponseWriter, r *http.Request) {
	noContent(w, rt.engine.Unapprove(r.Context(), reviewKey(r)))
}

func (rt *ReviewRoutes) merge(w http.ResponseWriter, r *http.Request) {
	var m review.MergeRequest
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &m) {
		return
	}
	if c, _ := CallerFrom(r.Context()); m.Caller != nil && !c.Loopback {
		WriteError(w, http.StatusForbidden, "Only an agent on this machine names its session.")
		return
	}
	done, key := m.SetDone, reviewKey(r)
	m.SetDone = false
	var before review.ReviewDetail // the bases and the parts, which the merge changes
	var beforeErr error
	if done {
		before, beforeErr = rt.detail(r, key, review.ReviewCode, url.Values{"fold": {"1"}})
	}
	res, ok := callReview(rt, w, r, reviewMergeLimit, m, func() (review.MergeResult, error) { return rt.engine.Merge(r.Context(), key, m) })
	if !ok {
		return
	}
	if rt.member(r) != "" {
		event := review.EventReviewChanged
		if res.Merged {
			event = review.EventReviewMerged
		} else if slices.ContainsFunc(res.Repos, func(m review.RepoMerge) bool { return m.Result == review.MergeStopped }) {
			event = review.EventReviewConflict
		}
		rt.changed(r, event, review.ReviewCode)
	}
	if done && res.Merged {
		if beforeErr != nil {
			res.TrackerError = beforeErr.Error()
		} else {
			res.TrackerError = rt.write(r, review.MergeWrites(before, res, m.Items, before.Summary.Machine))
		}
	}
	WriteJSON(w, http.StatusOK, res)
}

// detail reads the review of key on the machine that r names. q can hold fold=1.
func (rt *ReviewRoutes) detail(r *http.Request, key string, kind review.ReviewKind, q url.Values) (d review.ReviewDetail, err error) {
	machine := rt.member(r)
	if machine == "" {
		return rt.engine.Get(r.Context(), key, kind, review.FoldOf(q))
	}
	if kind != "" {
		q.Set("kind", string(kind))
	}
	ctx, cancel := context.WithTimeout(r.Context(), reviewCallLimit)
	defer cancel()
	err = rt.d.Machines.Call(ctx, machine, http.MethodGet, "/v1/reviews/"+url.PathEscape(key)+"?"+q.Encode(), nil, &d)
	return d, err
}

// write runs the tracker writes on this machine. Only the home has the actions. It gives the failures as one text.
func (rt *ReviewRoutes) write(r *http.Request, writes []review.Write) string {
	if home := rt.home(); home != "" && home != rt.d.Machines.Self().Machine {
		return "Only the home writes to the tracker. The home is " + home + "."
	}
	who := WhoCalls(r, rt.engine.Machine())
	ctx := context.WithoutCancel(r.Context()) // a closed page does not stop the writes
	return review.Apply(writes, func(w review.Write) error {
		args, err := json.Marshal(w.Args)
		if err != nil {
			return err
		}
		_, err = rt.d.Acts.Run(ctx, w.Action, Call{Who: who, Args: args})
		return err
	})
}

func (rt *ReviewRoutes) updatePR(w http.ResponseWriter, r *http.Request) {
	var u review.PRUpdate
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &u) {
		return
	}
	res, err := rt.engine.UpdatePR(r.Context(), reviewKey(r), u)
	replyReview(w, http.StatusOK, res, err)
}

func (rt *ReviewRoutes) fix(w http.ResponseWriter, r *http.Request) {
	if k := reviewKind(r); k != "" && k != review.ReviewCode {
		WriteError(w, http.StatusBadRequest, "Only a code review has a merge conflict to fix.")
		return
	}
	round, err := rt.engine.Fix(r.Context(), reviewKey(r), nil)
	replyReview(w, http.StatusOK, round, err)
}

func (rt *ReviewRoutes) reply(w http.ResponseWriter, r *http.Request) {
	var rp review.CommentReply
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &rp) {
		return
	}
	c, err := rt.engine.Reply(reviewKey(r), r.PathValue("id"), rp)
	replyReview(w, http.StatusOK, c, err)
}

func (rt *ReviewRoutes) ready(w http.ResponseWriter, r *http.Request) {
	var rd review.ReviewReady
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &rd) {
		return
	}
	s, err := rt.engine.Ready(r.Context(), reviewKey(r), rd)
	replyReview(w, http.StatusOK, s, err)
}

func (rt *ReviewRoutes) plan(w http.ResponseWriter, r *http.Request) {
	var p review.PlanDoc
	if !Decode(w, r, maxReviewBody, "The body is not valid JSON: ", &p) {
		return
	}
	out, err := rt.engine.PutPlan(reviewKey(r), p)
	replyReview(w, http.StatusOK, out, err)
}

func replyReview[T any](w http.ResponseWriter, code int, v T, err error) {
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, code, v)
}
