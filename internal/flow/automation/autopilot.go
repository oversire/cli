package automation

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// The engine of autopilot on the home (OVERSIRE-1296). One look reads the switches, the runs and the reviews of all
// machines of the group, asks Decide and applies the actions.

const (
	// keepItems is how long a merged or a skipped item record stays.
	keepItems = 7 * 24 * time.Hour
	// mergeLimit is the time limit of a merge. A review that is still ready after it did not merge.
	mergeLimit = 10 * time.Minute
	reviewWait = 30 * time.Second
	// startSettle is how long a run that started with no answer can take to show up.
	startSettle = time.Minute
	// doneNote is the note of an item that the tracker shows as Done, with no merge of autopilot.
	doneNote = "Done in the tracker"
)

// The methods and the status codes of HTTP that the calls use. Only the edges import net/http.
const (
	methodGet  = "GET"
	methodPost = "POST"

	statusNotFound    = 404
	statusConflict    = 409
	statusUnavailable = 503
)

var autopilotActor = event.Actor{Type: event.ActorSystem, Name: "autopilot", Via: "daemon"} //nolint:gochecknoglobals // a fixed actor

// PilotDeps are the parts that the engine reads and calls.
type PilotDeps struct {
	Deps
	Queue    *queue.Queue
	Switch   *queue.Autopilot
	Runs     *runbook.Runs
	Books    *runbook.Definitions
	Bindings *binding.Index
	Group    *fleet.Roster                                     // for the review routes of the machine of the review
	Machine  func() string                                     // the sessions machine
	Sessions func(ctx context.Context) []session.DaemonSession // of all machines
	// Start starts the runbook of the step for the item.
	Start  func(ctx context.Context, key string, step queue.Step) (runbook.RunbookRun, error)
	Limits func() []Limit
	// Refresh reads the limits and the pace again.
	Refresh func(ctx context.Context)
	Rows    *session.Writer
}

// Pilot is the engine of autopilot. Look runs one at a time.
type Pilot struct {
	d       PilotDeps
	nextEnd time.Time       // the earliest end of a hold of the last look
	resent  map[string]bool // the keys with a merge that went a second time

	mu    sync.Mutex
	holds map[string][]queue.AutopilotHold // by project identifier
}

func NewPilot(d PilotDeps) *Pilot {
	return &Pilot{d: d, resent: map[string]bool{}, holds: map[string][]queue.AutopilotHold{}}
}

// Holds gives the steps of the project that wait for an agent.
func (p *Pilot) Holds(project string) []queue.AutopilotHold {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.holds[project]
}

type pilotMemory struct {
	LastLook time.Time       `json:"lastLook"`
	Back     map[string]bool `json:"back"` // key → the item went back to the order after a lost start
}

// look is what one look reads and collects.
type look struct {
	now      time.Time
	global   queue.QueueAutopilotGlobal
	limits   []Limit
	runs     runbook.GroupRuns
	sessions []session.DaemonSession
	back     map[string]bool
	wait     map[string]bool // the keys of a start with no run yet
	merges   []func() error  // they run after the starts
}

// project is one project of a look.
type project struct {
	pk, id string
	items  map[string]queue.QueueAutopilotItem // by upper-case key
	seen   map[string]seen
	order  []queue.Row
}

// seen is what a look read of one item.
type seen struct {
	machine string                // of its run or its worktree
	code    *review.ReviewSummary // nil: none, or not read
	plan    *review.ReviewSummary
	known   bool
}

