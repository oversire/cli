package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/fleet"
)

// The reviews of the other machines of the group (OVERSIRE-1199): one request with ?machine=<member> goes to that
// member, and the list with ?all=1 asks each member.

const (
	reviewListLimit  = 5 * time.Second
	reviewCallLimit  = 30 * time.Second
	reviewMergeLimit = 10 * time.Minute
)

// reviewMachines is "My machines" (fleet.Roster).
type reviewMachines interface {
	Members
	Members() []fleet.GroupMember
	Info() (id, home string)
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

func (rt *ReviewRoutes) home() string {
	_, home := rt.d.Machines.Info()
	return home
}

// member gives the other machine that the request names, or "".
func (rt *ReviewRoutes) member(r *http.Request) string {
	if m := r.URL.Query().Get("machine"); m != rt.d.Machines.Self().Machine {
		return m
	}
	return ""
}

// onMachine runs next for this machine, and passes a request that names a member to that member.
func (rt *ReviewRoutes) onMachine(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rt.member(r) == "" {
			next(w, r)
			return
		}
		a := rt.forward(r, reviewCallLimit)
		if a.ok() && r.Method != http.MethodGet {
			// A comment of a plan has a block anchor. The answer of each other write has no kind.
			var c struct{ Anchor review.Anchor }
			kind := reviewKind(r)
			if json.Unmarshal(a.body.Bytes(), &c) == nil && c.Anchor.IsPlan() {
				kind = review.ReviewPlan
			}
			rt.changed(r, review.EventReviewChanged, kind)
		}
		a.send(w)
	}
}

// forward passes r to the member that it names and keeps the answer.
func (rt *ReviewRoutes) forward(r *http.Request, limit time.Duration) *memberAnswer {
	a := &memberAnswer{header: http.Header{}, status: http.StatusOK}
	OnMember(rt.d.Machines, limit, nil)(a, r)
	// An old member refuses a field that it does not know.
	if a.status == http.StatusBadRequest && strings.Contains(a.body.String(), "unknown field") {
		a = &memberAnswer{header: http.Header{}}
		WriteError(a, http.StatusConflict, "Update oversire on "+rt.member(r)+".")
	}
	return a
}

// callReview gives the result of local, or of the same request with body on the member that r names. When ok is
// false, the error is in w.
func callReview[T any](rt *ReviewRoutes, w http.ResponseWriter, r *http.Request, limit time.Duration, body any, local func() (T, error)) (out T, ok bool) {
	machine := rt.member(r)
	if machine == "" {
		out, err := local()
		if err != nil {
			Fail(w, err)
		}
		return out, err == nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		Fail(w, err)
		return out, false
	}
	fwd := r.Clone(r.Context())
	fwd.Body, fwd.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	a := rt.forward(fwd, limit)
	if !a.ok() {
		a.send(w)
		return out, false
	}
	if err := json.Unmarshal(a.body.Bytes(), &out); err != nil {
		WriteError(w, http.StatusBadGateway, machine+" does not answer.")
		return out, false
	}
	return out, true
}

// changed sends the frame of a write on a member: the frames of the member do not reach the clients of this daemon.
func (rt *ReviewRoutes) changed(r *http.Request, event string, kind review.ReviewKind) {
	rt.engine.Notify(review.ReviewEvent{Type: "review", Event: event, Key: reviewKey(r), Kind: cmp.Or(kind, review.ReviewCode), Machine: rt.member(r)})
}

// memberAnswer is the answer of a member, held until this daemon sends it.
type memberAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *memberAnswer) Header() http.Header         { return a.header }
func (a *memberAnswer) WriteHeader(status int)      { a.status = status }
func (a *memberAnswer) Write(b []byte) (int, error) { return a.body.Write(b) }
func (a *memberAnswer) ok() bool                    { return a.status/100 == 2 }

func (a *memberAnswer) send(w http.ResponseWriter) {
	maps.Copy(w.Header(), a.header)
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes())
}

// foldSetting folds the sub-items of each project, but not of a project with foldSubitems off.
func (rt *ReviewRoutes) foldSetting() review.Fold {
	f := review.Fold{On: true}
	for key, p := range rt.d.Settings().Projects.Settings {
		if p.FoldSubitems != nil && !*p.FoldSubitems {
			f.Except = append(f.Except, key)
		}
	}
	slices.Sort(f.Except)
	return f
}

// listAll joins the lists of all machines. A machine that fails has its error, and the others still show.
func (rt *ReviewRoutes) listAll(w http.ResponseWriter, r *http.Request) {
	kind, merged, fold := reviewKind(r), r.URL.Query().Get("merged") == "1", rt.foldSetting()
	page, err := rt.listHere(r.Context(), kind, fold, merged)
	if err != nil {
		Fail(w, err)
		return
	}
	q := url.Values{"fold": {"1"}}
	if len(fold.Except) > 0 {
		q.Set("nofold", strings.Join(fold.Except, ","))
	}
	if kind != "" {
		q.Set("kind", string(kind))
	}
	if merged {
		q.Set("merged", "1")
	}
	keys := r.URL.Query().Get("keys")
	if keys != "" {
		q.Set("keys", keys)
	}
	self := rt.d.Machines.Self().Machine
	var others []string
	for _, m := range rt.d.Machines.Members() {
		if m.Machine != self {
			others = append(others, m.Machine)
		}
	}
	pages, errs := make([]review.ReviewsPage, len(others)), make([]error, len(others))
	ctx, cancel := context.WithTimeout(r.Context(), reviewListLimit)
	defer cancel()
	var wg sync.WaitGroup
	for i, m := range others {
		wg.Go(func() {
			errs[i] = rt.d.Machines.Call(ctx, m, http.MethodGet, "/v1/reviews?"+q.Encode(), nil, &pages[i])
		})
	}
	wg.Wait()

	for i := range page.NotPushed {
		page.NotPushed[i].Machine = self
	}
	page.Machines = []review.ReviewMachine{{Machine: self}}
	for i, m := range others {
		page.Machines = append(page.Machines, review.ReviewMachine{Machine: m, Error: memberError(m, errs[i])})
		if errs[i] != nil {
			continue
		}
		page.Reviews = append(page.Reviews, pages[i].Reviews...)
		for _, n := range pages[i].NotPushed {
			n.Machine = m
			page.NotPushed = append(page.NotPushed, n)
		}
	}
	page.Reviews = withKeys(page.Reviews, keys) // an old member ignores the query
	review.SortReviews(page.Reviews)
	WriteJSON(w, http.StatusOK, page)
}

// memberError is why a call to a member failed, or "" with no error.
func memberError(machine string, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, fleet.ErrDown) {
		return machine + " does not answer."
	}
	if re, ok := errors.AsType[*fleet.RemoteError](err); ok && re.Code == http.StatusNotFound {
		return "Update oversire on " + machine + "."
	}
	return err.Error()
}
