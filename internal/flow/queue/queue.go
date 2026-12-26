// Package queue holds the work queue of the projects (OVERSIRE-1273): the lanes, the pins, the map order, the start of
// an entry, the queue rules and the Planner plan changes. The records are in the home store.
package queue

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	defaultSlots     = 3
	defaultHoldLimit = 2 * 3600
	maxKeys          = 50
	factsWait        = 15 * time.Second
)

// Options holds what a Queue reads and calls.
type Options struct {
	Board     *work.Board
	Relations *work.Relations
	Settings  *settings.Book
	Store     *fleet.Records
	Device    func() string // the writer of the records
	Desk      *launch.Desk
	Books     *runbook.Definitions
	Runs      *runbook.Starter
	CIPassed  func(key string) bool // the CI of the pull requests of the item passed
	AreaHolds func() bool           // a cloud account reads the code areas of the items
	// Cloud gives the device id of the cloud sign-in, and if the link to the cloud is live.
	Cloud func(ctx context.Context) (device string, live bool)
	Now   func() time.Time
	Log   *slog.Logger
}

// Queue is the work queue. It starts an entry only on Start: the autopilot calls it.
type Queue struct {
	o           Options
	lanes       fleet.Collection[QueueLane]
	states      fleet.Collection[QueueLaneState]
	triggers    fleet.Collection[QueueTrigger]
	planner     fleet.Collection[PlannerSettings]
	suggestions fleet.Collection[Suggestion]
	areas       fleet.Collection[itemAreas]
	catalogs    fleet.Collection[areaCatalog]

	mu       sync.Mutex // one change of the records at a time
	released map[string]bool
	starts   sync.Map // by key: one start of a key at a time
}