// Look compares the switches with the work and acts.
func (p *Pilot) Look(ctx context.Context) error {
	errs := []error{p.heldRows(ctx)}
	m := pilotMemory{Back: map[string]bool{}}
	if err := p.d.Memory.Load("pilot", &m); err != nil {
		return err
	}
	records, global, err := p.d.Switch.Records()
	if err != nil {
		return err
	}
	items, err := p.d.Switch.Items()
	if err != nil {
		return err
	}
	now := p.d.Now()
	if p.d.Owns() {
		p.pauseRows(ctx, records, global, m.LastLook, now)
		m.LastLook = now
	}
	l := p.read(ctx, now, global, m.Back)
	snaps, err := p.d.projects()
	if err != nil {
		return err
	}
	errs = append(errs, p.all(ctx, l, snaps, records, items)...)
	for _, merge := range l.merges {
		errs = append(errs, merge())
	}
	if !p.d.Owns() {
		return errors.Join(errs...)
	}
	for _, i := range items {
		if (i.State == itemMerged || i.State == itemSkipped) && now.Sub(i.UpdatedAt) > keepItems {
			errs = append(errs, p.d.Switch.DeleteItem(i.Key))
		}
	}
	return errors.Join(append(errs, p.d.Memory.Save("pilot", m))...)
}

// read reads what the projects of one look share. It reads the limits again when a hold ended.
func (p *Pilot) read(ctx context.Context, now time.Time, global queue.QueueAutopilotGlobal, back map[string]bool) *look {
	if !p.nextEnd.IsZero() && !now.Before(p.nextEnd) {
		p.d.Refresh(ctx)
	}
	l := &look{now: now, global: global, limits: p.d.Limits(), runs: p.d.Runs.All(ctx), sessions: p.d.Sessions(ctx), back: back,
		wait: map[string]bool{}}
	p.nextEnd = time.Time{}
	for _, lim := range l.limits {
		if lim.Until != nil && lim.Until.After(now) && (p.nextEnd.IsZero() || lim.Until.Before(p.nextEnd)) {
			p.nextEnd = *lim.Until
		}
	}
	return l
}

// all acts for each project that is on or has work, and keeps the holds.
func (p *Pilot) all(ctx context.Context, l *look, snaps []work.Snap, records map[string]queue.QueueAutopilot, items []queue.QueueAutopilotItem) (errs []error) {
	holds := map[string][]queue.AutopilotHold{}
	for _, pk := range slices.Sorted(maps.Keys(records)) {
		rec := records[pk]
		pr := &project{pk: pk, items: map[string]queue.QueueAutopilotItem{}, seen: map[string]seen{}}
		busy := false
		for _, i := range items {
			if i.Project == pk {
				pr.items[strings.ToUpper(i.Key)] = i
				busy = busy || i.State == itemRunning || i.State == itemWaits
			}
		}
		n := slices.IndexFunc(snaps, func(s work.Snap) bool { return s.Summary.Ref.StoreKey() == pk })
		if rec.Mode != "on" && !busy || n < 0 || !scopeKnown(snaps[n], rec.Scope) {
			continue
		}
		pr.id = snaps[n].Summary.Identifier
		held, err := p.project(ctx, l, pr, snaps[n], rec)
		holds[pr.id] = held
		errs = append(errs, err)
	}
	p.mu.Lock()
	p.holds = holds
	p.mu.Unlock()
	return errs
}

// scopeKnown is false while the epic of the scope is not loaded.
func scopeKnown(s work.Snap, scope *queue.AutopilotScope) bool {
	return scope == nil || scope.Epic == "" || slices.ContainsFunc(s.Epics, func(e source.Epic) bool {
		return strings.EqualFold(e.ID, scope.Epic) || strings.EqualFold(e.Key, scope.Epic)
	})
}

// project decides for one project and applies the actions. It gives the holds.
func (p *Pilot) project(ctx context.Context, l *look, pr *project, snap work.Snap, rec queue.QueueAutopilot) ([]queue.AutopilotHold, error) {
	in, err := p.input(ctx, l, pr, snap, rec)
	if err != nil {
		return nil, err
	}
	if err := p.track(ctx, l, pr, &in); err != nil {
		return nil, err
	}
	actions := Decide(in)
	var held []queue.AutopilotHold
	for _, a := range actions {
		if a.Kind == ActHolds {
			held = append(held, queue.AutopilotHold{Step: string(a.Step), Agents: a.Agents, Until: a.Until})
		}
	}
	if !p.d.Owns() {
		return held, nil
	}
	return p.apply(ctx, l, pr, actions, held)
}

// input gives what Decide reads of the project, without the tracked items.
func (p *Pilot) input(ctx context.Context, l *look, pr *project, snap work.Snap, rec queue.QueueAutopilot) (Input, error) {
	set := p.d.Settings.Now()
	rec.Plans = p.d.Switch.Plans(rec)
	in := Input{Setting: &rec, Global: &l.global, Now: l.now, Slots: p.d.Queue.Slots(pr.pk), Limited: l.limits,
		HoldNoSpec: set.Project(pr.id).NoSpec == "hold", Signals: map[string]Signal{}, Agents: p.agents(pr.id)}
	// With no order, the relations or the sessions are not read: no start in this look.
	order, err := p.d.Queue.Order(ctx, pr.pk)
	if err != nil {
		p.d.Log.Debug("automations: autopilot: no order", "project", pr.id, "err", err) //nolint:sloglint // the line stays as it was
		return in, nil
	}
	pick, err := p.d.Queue.Next(ctx, pr.pk)
	if err != nil {
		return in, err
	}
	in.Order, in.MayStart, pr.order = order, pick.MayStart, order
	if rec.Scope != nil {
		in.Scope = queue.ScopeKeys(snap, *rec.Scope)
	}
	return in, nil
}

// track adds the tracked items of the project and the signals to in. A start that was lost comes first.
func (p *Pilot) track(ctx context.Context, l *look, pr *project, in *Input) error {
	for _, key := range slices.SortedFunc(maps.Keys(pr.items), work.KeyOrder) {
		item := pr.items[key]
		if item.State == itemRunning && item.Run == "" && item.Step != string(queue.StepMerge) {
			next, keep, err := p.lostStart(ctx, l, pr, item)
			if err != nil {
				return err
			}
			if !keep {
				delete(pr.items, key)
				continue
			}
			item, pr.items[key] = next, next
		}
		if item.Run != "" {
			delete(l.back, key) // the start of the run worked
		}
		in.Items = append(in.Items, item)
		if item.State == itemRunning || item.State == itemWaits || item.State == itemStopped {
			in.Signals[key] = p.signal(ctx, l, pr, item)
		}
	}
	for _, row := range in.Order {
		if _, _, known := l.runs.Of(row.Key); !known && pr.items[strings.ToUpper(row.Key)].Key == "" {
			in.Signals[strings.ToUpper(row.Key)] = Signal{Kind: SignalUnknown}
		}
	}
	return nil
}

// apply does the actions in their order. The merges run after the starts of all projects. It gives the holds: none when
// autopilot turned off.
func (p *Pilot) apply(ctx context.Context, l *look, pr *project, actions []Action, held []queue.AutopilotHold) ([]queue.AutopilotHold, error) {
	var errs []error
	for _, a := range actions {
		key := strings.ToUpper(a.Key)
		switch a.Kind {
		case ActStart:
			errs = append(errs, p.start(ctx, pr, key, a.Step, a.Why))
		case ActApprove:
			errs = append(errs, p.approve(ctx, pr, key))
		case ActMerge:
			l.merges = append(l.merges, func() error { return p.merge(ctx, l, pr, key) })
		case ActStop:
			errs = append(errs, p.stop(ctx, pr, key, a.Step, a.Reason, a.Note))
		case ActBack:
			errs = append(errs, p.edit(key, func(r *queue.QueueAutopilotItem) { r.State, r.Stop, r.Note = itemRunning, "", "" }))
		case ActWaits:
			errs = append(errs, p.edit(key, func(r *queue.QueueAutopilotItem) { r.State, r.Note = itemWaits, "Asks a question" }))
		case ActFinish:
			errs = append(errs, p.finish(ctx, l, pr, key))
		case ActHolds:
			p.paceRows(ctx, l, pr, a)
		case ActTurnOff:
			_, err := p.d.Switch.Off(ctx, autopilotActor, pr.id, a.Reason)
			held, errs = nil, append(errs, err)
		}
	}
	return held, errors.Join(errs...)
}