// itemAreas and areaCatalog are the parts of the area records that the queue reads.
type (
	itemAreas struct {
		Item  session.ItemRef `json:"item"`
		Areas []string        `json:"areas"`
	}
	areaCatalog struct {
		Areas []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"areas"`
	}
)

func New(o Options) *Queue {
	return &Queue{o: o, released: map[string]bool{},
		lanes:       fleet.NewCollection[QueueLane](o.Store, "queue-lanes", o.Device),
		states:      fleet.NewCollection[QueueLaneState](o.Store, CollectionQueueLaneState, o.Device),
		triggers:    fleet.NewCollection[QueueTrigger](o.Store, "queue-triggers", o.Device),
		planner:     fleet.NewCollection[PlannerSettings](o.Store, "planner-settings", o.Device),
		suggestions: fleet.NewCollection[Suggestion](o.Store, "suggestions", o.Device),
		areas:       fleet.NewCollection[itemAreas](o.Store, "item-areas", o.Device),
		catalogs:    fleet.NewCollection[areaCatalog](o.Store, "area-catalog", o.Device),
	}
}

// now has no fraction of a second: the app reads none.
func (q *Queue) now() time.Time { return q.o.Now().UTC().Truncate(time.Second) }

// facts is what runs on the sessions machine.
type facts struct {
	sessions []session.DaemonSession
	runs     []runbook.RunbookRun // the open runs
}

func (q *Queue) facts(ctx context.Context) (facts, error) {
	ctx, cancel := context.WithTimeout(ctx, factsWait)
	defer cancel()
	machine := q.o.Desk.Machine()
	var page session.DaemonSessionsPage
	var f facts
	err := q.o.Desk.Call(ctx, machine, "GET", "/v1/sessions?schema=3", nil, &page)
	if err == nil {
		err = q.o.Desk.Call(ctx, machine, "GET", "/v1/runbook-runs?open=1", nil, &f.runs)
	}
	f.sessions = page.Sessions
	return f, err
}

// keysOf gives the items that the session works on. An Enhance or Refine session does not work on its item.
func keysOf(s session.DaemonSession) []string {
	if strings.HasPrefix(s.Key, "enhance:") || strings.HasPrefix(s.Key, "refine:") {
		return nil
	}
	if keys := session.PlanItems(s); len(keys) > 0 {
		return keys
	}
	if k, ok := session.ItemOf(s); ok {
		return []string{k}
	}
	return nil
}

// live tells that a session or a run of the item key is not at its end.
func (f facts) live(key string) bool {
	return slices.ContainsFunc(f.sessions, func(s session.DaemonSession) bool { return session.Live(s) && slices.Contains(keysOf(s), key) }) ||
		slices.ContainsFunc(f.runs, func(r runbook.RunbookRun) bool { return r.Item.Key == key })
}

// ran tells that the entry runs already, from a time after since: its Work session, or an open run of its runbook.
func (f facts) ran(e QueueEntry, since time.Time) bool {
	return slices.ContainsFunc(f.sessions, func(s session.DaemonSession) bool {
		at := s.UpdatedAt
		if s.StartedAt != nil {
			at = *s.StartedAt
		}
		return s.Key == "work:"+e.Key && session.Live(s) && !at.Before(since)
	}) || slices.ContainsFunc(f.runs, func(r runbook.RunbookRun) bool {
		return r.Item.Key == e.Key && e.Runbook != "" && r.Runbook.ID == e.Runbook && !r.Started.Before(since)
	})
}

// view is one project at one time.
type view struct {
	q         *Queue
	snap      work.Snap
	projects  []work.Snap
	facts     facts
	plan      work.Plan
	nodes     map[string]work.PlanNode
	areas     map[string][]string // the code areas by item key; empty with no cloud
	busyAreas map[string]string   // a code area that a running item holds → the key
}

func (q *Queue) view(snap work.Snap, f facts) (*view, error) {
	projects, err := q.o.Board.Projects()
	if err != nil {
		return nil, err
	}
	v := &view{q: q, snap: snap, projects: projects, facts: f, nodes: map[string]work.PlanNode{}, areas: map[string][]string{},
		busyAreas: map[string]string{}, plan: q.o.Board.Plan(snap, work.PlanScope{}, q.o.Relations, work.Signals{})}
	for _, n := range v.plan.Nodes() {
		v.nodes[n.Key] = n
	}
	return v, v.readAreas()
}

// readAreas reads the code areas. A feature area that two items can hold at the same time holds no entry.
func (v *view) readAreas() error {
	if !v.q.o.AreaHolds() {
		return nil
	}
	records, err := v.q.areas.All()
	if err != nil {
		return err
	}
	for _, r := range records {
		v.areas[strings.ToUpper(r.Item.Key)] = r.Areas
	}
	pk := v.snap.Summary.Ref.StoreKey()
	planner, _, err := v.q.planner.Get(pk)
	if err != nil {
		return err
	}
	catalog, _, err := v.q.catalogs.Get(pk)
	if err != nil {
		return err
	}
	shared := map[string]bool{}
	if planner.SharedFeature == "parallel" {
		for _, a := range catalog.Areas {
			shared[a.Name] = a.Kind == "feature" // an unknown kind acts as core
		}
	}
	for _, k := range v.running() {
		for _, a := range v.areas[k] {
			if v.busyAreas[a] == "" && !shared[a] {
				v.busyAreas[a] = k
			}
		}
	}
	return nil
}

// running gives the items of the project that hold a slot: a session that works or waits, or a run with a step that
// runs. A released item holds none.
func (v *view) running() []string {
	prefix := strings.ToUpper(v.snap.Summary.Identifier) + "-"
	out := map[string]bool{}
	for _, s := range v.facts.sessions {
		switch s.State {
		case session.PhaseStarting, session.PhaseWorking, session.PhaseWaiting, session.PhaseLimited:
			for _, k := range keysOf(s) {
				out[k] = true
			}
		}
	}
	for _, r := range v.facts.runs {
		if r.State == runbook.RunRunning {
			out[r.Item.Key] = true
		}
	}
	v.q.mu.Lock()
	defer v.q.mu.Unlock()
	maps.DeleteFunc(out, func(k string, _ bool) bool { return !strings.HasPrefix(k, prefix) || v.q.released[k] })
	return slices.Sorted(maps.Keys(out))
}

func (v *view) slots() int { return v.q.Slots(v.snap.Summary.Ref.StoreKey()) }

// Slots gives how many sessions of the project of the store key run at a time.
func (q *Queue) Slots(pk string) int {
	n, ok := q.o.Settings.Now().Agents.Slots[pk]
	if !ok {
		return defaultSlots
	}
	return max(1, n)
}

// startRule gives the start rule of the project, or "" when the project has no queue rules.
func (v *view) startRule() string {
	r := v.q.o.Settings.Now().Project(v.snap.Summary.Identifier).Queue
	if r == (settings.QueueRules{}) {
		return ""
	}
	return cmp.Or(r.StartWhen, QueueSlot)
}

// item finds a loaded item of all projects.
func (v *view) item(key string) (work.Snap, source.Item, bool) {
	for _, s := range v.projects {
		if i := slices.IndexFunc(s.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, key) }); i >= 0 {
			return s, s.Items[i], true
		}
	}
	return work.Snap{}, source.Item{}, false
}

// holds tells if a start condition holds now. above is the last item that started in the lane, or "".
func (v *view) holds(condition, above string) bool {
	switch condition {
	case QueueSlot:
		return true
	case QueueCIPassed:
		return above == "" || v.done(above) || v.q.o.CIPassed(above)
	case QueueDone:
		return above == "" || v.done(above)
	case QueueTonight:
		h := v.q.o.Now().In(time.Local).Hour()
		return h >= 22 || h < 6
	}
	return false
}

func (v *view) done(key string) bool {
	s, i, ok := v.item(key)
	return ok && s.Closed(i.StatusOptionID)
}

// hold tells why the key does not start. ok is false when nothing holds it.
func (v *view) hold(key, runbookID string) (hold, bool) {
	if s, i, ok := v.item(key); ok && runbookID != "plan" {
		if state, unplanned := s.Unplanned(i); unplanned {
			return hold{planFirst: state}, true
		}
	}
	open, loaded := v.q.o.Board.Blockers(v.q.o.Relations, key)
	switch {
	case !loaded:
		return hold{unread: true}, true
	case len(open) > 0:
		return hold{waits: open}, true
	}
	return v.areaHold(key)
}

func (v *view) areaHold(key string) (hold, bool) {
	for _, a := range v.areas[key] {
		if k := v.busyAreas[a]; k != "" && k != key {
			return hold{area: a, runs: k}, true
		}
	}
	return hold{}, false
}

// choice is what a lane does now.
type choice struct {
	next  string // the first entry with no hold
	start string // next, when a slot is free and its condition holds
	holds map[string]hold
}

// pick chooses in the lane. The condition keeps the lane order: a later entry does not pass the next entry because of
// it. The start rule of the project wins over the condition of the entry.
func (v *view) pick(lane QueueLane, above string) choice {
	c := choice{holds: map[string]hold{}}
	condition := ""
	for _, e := range lane.Entries {
		if h, held := v.hold(e.Key, e.Runbook); held {
			c.holds[e.Key] = h
		} else if c.next == "" {
			c.next, condition = e.Key, e.Condition
		}
	}
	if c.next != "" && len(v.running()) < v.slots() && v.holds(cmp.Or(v.startRule(), condition), above) {
		c.start = c.next
	}
	return c
}

// order gives the map order of the project with the pins.
func (v *view) order(pins []string) mapOrder {
	return mapOrder{nodes: v.nodes, pins: pins, priority: func(key string) string {
		_, i, _ := v.item(key)
		return i.Fields[source.FieldPriority]
	}}
}

// sort puts the entries of the lane in the order of the map. With no relation read, the map order is not known: the lane
// keeps its order.
func (v *view) sort(lane *QueueLane) {
	if !v.plan.Read() {
		return
	}
	entries := map[string]QueueEntry{}
	keys := make([]string, len(lane.Entries))
	for i, e := range lane.Entries {
		keys[i], entries[e.Key] = e.Key, e
	}
	for i, k := range v.order(lane.Pins).sorted(keys) {
		lane.Entries[i] = entries[k]
	}
}

// Lanes gives the lanes, sorted by identifier.
func (q *Queue) Lanes() ([]QueueLane, error) {
	all, err := q.lanes.All()
	return slices.SortedFunc(maps.Values(all), func(a, b QueueLane) int { return strings.Compare(a.Identifier, b.Identifier) }), err
}

// entry finds the lane and the place of the key. i is -1 when the key is in no lane.
func (q *Queue) entry(key string) (lane QueueLane, i int, err error) {
	lanes, err := q.Lanes()
	for _, l := range lanes {
		if i := slices.IndexFunc(l.Entries, func(e QueueEntry) bool { return e.Key == key }); i >= 0 {
			return l, i, err
		}
	}
	return QueueLane{}, -1, err
}

// write keeps the lane. A lane with no entry and no pin stays only with a state. The caller holds q.mu.
func (q *Queue) write(l QueueLane) error {
	old, had, err := q.lanes.Get(l.Project)
	if err != nil {
		return err
	}
	if len(l.Entries) == 0 && len(l.Pins) == 0 {
		state, hasState, err := q.states.Get(l.Project)
		if err != nil {
			return err
		}
		if state.LastStarted == "" && state.Error == "" {
			if hasState {
				err = q.states.Delete(l.Project)
			}
			if had {
				err = cmp.Or(err, q.lanes.Delete(l.Project))
			}
			return err
		}
	}
	if l.Entries == nil {
		l.Entries = []QueueEntry{}
	}
	if had && reflect.DeepEqual(old, l) {
		return nil
	}
	return q.lanes.Put(l.Project, l)
}

// change edits the lane of the project of v, sorts it and writes it.
func (q *Queue) change(v *view, edit func(*QueueLane)) (QueueLane, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	pk := v.snap.Summary.Ref.StoreKey()
	l, ok, err := q.lanes.Get(pk)
	if err != nil {
		return l, err
	}
	if !ok {
		l = QueueLane{Project: pk, Identifier: v.snap.Summary.Identifier}
	}
	edit(&l)
	v.sort(&l)
	return l, q.write(l)
}

// Place gives the place of the item key in the queue, with the reason of queue.list.
func (q *Queue) Place(key string) (QueueFact, bool) {
	l, i, err := q.entry(key)
	if err != nil || i < 0 {
		return QueueFact{}, false
	}
	out := QueueFact{Project: l.Identifier, Position: i + 1, Length: len(l.Entries), Condition: l.Entries[i].Condition}
	f, err := q.facts(context.Background())
	if err != nil {
		q.o.Log.Debug("queue: place", "err", err)
	}
	// A lane of a project that is not loaded gives no reason.
	if v, ok, err := q.laneView(l, f); ok && err == nil {
		state, _, _ := q.states.Get(l.Project)
		out.Waits = v.listLane(l, state).Entries[i].Waits
	}
	return out, true
}

// laneView gives the view of the project of a lane. ok is false when the project is not loaded.
func (q *Queue) laneView(l QueueLane, f facts) (v *view, ok bool, err error) {
	projects, err := q.o.Board.Projects()
	i := slices.IndexFunc(projects, func(s work.Snap) bool { return s.Summary.Ref.StoreKey() == l.Project })
	if err != nil || i < 0 {
		return nil, false, err
	}
	v, err = q.view(projects[i], f)
	return v, err == nil, err
}

// row writes the row of a change of the queue.
func (q *Queue) row(ctx context.Context, who event.Actor, verb, kind, key, project, summary string, payload map[string]any) {
	raw, _ := json.Marshal(payload) // strings, numbers and bools
	row := event.Draft{Kind: kind, Item: key, Project: strings.ToLower(project), Summary: summary, Payload: raw}
	q.o.Board.Wrote(ctx, who, verb, &row, vendors.VendorRefresh{})
}

// Added is what Add did with the keys. Each list is in the given order.
type Added struct {
	Added   []string `json:"added"`
	Queued  []string `json:"queued"`  // the keys that were in the queue
	Unknown []string `json:"unknown"` // the keys of no tracked project
}

// Add adds the items, in the given order, as one block in the lane of each project (OVERSIRE-1089): the first new key of
// a lane goes to its priority place, each next one right after it. The lane then follows the map order.
func (q *Queue) Add(ctx context.Context, who event.Actor, keys []string, runbookID string) (Added, error) {
	r := Added{Added: []string{}, Queued: []string{}, Unknown: []string{}}
	with := ""
	if runbookID != "" {
		b, err := q.o.Books.Find(runbookID)
		if err != nil {
			return r, err
		}
		with = " with " + b.Name
	}
	lanes, err := q.add(&r, keys, runbookID)
	if err != nil {
		return r, err
	}
	// One queue.added row for each added key.
	for _, k := range r.Added {
		for _, l := range lanes {
			if i := slices.IndexFunc(l.Entries, func(e QueueEntry) bool { return e.Key == k }); i >= 0 {
				payload := map[string]any{"lane": l.Identifier, "position": i, "batch": len(keys)}
				if runbookID != "" {
					payload["runbook"] = runbookID
				}
				q.row(ctx, who, "add", KindQueueAdded, k, l.Identifier, "Added "+k+" to the queue of "+l.Identifier+with, payload)
			}
		}
	}
	return r, nil
}

func (q *Queue) add(r *Added, keys []string, runbookID string) ([]QueueLane, error) {
	all, err := q.Lanes()
	if err != nil {
		return nil, err
	}
	queued := map[string]bool{}
	for _, l := range all {
		for _, e := range l.Entries {
			queued[e.Key] = true
		}
	}
	projects, err := q.o.Board.Projects()
	if err != nil {
		return nil, err
	}
	var out []QueueLane
	for _, b := range q.blocks(r, keys, runbookID, queued, projects) {
		v, err := q.view(b.snap, facts{})
		if err != nil {
			return nil, err
		}
		l, err := q.change(v, func(l *QueueLane) { v.insert(l, b.add) })
		if err != nil {
			return nil, err
		}
		for _, e := range b.add {
			if err := q.triggers.Put(e.Key, QueueTrigger{Key: e.Key, At: e.Added}); err != nil {
				return nil, err
			}
		}
		out = append(out, l)
	}
	return out, nil
}

// block is the new entries of one project.
type block struct {
	snap work.Snap
	add  []QueueEntry
}

// blocks sorts the keys that are not in the queue into one block for each project, in the given order. It puts each
// key in its list of r.
func (q *Queue) blocks(r *Added, keys []string, runbookID string, queued map[string]bool, projects []work.Snap) []*block {
	var blocks []*block
	for _, raw := range keys {
		key := strings.ToUpper(strings.TrimSpace(raw))
		if queued[key] {
			r.Queued = append(r.Queued, key)
			continue
		}
		var found bool
		for _, s := range projects {
			i := slices.IndexFunc(s.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, key) })
			if i < 0 {
				continue
			}
			n := slices.IndexFunc(blocks, func(b *block) bool { return b.snap.Summary.Ref.StoreKey() == s.Summary.Ref.StoreKey() })
			if n < 0 {
				n, blocks = len(blocks), append(blocks, &block{snap: s})
			}
			blocks[n].add = append(blocks[n].add, QueueEntry{Key: key, Title: s.Items[i].Title, Condition: QueueSlot,
				Added: q.now(), Source: "you", Runbook: runbookID})
			found = true
			break
		}
		if !found {
			r.Unknown = append(r.Unknown, key)
			continue
		}
		queued[key] = true
		r.Added = append(r.Added, key)
	}
	return blocks
}

// insert puts the entries at the priority place of the first one.
func (v *view) insert(l *QueueLane, add []QueueEntry) {
	keys := make([]string, len(l.Entries))
	for i, e := range l.Entries {
		keys[i] = e.Key
	}
	o := v.order(l.Pins)
	l.Entries = slices.Insert(l.Entries, o.insert(o.priority(add[0].Key), keys), add...)
}

// Remove takes the key out of its lane. It is false when the key is in no lane.
func (q *Queue) Remove(key string) (bool, error) {
	key = strings.ToUpper(key)
	l, i, err := q.entry(key)
	if err != nil || i < 0 {
		return false, err
	}
	drop := func(l *QueueLane) {
		l.Entries = slices.DeleteFunc(l.Entries, func(e QueueEntry) bool { return e.Key == key })
	}
	v, ok, err := q.laneView(l, facts{})
	if err != nil {
		return false, err
	}
	if ok {
		_, err = q.change(v, drop)
		return true, err
	}
	// The project is not loaded: the lane keeps its order.
	q.mu.Lock()
	defer q.mu.Unlock()
	drop(&l)
	return true, q.write(l)
}

// Move moves a pinned key by `by` places among the pins of its lane, and tells what it did.
func (q *Queue) Move(key string, by int) (string, error) {
	key = strings.ToUpper(key)
	lanes, err := q.Lanes()
	if err != nil {
		return "", err
	}
	n := slices.IndexFunc(lanes, func(l QueueLane) bool { return slices.Contains(l.Pins, key) })
	if n < 0 {
		return "", app.NotAllowed("%s follows the map order. Pin it first: oversire queue pin %s.", key, key)
	}
	l := lanes[n]
	at := slices.Index(l.Pins, key)
	to := at + by
	if to < 0 || to >= len(l.Pins) || by == 0 {
		return key + " did not move: it is already at that end of the pins.", nil
	}
	v, ok, err := q.laneView(l, facts{})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", app.NotAllowed("OverSire has no loaded project %s.", l.Identifier)
	}
	_, err = q.change(v, func(l *QueueLane) {
		l.Pins = slices.Insert(slices.DeleteFunc(l.Pins, func(k string) bool { return k == key }), to, key)
	})
	return fmt.Sprintf("%s is pin %d of %d in %s.", key, to+1, len(l.Pins), l.Identifier), err
}

// Pin puts the item on top of the pins of its project, or takes its pin away. The lane stays, also with no entry.
// It is false when nothing changed.
func (q *Queue) Pin(ctx context.Context, who event.Actor, key string, on bool) (bool, error) {
	it, err := q.o.Board.Item(key)
	if err != nil {
		return false, err
	}
	key = strings.ToUpper(it.Item.Key)
	snap, err := q.o.Board.Project(it.Project.Summary.Ref.StoreKey())
	if err != nil {
		return false, err
	}
	v, err := q.view(snap, facts{})
	if err != nil {
		return false, err
	}
	changed := false
	_, err = q.change(v, func(l *QueueLane) {
		pins := slices.DeleteFunc(slices.Clone(l.Pins), func(k string) bool { return k == key })
		if on {
			pins = slices.Insert(pins, 0, key)
		}
		if len(pins) == 0 {
			pins = nil
		}
		changed = !slices.Equal(l.Pins, pins)
		l.Pins = pins
	})
	if err != nil || !changed {
		return false, err
	}
	id := snap.Summary.Identifier
	verb, summary := "pin", "Pinned "+key+" first in the queue of "+id
	if !on {
		verb, summary = "unpin", "Unpinned "+key+" in the queue of "+id
	}
	q.row(ctx, who, verb, KindQueuePinned, key, id, summary, map[string]any{"on": on})
	return true, nil
}

// StartOptions is what a caller of Start chooses. Root is the workspace folder of a project that has none.
type StartOptions struct{ Root, Runbook, Origin string }

// StartResult is the session or the run that Start gave.
type StartResult struct {
	Session *session.SessionRef `json:"session,omitempty"`
	Run     *runbook.RunbookRun `json:"run,omitempty"`
	Note    string              `json:"note,omitempty"`
}

// Start starts the entry of the key now, with no slot check and no blocker check. After a failed start the entry keeps
// its place and the lane shows the error. An entry that runs already leaves the lane.
func (q *Queue) Start(ctx context.Context, who event.Actor, key string, o StartOptions) (StartResult, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	one, _ := q.starts.LoadOrStore(key, new(sync.Mutex))
	mu := one.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	lane, i, err := q.entry(key)
	if err != nil {
		return StartResult{}, err
	}
	if i < 0 {
		return StartResult{}, app.NotAllowed("%s is not in the queue.", key)
	}
	e := lane.Entries[i]
	e.Runbook = cmp.Or(o.Runbook, e.Runbook)
	it, err := q.o.Board.Item(key)
	if err != nil {
		return StartResult{}, app.NotAllowed("%s is not in the queue of %s.", key, lane.Project)
	}
	f, err := q.facts(ctx)
	if err != nil {
		return StartResult{}, q.failed(lane, key+": "+err.Error(), err)
	}
	if running := q.running(f, e); running != nil {
		if _, err := q.Remove(key); err != nil {
			return StartResult{}, err
		}
		if err := q.setState(lane, func(s *QueueLaneState) { s.Error = "" }); err != nil {
			return StartResult{}, err
		}
		return StartResult{}, running
	}
	set := q.o.Settings.Now()
	id := it.Project.Summary.Identifier
	if cmp.Or(o.Root, set.Projects.Orca.Roots[it.Project.Summary.Ref.StoreKey()], set.Project(id).OrcaRoot) == "" {
		text := "Choose an Orca workspace for " + id + ": use Start now once."
		return StartResult{}, q.failed(lane, text, app.NotAllowed("%s", text))
	}
	res, err := q.begin(ctx, who, lane, e, it, o)
	if err != nil {
		return res, err
	}
	if err := q.setState(lane, func(s *QueueLaneState) { s.LastStarted, s.Error = key, "" }); err != nil {
		return res, err
	}
	if _, err := q.Remove(key); err != nil {
		return res, err
	}
	q.mu.Lock()
	delete(q.released, key)
	q.mu.Unlock()
	payload := map[string]any{"lane": lane.Project}
	if e.Runbook != "" {
		payload["runbook"] = e.Runbook
	}
	q.row(ctx, event.Actor{Type: event.ActorSystem, Name: "queue", Via: cmp.Or(who.Via, "daemon")}, "picked", KindQueuePicked, key, id,
		"Started from the "+lane.Project+" lane", payload)
	return res, nil
}

// begin starts the run of the runbook of the entry, or its one session.
func (q *Queue) begin(ctx context.Context, who event.Actor, lane QueueLane, e QueueEntry, it work.Item, o StartOptions) (StartResult, error) {
	var res StartResult
	if e.Runbook == "" {
		s, err := q.o.Desk.Start(ctx, who, e.Key, launch.Ask{Root: o.Root})
		if err != nil {
			return res, q.failed(lane, e.Key+": "+err.Error(), err)
		}
		res.Session, res.Note = &s.Session, s.Note
		return res, nil
	}
	if _, err := q.o.Books.Find(e.Runbook); err != nil {
		text := e.Key + " waits for the runbook " + e.Runbook + ", and it is gone. Remove the entry and add it again."
		return res, q.failed(lane, text, app.NotAllowed("%s", text))
	}
	if err := q.o.Desk.KeepRoot(ctx, who, it.Project, o.Root); err != nil {
		return res, err
	}
	run, err := q.o.Runs.Start(ctx, who, e.Key, runbook.RunAsk{Runbook: e.Runbook, Origin: o.Origin})
	if err != nil {
		return res, q.failed(lane, e.Key+": "+err.Error(), err)
	}
	res.Run = &run
	return res, nil
}

// running gives the refusal of an entry that runs already, else nil.
func (q *Queue) running(f facts, e QueueEntry) error {
	if slices.ContainsFunc(f.sessions, func(s session.DaemonSession) bool { return s.Key == "work:"+e.Key && session.Live(s) }) {
		return q.o.Desk.Live(e.Key)
	}
	for _, r := range f.runs {
		if e.Runbook != "" && r.Item.Key == e.Key && r.Runbook.ID == e.Runbook {
			return app.NotAllowed("%s has the open run %s.", e.Key, r.ID)
		}
	}
	return nil
}

// failed keeps text as the error of the lane, and gives err.
func (q *Queue) failed(lane QueueLane, text string, err error) error {
	return cmp.Or(q.setState(lane, func(s *QueueLaneState) { s.Error = text }), err)
}

func (q *Queue) setState(lane QueueLane, edit func(*QueueLaneState)) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	s, ok, err := q.states.Get(lane.Project)
	if err != nil {
		return err
	}
	if !ok {
		s = QueueLaneState{Project: lane.Project}
	}
	old := s
	edit(&s)
	if s == old {
		return nil
	}
	s.UpdatedAt = q.now()
	return q.states.Put(lane.Project, s)
}

// Release frees the slot of the item key, for example after an approved "looks done".
func (q *Queue) Release(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.released[strings.ToUpper(key)] = true
}

// Busy tells that the item key has a live session or an entry of a lane. A machine that does not answer has none.
func (q *Queue) Busy(ctx context.Context, key string) bool {
	key = strings.ToUpper(key)
	if _, i, err := q.entry(key); err == nil && i >= 0 {
		return true
	}
	f, err := q.facts(ctx)
	return err == nil && f.live(key)
}

// Pick is what a lane does now.
type Pick struct {
	Key      string            // the entry to start now, or ""
	Next     string            // the first entry with no hold
	Holds    map[string]string // the entries that do not start, with why
	MayStart bool              // the start rule of the project holds now, also for a project with no lane
}

// Next gives the pick of the project.
func (q *Queue) Next(ctx context.Context, project string) (Pick, error) {
	v, lane, err := q.project(ctx, project)
	if err != nil {
		return Pick{}, err
	}
	state, _, err := q.states.Get(lane.Project)
	if err != nil {
		return Pick{}, err
	}
	c := v.pick(lane, state.LastStarted)
	p := Pick{Key: c.start, Next: c.next, Holds: map[string]string{}, MayStart: v.holds(cmp.Or(v.startRule(), QueueSlot), state.LastStarted)}
	for k, h := range c.holds {
		p.Holds[k] = h.mark()
	}
	return p, nil
}

// project gives the view of a project with what runs now, and its lane.
func (q *Queue) project(ctx context.Context, name string) (*view, QueueLane, error) {
	var none QueueLane
	snap, err := q.o.Board.Project(name)
	if err != nil {
		return nil, none, err
	}
	f, err := q.facts(ctx)
	if err != nil {
		return nil, none, err
	}
	v, err := q.view(snap, f)
	if err != nil {
		return nil, none, err
	}
	pk := snap.Summary.Ref.StoreKey()
	lane, ok, err := q.lanes.Get(pk)
	if !ok {
		lane = QueueLane{Project: pk, Identifier: snap.Summary.Identifier}
	}
	return v, lane, err
}

// Row is one open item of the map of a project, in queue order.
type Row struct {
	Key      string
	Parent   string // the key of the open parent, or ""
	HasSpec  bool   // false: the item needs Plan first
	Hold     string // empty: ready. Else "waits on A, B", "session runs" or "area busy: X"
	Why      string // pinned, critical or slack
	Slack    *int   // days, with Why slack only
	Unblocks int
}

// Order gives all open items of the map of the project, also those with no entry. A row with a hold stays.
func (q *Queue) Order(ctx context.Context, project string) ([]Row, error) {
	v, lane, err := q.project(ctx, project)
	if err != nil {
		return nil, err
	}
	if !v.plan.Read() {
		return nil, app.NotAllowed("OverSire has not read the relations of %s yet.", v.snap.Summary.Identifier)
	}
	return v.rows(lane.Pins), nil
}

// rows gives the open items of the map in queue order, each with its hold.
func (v *view) rows(pins []string) []Row {
	var keys []string
	for _, n := range v.plan.Nodes() {
		if !n.Done {
			keys = append(keys, n.Key)
		}
	}
	o := v.order(pins)
	rows := make([]Row, 0, len(keys))
	for _, k := range o.sorted(keys) {
		n := v.nodes[k]
		r := Row{Key: k, Parent: n.Parent, HasSpec: !n.NoSpec, Unblocks: n.Unblocks}
		r.Why, r.Slack = o.why(k)
		if len(n.Blockers) > 0 {
			r.Hold = "waits on " + strings.Join(n.Blockers, ", ")
		} else if v.facts.live(k) {
			r.Hold = "session runs"
		} else if h, held := v.areaHold(k); held {
			r.Hold = "area busy: " + h.area
		}
		rows = append(rows, r)
	}
	return rows
}

// Absorb adds each open item with the start label or the bot assignee to its lane, one time, takes out each entry that
// runs already, and puts the lanes in the map order. A sessions machine that does not answer changes nothing.
func (q *Queue) Absorb(ctx context.Context) error {
	projects, err := q.o.Board.Projects()
	if err != nil {
		return err
	}
	f, err := q.facts(ctx)
	if err != nil {
		return err
	}
	lanes, err := q.Lanes()
	if err != nil {
		return err
	}
	for _, l := range lanes {
		ran := map[string]bool{}
		for _, e := range l.Entries {
			ran[e.Key] = f.ran(e, e.Added)
		}
		v, ok, err := q.laneView(l, facts{})
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if _, err := q.change(v, func(l *QueueLane) {
			l.Entries = slices.DeleteFunc(l.Entries, func(e QueueEntry) bool { return ran[e.Key] })
		}); err != nil {
			return err
		}
	}
	return q.triggered(f, projects)
}

func (q *Queue) triggered(f facts, projects []work.Snap) error {
	agents := q.o.Settings.Now().Agents
	label, bot := agents.StartLabel, agents.BotUser
	if label == "" && bot == "" {
		return nil
	}
	for _, s := range projects {
		for _, i := range s.Items {
			if err := q.trigger(f, s, i, label, bot); err != nil {
				return err
			}
		}
	}
	return nil
}

// trigger adds the item to its lane when its label or its assignee asks for it, one time for each key.
func (q *Queue) trigger(f facts, s work.Snap, i source.Item, label, bot string) error {
	is := func(want string) func(string) bool {
		return func(got string) bool { return want != "" && strings.EqualFold(got, want) }
	}
	key := strings.ToUpper(i.Key)
	byLabel, byBot := slices.ContainsFunc(i.Labels, is(label)), slices.ContainsFunc(i.Assignees, is(bot))
	if !byLabel && !byBot || s.Closed(i.StatusOptionID) || f.live(key) {
		return nil
	}
	if _, seen, err := q.triggers.Get(key); seen || err != nil {
		return err
	}
	if _, n, err := q.entry(key); n >= 0 || err != nil {
		return err
	}
	v, err := q.view(s, f)
	if err != nil {
		return err
	}
	e := QueueEntry{Key: key, Title: i.Title, Condition: QueueSlot, Added: q.now(), Source: "label"}
	if !byLabel {
		e.Source = "assignee"
	}
	if _, err := q.change(v, func(l *QueueLane) { v.insert(l, []QueueEntry{e}) }); err != nil {
		return err
	}
	return q.triggers.Put(key, QueueTrigger{Key: key, At: e.Added})
}