// agents gives the agents of the plan and of the ship runbook of the project.
func (p *Pilot) agents(project string) map[queue.Step][]string {
	out := map[queue.Step][]string{}
	for _, step := range []queue.Step{queue.StepPlan, queue.StepShip} {
		b, ok := p.book(project, step)
		if !ok {
			continue
		}
		for _, s := range b.Steps {
			if name := p.d.Books.AgentOf(s.Agent); !slices.Contains(out[step], name) {
				out[step] = append(out[step], name)
			}
		}
	}
	return out
}

func (p *Pilot) book(project string, step queue.Step) (settings.Runbook, bool) {
	if step == queue.StepPlan {
		return p.d.Books.Plan(project)
	}
	return p.d.Books.Ship(project)
}

// lostStart is for a record with no run id: the daemon stopped, or the answer of the start was lost. It takes the id of
// the run that it finds. With no run, the item goes back to the order one time, and then it stops. keep is false when
// the record is not an input of this look.
func (p *Pilot) lostStart(ctx context.Context, l *look, pr *project, item queue.QueueAutopilotItem) (queue.QueueAutopilotItem, bool, error) {
	key := strings.ToUpper(item.Key)
	run, ok, known := l.runs.Of(key)
	book, _ := p.book(pr.id, queue.Step(item.Step))
	switch {
	case ok && (run.State.Open() || run.Runbook.ID == book.ID && !run.Started.Before(item.UpdatedAt.Add(-time.Minute))):
		if !p.d.Owns() {
			return item, true, nil
		}
		item.Run = run.ID
		p.startedRow(ctx, pr, key, queue.Step(item.Step), run, "")
		return item, true, p.edit(key, func(r *queue.QueueAutopilotItem) { r.Run = run.ID })
	case !known || len(l.runs.Offline) > 0 || !p.d.Owns() || l.now.Sub(item.UpdatedAt) < startSettle:
		l.wait[key] = true
		return item, true, nil
	case l.back[key]:
		delete(l.back, key)
		item.State = itemStopped // this look does not start it again
		return item, true, p.stop(ctx, pr, key, queue.Step(item.Step), stopStartFailed, "The run of the step did not start.")
	}
	l.back[key] = true
	return item, false, p.d.Switch.DeleteItem(key)
}

// signal reads the run, the reviews and the session of the item.
func (p *Pilot) signal(ctx context.Context, l *look, pr *project, item queue.QueueAutopilotItem) Signal {
	key := strings.ToUpper(item.Key)
	run, ok, known := l.runs.Of(key)
	// The run of the record can be on a machine that does not answer.
	n := slices.IndexFunc(l.runs.Runs, func(r runbook.RunbookRun) bool { return item.Run != "" && r.ID == item.Run })
	if n < 0 && len(l.runs.Offline) > 0 && (item.Run != "" || item.Step != string(queue.StepMerge)) {
		known = false
	}
	s := seen{known: known && !l.wait[key]}
	if n >= 0 {
		s.machine = l.runs.Runs[n].Machine
	} else if b, found := p.d.Bindings.Get(key); found {
		s.machine = b.Machine
	}
	s.machine = cmp.Or(s.machine, p.d.Machine())
	var open *runbook.RunbookRun
	if ok && run.State.Open() {
		open = &run
	}
	if s.known {
		if item.Step == string(queue.StepPlan) {
			s.plan, s.known = p.review(ctx, s.machine, key, review.ReviewPlan)
		} else {
			s.code, s.known = p.review(ctx, s.machine, key, review.ReviewCode)
		}
	}
	pr.seen[key] = s
	limited := l.limited(key, open)
	it, err := p.d.Board.Item(key)
	done := err == nil && p.d.Board.Finished(it)
	return SignalOf(open, s.plan, s.code, limited, done, s.known)
}

// limited tells if a session of the item, or of the current step of its open run, is at a usage limit.
func (l *look) limited(key string, open *runbook.RunbookRun) bool {
	return slices.ContainsFunc(l.sessions, func(ses session.DaemonSession) bool {
		if ses.State != session.PhaseLimited {
			return false
		}
		if k, ok := session.ItemOf(ses); ok && strings.EqualFold(k, key) {
			return true
		}
		return open != nil && slices.ContainsFunc(open.Steps, func(r runbook.StepRun) bool { return r.Step == open.Current && r.DaemonSession == ses.ID })
	})
}

// review reads one review on its machine. ok is false when the machine does not answer. Only a 404 is "no review".
func (p *Pilot) review(ctx context.Context, machine, key string, kind review.ReviewKind) (*review.ReviewSummary, bool) {
	ctx, cancel := context.WithTimeout(ctx, reviewWait)
	defer cancel()
	var d review.ReviewDetail
	err := p.d.Group.Call(ctx, machine, methodGet, "/v1/reviews/"+url.PathEscape(key)+"?fold=1&kind="+string(kind), nil, &d)
	var remote *fleet.RemoteError
	switch {
	case err == nil:
		return &d.Summary, true
	case errors.As(err, &remote) && remote.Code == statusNotFound:
		return nil, true
	}
	p.d.Log.Debug("automations: autopilot: no review", "item", key, "machine", machine, "err", err) //nolint:sloglint // the line stays as it was
	return nil, false
}

// edit changes the record of key, when there is one.
func (p *Pilot) edit(key string, change func(*queue.QueueAutopilotItem)) error {
	return p.d.Switch.EditItem(key, func(r *queue.QueueAutopilotItem, ok bool) bool {
		if ok {
			change(r)
		}
		return ok
	})
}

// lost tells that the answer of a call did not come: the call can still work.
func lost(err error) bool {
	var remote *fleet.RemoteError
	return !errors.As(err, &remote) || remote.Code == statusUnavailable
}

// start writes the record first, so the item is taken, then starts the run.
func (p *Pilot) start(ctx context.Context, pr *project, key string, step queue.Step, why string) error {
	if !p.d.Owns() {
		return nil
	}
	err := p.d.Switch.EditItem(key, func(r *queue.QueueAutopilotItem, ok bool) bool {
		if !ok {
			// The item keeps its first start: the time to the merge counts from the Plan.
			*r = queue.QueueAutopilotItem{Key: key, Project: pr.pk, StartedAt: p.d.Now()}
		}
		r.Step, r.State, r.Stop, r.Note, r.Run = string(step), itemRunning, "", "", ""
		return true
	})
	if err != nil {
		return err
	}
	run, err := p.d.Start(ctx, key, step)
	switch {
	case errors.Is(err, fleet.ErrDown) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return nil // the next look reads the runs
	case err != nil:
		return p.stop(ctx, pr, key, step, stopStartFailed, err.Error())
	}
	p.startedRow(ctx, pr, key, step, run, why)
	return p.edit(key, func(r *queue.QueueAutopilotItem) { r.Run = run.ID })
}

// approve approves the plan that passed its review, then starts Ship.
func (p *Pilot) approve(ctx context.Context, pr *project, key string) error {
	s := pr.seen[key]
	if !p.d.Owns() {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, reviewWait)
	defer cancel()
	var round review.ReviewRound
	err := p.d.Group.Call(call, s.machine, methodPost, "/v1/reviews/"+url.PathEscape(key)+"/submit",
		review.SubmitReview{Kind: review.ReviewPlan, Verdict: review.VerdictApprove, PostToTracker: true}, &round)
	switch {
	case err != nil && lost(err):
		return nil
	case err != nil:
		return p.stop(ctx, pr, key, queue.StepPlan, stopPlanReview, err.Error())
	}
	why := ""
	if n := slices.IndexFunc(pr.order, func(r queue.Row) bool { return strings.EqualFold(r.Key, key) }); n >= 0 {
		why = pr.order[n].Why
	}
	return p.start(ctx, pr, key, queue.StepShip, why)
}

// merge merges the code that passed its review, on the machine of the review. It never pushes.
func (p *Pilot) merge(ctx context.Context, l *look, pr *project, key string) error {
	s := pr.seen[key]
	item := pr.items[key]
	if !p.d.Owns() || s.code == nil || !p.mayMerge(l.now, key, item) {
		return nil
	}
	if err := p.edit(key, func(r *queue.QueueAutopilotItem) {
		r.Step, r.State, r.Stop, r.Note = string(queue.StepMerge), itemRunning, "", ""
	}); err != nil {
		return err
	}
	it, err := p.d.Board.Item(key)
	if err != nil {
		return err
	}
	req := p.mergeRequest(it, s.code)
	return p.mergeResult(ctx, pr, key, s.machine, p.callMerge(ctx, s.machine, key, req))
}

// mayMerge tells if a merge call goes out. A record at the merge step had a call. It goes one more time when the review
// is still ready after the limit.
func (p *Pilot) mayMerge(now time.Time, key string, item queue.QueueAutopilotItem) bool {
	if item.Step != string(queue.StepMerge) || item.State != itemRunning {
		delete(p.resent, key)
		return true
	}
	if now.Sub(item.UpdatedAt) < mergeLimit || p.resent[key] {
		return false
	}
	p.resent[key] = true
	return true
}

// mergeRequest asks for a merge of the parts that are not merged.
func (p *Pilot) mergeRequest(it work.Item, code *review.ReviewSummary) review.MergeRequest {
	cleanup := p.d.Settings.Now().Project(it.Project.Summary.Identifier).Review.Cleanup
	req := review.MergeRequest{RemoveGroup: cleanup == nil || *cleanup}
	for _, part := range code.Parts {
		if part.State != review.ReviewMerged {
			req.Items = append(req.Items, part.Key)
		}
	}
	return req
}

// callMerge gives a conflict error for an answer that tells that the merge did not apply.
func (p *Pilot) callMerge(ctx context.Context, machine, key string, req review.MergeRequest) error {
	call, cancel := context.WithTimeout(ctx, mergeLimit)
	defer cancel()
	var res review.MergeResult
	err := p.d.Group.Call(call, machine, methodPost, "/v1/reviews/"+url.PathEscape(key)+"/merge", req, &res)
	if err != nil || res.Merged {
		return err
	}
	var files []string
	for _, r := range res.Repos {
		if r.Result == review.MergeStopped {
			files = append(files, r.ConflictFiles...)
		}
	}
	return &fleet.RemoteError{Code: statusConflict,
		Text: cmp.Or(strings.Join(files, ", "), res.Error, "The merge did not apply.")}
}

// mergeResult reads the review: it tells what the merge call did. err is the error of the call.
func (p *Pilot) mergeResult(ctx context.Context, pr *project, key, machine string, err error) error {
	now, known := p.review(ctx, machine, key, review.ReviewCode)
	switch {
	case !known || now == nil:
		return nil
	case now.State == review.ReviewMerged:
		return p.merged(ctx, pr, key, now)
	case err == nil || lost(err) && now.State != review.ReviewConflict:
		return nil
	}
	note := "The code conflicts with the base branch"
	var remote *fleet.RemoteError
	if errors.As(err, &remote) {
		note = remote.Text
	}
	return p.stop(ctx, pr, key, queue.StepMerge, stopMergeConflict, note)
}

// finish closes the record of an item that is merged or Done.
func (p *Pilot) finish(ctx context.Context, l *look, pr *project, key string) error {
	item, s := pr.items[key], pr.seen[key]
	// The merge of autopilot: the record tells it, also after a stop between the merge and the row.
	if item.Step == string(queue.StepMerge) && item.State == itemRunning {
		switch {
		case !s.known:
			return nil
		case s.code != nil && s.code.State == review.ReviewMerged:
			return p.merged(ctx, pr, key, s.code)
		}
	}
	return p.edit(key, func(r *queue.QueueAutopilotItem) { r.State, r.Stop, r.Note = itemMerged, "", doneNote })
}

// merged sets the item Done, writes the row of the merge and then the record. Each part can run again.
func (p *Pilot) merged(ctx context.Context, pr *project, key string, review *review.ReviewSummary) error {
	if err := p.done(ctx, key); err != nil {
		return fmt.Errorf("Autopilot: could not set %s to Done: %w", key, err) //nolint:staticcheck // a person reads the text
	}
	// The row has the time of the merge, so a second write is the same row.
	at := pr.items[key].UpdatedAt
	times := []*time.Time{review.MergedAt}
	for _, part := range review.Parts {
		times = append(times, part.MergedAt)
	}
	if latest := slices.MaxFunc(times, func(a, b *time.Time) int { return unix(a).Compare(unix(b)) }); latest != nil {
		at = *latest
	}
	var repos []string
	commits := 0
	add := func(name string) {
		if !slices.Contains(repos, name) {
			repos = append(repos, name)
		}
	}
	for _, r := range review.Landed {
		add(r.Name)
		commits += r.Commits
	}
	if len(repos) == 0 {
		for _, r := range review.Repos {
			add(r.Name)
		}
	}
	p.row(ctx, queue.KindAutopilotItemMerged, fmt.Sprintf("autopilot:%s:merged:%d", key, at.Unix()), key, pr.id,
		"Autopilot merged "+key+": "+strings.Join(repos, ", "), map[string]any{"project": pr.id, "repos": repos, "commits": commits})
	delete(p.resent, key)
	return p.edit(key, func(r *queue.QueueAutopilotItem) {
		r.Step, r.State, r.Stop, r.Note = string(queue.StepMerge), itemMerged, "", ""
	})
}

func unix(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// done sets the item and its open sub-items to Done.
func (p *Pilot) done(ctx context.Context, key string) error {
	it, err := p.d.Board.Item(key)
	if err != nil || p.d.Board.Finished(it) {
		return err
	}
	to, ok := p.d.Board.Named(it, "done")
	if !ok {
		return nil
	}
	return p.d.Board.SetStatus(ctx, autopilotActor, it, to, true)
}

var stopLabels = map[string]string{ //nolint:gochecknoglobals // a fixed table
	stopDecision: "a decision", stopBlocked: "a failed test", stopReviewGaps: "review gaps",
	stopStepEnded: "a step with no verdict", stopMergeConflict: "a merge conflict", stopAccountLimit: "an account limit",
	stopStartFailed: "a failed start", stopPlanReview: "a plan review"}

var stepNames = map[queue.Step]string{queue.StepPlan: "Plan", queue.StepShip: "Ship", queue.StepMerge: "Merge"} //nolint:gochecknoglobals // a fixed table

// stop stops the item for you. Its slot goes on. One row for each id.
func (p *Pilot) stop(ctx context.Context, pr *project, key string, step queue.Step, reason, note string) error {
	if !p.d.Owns() {
		return nil
	}
	stamp := ""
	err := p.d.Switch.EditItem(key, func(r *queue.QueueAutopilotItem, ok bool) bool {
		if !ok {
			*r = queue.QueueAutopilotItem{Key: key, Project: pr.pk, StartedAt: p.d.Now()}
		}
		stamp = cmp.Or(r.Run, strconv.FormatInt(r.StartedAt.Unix(), 10))
		r.Step, r.State, r.Stop, r.Note = string(step), itemStopped, reason, app.ClipWithEllipsis(strings.Join(strings.Fields(note), " "), 500)
		return true
	})
	if err != nil {
		return err
	}
	payload := map[string]any{"project": pr.id, "step": step, "reason": reason}
	if note != "" {
		payload["note"] = app.Clip(note, 200)
	}
	p.row(ctx, queue.KindAutopilotItemStopped, "autopilot:"+key+":stopped:"+reason+":"+stamp, key, pr.id,
		"Autopilot stopped "+key+" at "+stepNames[step]+": "+stopLabels[reason], payload)
	return nil
}

func (p *Pilot) startedRow(ctx context.Context, pr *project, key string, step queue.Step, run runbook.RunbookRun, why string) {
	payload := map[string]any{"project": pr.id, "step": step, "runbook": run.Runbook.ID, "run": run.ID, "slots": p.d.Queue.Slots(pr.pk)}
	summary := "Autopilot started " + key + " at " + stepNames[step]
	if why != "" {
		payload["why"] = why
		summary += " (" + why + ")"
	}
	p.row(ctx, queue.KindAutopilotItemStarted, "autopilot:"+key+":started:"+string(step)+":"+run.ID, key, pr.id, summary, payload)
}

// paceRows writes one pace.held row for each account of the pace that stops a start of the project (OVERSIRE-1145).
func (p *Pilot) paceRows(ctx context.Context, l *look, pr *project, a Action) {
	if a.Key == "" {
		return
	}
	for _, lim := range l.limits {
		if lim.Why == whyLimit || !slices.Contains(a.Agents, lim.Agent) {
			continue
		}
		account := cmp.Or(lim.Account, "-")
		state := pace.PaceLevel(lim.Why)
		if lim.Why == "reserve" {
			state = pace.PaceAtReserve
		}
		payload := map[string]any{"account": account, "work": pace.PaceWorkAutopilot, "state": state, "project": pr.id}
		stamp := "-"
		if lim.Until != nil {
			payload["until"], stamp = lim.Until, strconv.FormatInt(lim.Until.Unix(), 10)
		}
		if lim.Harness != "" {
			payload["harness"] = lim.Harness
		}
		if lim.Window != "" {
			payload["window"] = lim.Window
		}
		p.row(ctx, pace.KindPaceHeld, "pace:held:"+a.Key+":"+account+":"+stamp, a.Key, pr.id,
			"Autopilot held the start of "+a.Key+" at "+stepNames[a.Step]+": "+p.d.Switch.HoldText(lim.Why, lim.Agent, lim.Until), payload)
	}
}

// pauseRows writes the row of each pause that ended after the last look.
func (p *Pilot) pauseRows(ctx context.Context, records map[string]queue.QueueAutopilot, g queue.QueueAutopilotGlobal, last, now time.Time) {
	ended := func(until *time.Time) bool {
		return until != nil && !last.IsZero() && until.After(last) && !until.After(now)
	}
	for _, r := range records {
		if r.Mode == "on" && ended(r.PausedUntil) {
			p.row(ctx, queue.KindAutopilotResumed, fmt.Sprintf("autopilot:%s:resumed:%d", strings.ToLower(r.Identifier), r.PausedUntil.Unix()), "",
				r.Identifier, "Autopilot of "+r.Identifier+" resumed: the pause ended", map[string]any{"project": r.Identifier, "reason": "pause-ended"})
		}
	}
	if ended(g.PausedUntil) {
		p.row(ctx, queue.KindAutopilotResumedAll, fmt.Sprintf("autopilot:all:resumed:%d", g.PausedUntil.Unix()), "", "",
			"All projects resumed: the pause ended", map[string]any{"reason": "pause-ended"})
	}
}

// row writes a row of autopilot with a fixed id: the events table keeps one.
func (p *Pilot) row(ctx context.Context, kind, id, key, project, summary string, payload map[string]any) {
	raw, _ := json.Marshal(payload) // maps of plain values
	p.d.Rows.Add(ctx, event.Draft{ID: id, Kind: kind, At: p.d.Now(), ActorType: autopilotActor.Type, Actor: autopilotActor.Name,
		Via: autopilotActor.Via, Item: key, Project: project, Summary: summary, Payload: raw})
}
