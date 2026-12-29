package work

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// The plan is the port of PlanGraph, PlanSchedule, PlanSteps and plan_report of the app: what the epic reads print.
// Keys are upper case. A day is a count of calendar days from today.

// Signals is what happens now with items, by upper-case key. The tracker does not hold it.
type Signals struct{ Working, Input map[string]bool }

// SignalsOf reads the signals from the sessions and the open questions. A key with a session that waits is not working.
func SignalsOf(list []session.DaemonSession, open []session.DaemonQuestion) Signals {
	sig := Signals{Working: map[string]bool{}, Input: map[string]bool{}}
	items, waits := map[string][]string{}, map[string]bool{}
	for _, s := range list {
		// An Enhance or Refine session is not the agent that works on its item.
		if strings.HasPrefix(s.Key, "enhance:") || strings.HasPrefix(s.Key, "refine:") {
			continue
		}
		keys := itemsOf(s)
		items[s.ID] = keys
		for _, k := range keys {
			switch {
			case s.State == session.PhaseWaiting || s.State == session.PhaseWorking && s.Reason == session.ReasonQuestion:
				sig.Input[k], waits[k] = true, true
			case s.State == session.PhaseStarting || s.State == session.PhaseWorking:
				sig.Working[k] = true
			}
		}
	}
	for k := range waits {
		delete(sig.Working, k)
	}
	for _, q := range open {
		for _, k := range items[q.Session] {
			sig.Input[k] = true
		}
	}
	return sig
}

// itemsOf gives the items that the session works on.
func itemsOf(s session.DaemonSession) []string {
	if keys := session.PlanItems(s); len(keys) > 0 {
		return keys
	}
	k, ok := session.ItemOf(s)
	if !ok {
		s.Key = "" // a key of another kind: the worktree group tells the item
		k, ok = session.ItemOf(s)
	}
	if !ok {
		return nil
	}
	return []string{k}
}

// PlanScope is the part of a project that a plan answers for: one epic, the open leaves below one parent item, or,
// with the zero value, all open epics.
type PlanScope struct {
	Epic   *source.Epic
	Parent *source.Item
}

func (s PlanScope) root() string {
	if s.Parent == nil {
		return ""
	}
	return s.Parent.Key
}

type planState string

const (
	stateDone    planState = "done"
	stateWorking planState = "working"
	stateInput   planState = "input"
	stateWaits   planState = "waits"
	stateNoSpec  planState = "nospec"
	stateReady   planState = "ready"
)

// rank is the order of the steps that start on the same day.
func (s planState) rank() int {
	switch s {
	case stateInput:
		return 0
	case stateWorking:
		return 1
	case stateReady, stateWaits:
		return 2
	case stateNoSpec:
		return 3
	}
	return 4 // done
}

type planNode struct {
	epic    string // its own, else that of the nearest ancestor with one
	parent  string // the key of the open parent
	title   string
	state   planState
	started bool
	start   int // the day of the "Start" field of a started node, else 0
	days    int
	// blockers are open blockers that are nodes. external are the other open blockers: other projects, or epics that
	// are not open. unknown are those of external with no known state.
	blockers, external, unknown []string
}

func (n planNode) blocked() bool { return len(n.blockers)+len(n.external) > 0 }

// slot is the dates of an open node. end is the first day after the work.
type slot struct{ start, end, slack int }

// Plan is the order of work of a project, or of the leaves below a parent item.
type Plan struct {
	snap                  Snap
	scope                 PlanScope
	today                 int // the civil day of today
	nodes                 map[string]planNode
	order                 []string // topological, ties by key
	epics                 []source.Epic
	slots                 map[string]slot
	end                   int // the first day after all open work, at least 1
	loaded, total, failed int // the relation reads of the keys of the plan
	// What the state of an item that is no node needs. raw are all blockers by key, finished or not.
	raw      map[string][]string
	finished map[string]bool
	outside  func(key string) (done, known bool)
	sig      Signals
}

// Plan builds the plan from the loaded relations. An epic scope uses the plan of the whole project.
func (b *Board) Plan(s Snap, scope PlanScope, rel *Relations, sig Signals) Plan {
	p := Plan{snap: s, scope: scope, today: civilDay(b.o.Now()), nodes: map[string]planNode{}, slots: map[string]slot{}, end: 1}
	p.loaded, p.total, p.failed = rel.Progress(s.planKeys(scope.root()))
	for _, e := range s.Epics {
		if !e.State.Closed() {
			p.epics = append(p.epics, e)
		}
	}
	p.build(s.selection(scope.root()), rel.all(), sig, b.Outside())
	p.sort()
	p.schedule()
	return p
}

// Outside tells if an item that is no node is finished. known is false when no loaded project has the key.
func (b *Board) Outside() func(key string) (done, known bool) {
	var finished map[string]bool
	return func(key string) (bool, bool) {
		if finished == nil {
			finished = map[string]bool{}
			projects, err := b.Projects()
			if err != nil {
				b.o.Log.Warn("work: plan", "err", err)
			}
			loaded := map[string]bool{}
			for _, s := range projects {
				for k, done := range s.finishedKeys() {
					if !loaded[k] {
						finished[k] = done
					}
				}
				for _, i := range s.Items {
					loaded[strings.ToUpper(i.Key)] = true
				}
			}
		}
		done, known := finished[key]
		return done, known
	}
}

// finishedKeys gives for each key if the item is closed with no open sub-item, also for items that only the index has.
func (s Snap) finishedKeys() map[string]bool {
	out := map[string]bool{}
	for _, i := range s.Index {
		if i.Key != "" {
			out[strings.ToUpper(i.Key)] = s.Closed(i.StateID)
		}
	}
	below := s.OpenBelow()
	for _, i := range s.Items {
		out[strings.ToUpper(i.Key)] = s.Finished(i, below)
	}
	return out
}

// Unplanned tells that the item is in the group backlog or triage, and gives the name of its state. A tracker with no
// groups matches the state name.
func (s Snap) Unplanned(i source.Item) (state string, ok bool) {
	o, found := s.Option(i.StatusOptionID)
	if !found {
		return "", false
	}
	if o.Group != "" {
		return o.Name, o.Group == "backlog" || o.Group == "triage"
	}
	n := strings.ToLower(o.Name)
	return o.Name, strings.Contains(n, "backlog") || strings.Contains(n, "triage")
}

// epicOf gives the epic of each item id: its own, else that of the nearest ancestor with one. The loaded item wins
// over the index. An epic that the project does not list counts as none.
func (s Snap) epicOf() func(id string) string {
	type link struct{ parent, epic string }
	links := map[string]link{}
	for _, i := range s.Index {
		links[i.ID] = link{i.ParentID, i.EpicID}
	}
	for _, i := range s.Items {
		links[i.ID] = link{i.ParentID, i.EpicID}
	}
	known := map[string]bool{}
	for _, e := range s.Epics {
		known[e.ID] = true
	}
	return func(id string) string {
		seen := map[string]bool{}
		for range 32 {
			l, ok := links[id]
			if !ok || seen[id] {
				return ""
			}
			if known[l.epic] {
				return l.epic
			}
			seen[id], id = true, l.parent
		}
		return ""
	}
}

// selection is the items of a plan.
type selection struct {
	items  map[string]source.Item // the nodes
	epic   map[string]string      // of the nodes and of the parents that fold
	parent map[string]string      // node → its open parent
	leaves map[string][]string    // a parent that folds → its open leaf nodes, in key order
	folded map[string][]string    // node → the parents that fold above it, nearest first
}

// selection picks the nodes. With no root: the leaves of the open epics, and the leaves with no epic that are not in
// Backlog or Triage. With a root: the open leaves under it, in any state and epic. A parent with open leaf nodes under
// it folds into them: each of its links applies to those leaves. A parent with none stays a node, because the index
// holds sub-items that the project does not load.
func (s Snap) selection(root string) selection {
	sel := selection{map[string]source.Item{}, map[string]string{}, map[string]string{}, map[string][]string{}, map[string][]string{}}
	p := s.picker()
	epic := p.placeItems(root)
	p.fold(sel)
	p.collect(sel, epic)
	return sel
}

// itemPlace is what an item is in a plan. The zero value is no part of it.
type itemPlace int

const (
	placeNode  itemPlace = iota + 1
	placeFolds           // a parent that folds into its leaves
)

// picker picks the items of one plan.
type picker struct {
	s        Snap
	kids     map[string][]source.Item // by the id of the parent
	byID     map[string]source.Item
	finished map[string]bool // by key
	place    map[string]itemPlace
	memo     map[string][]string // leavesUnder, by id
	visiting map[string]bool
}

func (s Snap) picker() *picker {
	p := &picker{s: s, kids: map[string][]source.Item{}, byID: map[string]source.Item{}, finished: s.finishedKeys(),
		place: map[string]itemPlace{}, memo: map[string][]string{}, visiting: map[string]bool{}}
	for _, i := range s.Items {
		if i.ParentID != "" {
			p.kids[i.ParentID] = append(p.kids[i.ParentID], i)
		}
		p.byID[i.ID] = i
	}
	return p
}

func (p *picker) done(i source.Item) bool { return p.finished[strings.ToUpper(i.Key)] }

// under gives the ids of the item with the key root and of the items below it.
func (p *picker) under(root string) map[string]bool {
	under := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if !under[id] {
			under[id] = true
			for _, k := range p.kids[id] {
				walk(k.ID)
			}
		}
	}
	for _, i := range p.s.Items {
		if root != "" && strings.EqualFold(i.Key, root) {
			walk(i.ID)
		}
	}
	return under
}

// placeItems places each item of the plan and gives the epics of the placed items by id.
func (p *picker) placeItems(root string) map[string]string {
	open := map[string]bool{}
	for _, e := range p.s.Epics {
		open[e.ID] = !e.State.Closed()
	}
	below, epicOf, under := p.s.OpenBelow(), p.s.epicOf(), p.under(root)
	epic := map[string]string{}
	for _, i := range p.s.Items {
		if root != "" && !under[i.ID] {
			continue
		}
		e := epicOf(i.ID)
		if _, unplanned := p.s.Unplanned(i); root == "" && (e != "" && !open[e] || e == "" && unplanned) {
			continue
		}
		switch {
		case below[i.ID]:
			p.place[i.ID] = placeFolds
		case !p.done(i) || root == "" && e != "": // the project plan also holds the done items of an open epic
			p.place[i.ID] = placeNode
		default:
			continue
		}
		epic[i.ID] = e
	}
	return epic
}

// leavesUnder gives the keys of the open leaf nodes under a parent.
func (p *picker) leavesUnder(id string) []string {
	if known, ok := p.memo[id]; ok || p.visiting[id] {
		return known
	}
	p.visiting[id] = true
	defer delete(p.visiting, id)
	var out []string
	for _, c := range p.kids[id] {
		switch p.place[c.ID] {
		case placeNode:
			if !p.done(c) {
				out = append(out, strings.ToUpper(c.Key))
			}
		case placeFolds:
			if l := p.leavesUnder(c.ID); len(l) > 0 {
				out = append(out, l...)
			} else {
				out = append(out, strings.ToUpper(c.Key))
			}
		default:
			out = append(out, p.leavesUnder(c.ID)...)
		}
	}
	p.memo[id] = out
	return out
}

// fold puts the leaves of each parent that folds into sel. A parent with none becomes a node, and the parents after it
// see that.
func (p *picker) fold(sel selection) {
	for _, i := range p.s.Items {
		if p.place[i.ID] != placeFolds {
			continue
		}
		if l := slices.Clone(p.leavesUnder(i.ID)); len(l) > 0 {
			slices.SortFunc(l, KeyOrder)
			sel.leaves[strings.ToUpper(i.Key)] = l
		} else {
			p.place[i.ID] = placeNode
		}
	}
}

// collect puts the nodes into sel, with their epics and parents.
func (p *picker) collect(sel selection, epic map[string]string) {
	for _, i := range p.s.Items {
		place := p.place[i.ID]
		if place == 0 {
			continue
		}
		k := strings.ToUpper(i.Key)
		if e := epic[i.ID]; e != "" {
			sel.epic[k] = e
		}
		if place != placeNode {
			continue
		}
		sel.items[k] = i
		if parent, ok := p.byID[i.ParentID]; ok && !p.done(parent) {
			sel.parent[k] = strings.ToUpper(parent.Key)
		}
		seen := map[string]bool{}
		for id := i.ParentID; !seen[id] && p.place[id] == placeFolds; id = p.byID[id].ParentID {
			seen[id] = true
			sel.folded[k] = append(sel.folded[k], strings.ToUpper(p.byID[id].Key))
		}
	}
}

// planKeys gives the keys whose relations a plan reads: the open nodes and the parents that fold, in epic order, then
// the keys with no epic. With a root, the keys under it in key order.
func (s Snap) planKeys(root string) []string {
	sel := s.selection(root)
	finished := s.finishedKeys()
	keys := map[string]bool{}
	for k := range sel.leaves {
		keys[k] = true
	}
	for k := range sel.items {
		if !finished[k] {
			keys[k] = true
		}
	}
	out := slices.SortedFunc(maps.Keys(keys), KeyOrder)
	if root != "" {
		return out
	}
	at := map[string]int{"": len(s.Epics)}
	for n, e := range s.Epics {
		at[e.ID] = n
	}
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(at[sel.epic[a]], at[sel.epic[b]]) })
	return out
}

// KeyOrder is the prefix, then the number: ENG-9 comes before ENG-10.
func KeyOrder(a, b string) int {
	split := func(k string) (string, int, bool) {
		n := strings.LastIndexByte(k, '-')
		if n < 0 {
			return k, 0, false
		}
		v, err := strconv.Atoi(k[n+1:])
		return k[:n], v, err == nil
	}
	pa, na, oka := split(a)
	pb, nb, okb := split(b)
	if c := strings.Compare(pa, pb); c != 0 {
		return c
	}
	if oka && okb && na != nb {
		return cmp.Compare(na, nb)
	}
	return strings.Compare(a, b)
}

// rawBlockers gives the blockers of each key: blockedBy of the item first, then the blocks relations of the others.
func rawBlockers(relations map[string][]source.ItemRelation) map[string][]string {
	raw := map[string][]string{}
	from := slices.SortedFunc(maps.Keys(relations), KeyOrder)
	for _, k := range from {
		for _, r := range relations[k] {
			if r.Kind == source.RelBlockedBy {
				raw[k] = append(raw[k], strings.ToUpper(r.Item.Key))
			}
		}
	}
	for _, k := range from {
		for _, r := range relations[k] {
			if r.Kind == source.RelBlocks {
				t := strings.ToUpper(r.Item.Key)
				raw[t] = append(raw[t], k)
			}
		}
	}
	return raw
}

// blockersOf gives each blocker of a node one time: its own, then those of the parents that fold above it. A parent
// that folds into its leaves takes the place of the leaves in each of its links.
func (sel selection) blockersOf(key string, raw map[string][]string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(list []string) {
		for _, k := range list {
			leaves, folds := sel.leaves[k]
			if !folds {
				leaves = []string{k}
			}
			for _, b := range leaves {
				if !seen[b] {
					seen[b] = true
					out = append(out, b)
				}
			}
		}
	}
	add(raw[key])
	for _, parent := range sel.folded[key] {
		add(raw[parent])
	}
	return out
}

// blockerGraph holds the blockers of each node.
type blockerGraph map[string][]string

// reaches tells that b is a, or a blocker of a through any number of nodes.
func (g blockerGraph) reaches(a, b string) bool {
	seen, stack := map[string]bool{}, []string{a}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == b {
			return true
		}
		if !seen[n] {
			seen[n] = true
			stack = append(stack, g[n]...)
		}
	}
	return false
}

// build makes the nodes and their open blockers. A blocker that closes a cycle is left out.
func (p *Plan) build(sel selection, relations map[string][]source.ItemRelation, sig Signals, outside func(string) (bool, bool)) {
	raw, finished := rawBlockers(relations), p.snap.finishedKeys()
	p.raw, p.finished, p.outside, p.sig = raw, finished, outside, sig
	blockers := blockerGraph{}
	for _, k := range slices.SortedFunc(maps.Keys(sel.items), KeyOrder) {
		i := sel.items[k]
		n := planNode{epic: sel.epic[k], parent: sel.parent[k], title: i.Title, days: duration(i)}
		if !finished[k] {
			for _, b := range sel.blockersOf(k, raw) {
				if _, ok := sel.items[b]; !ok {
					n = n.withExternal(b, finished, outside)
				} else if !finished[b] && b != k && !blockers.reaches(b, k) {
					blockers[k] = append(blockers[k], b)
				}
			}
		}
		n.blockers = blockers[k]
		p.nodes[k] = p.settled(n, i, finished[k], sig.Working[k], sig.Input[k])
	}
}

// withExternal adds a blocker that is no node, when it is not finished.
func (n planNode) withExternal(key string, finished map[string]bool, outside func(string) (bool, bool)) planNode {
	if done, ok := finished[key]; ok {
		if !done {
			n.external = append(n.external, key)
		}
	} else if done, known := outside(key); !done {
		n.external = append(n.external, key)
		if !known {
			n.unknown = append(n.unknown, key)
		}
	}
	return n
}

// settled gives the node with its state and, when it is started, its start.
func (p *Plan) settled(n planNode, i source.Item, done, working, input bool) planNode {
	_, unplanned := p.snap.Unplanned(i)
	switch {
	case done:
		n.state = stateDone
	case working:
		n.state = stateWorking
	case input:
		n.state = stateInput
	case n.blocked():
		n.state = stateWaits
	case unplanned:
		n.state = stateNoSpec
	default:
		n.state = stateReady
	}
	group := p.snap.Group(i.StatusOptionID)
	n.started = n.state != stateDone && (n.state == stateWorking || n.state == stateInput ||
		group == source.StatusProgress || group == source.StatusReview)
	if day, ok := fieldDay(i, source.FieldStart); ok && n.started {
		n.start = day - p.today
	}
	return n
}

// PlanNode is one item of a plan, as the queue reads it.
type PlanNode struct {
	Key, Parent  string // Parent is the key of the open parent
	Done, NoSpec bool
	Blockers     []string // the open blockers, also outside the plan
	Slack        *int     // days; nil for a done node
	Unblocks     int      // the open nodes that wait on the key, also through other nodes
}

// Nodes gives the nodes, each one after its blockers.
func (p Plan) Nodes() []PlanNode {
	dependents := map[string][]string{}
	for k, n := range p.nodes {
		for _, b := range n.blockers {
			dependents[b] = append(dependents[b], k)
		}
	}
	out := make([]PlanNode, 0, len(p.order))
	for _, k := range p.order {
		n := p.nodes[k]
		node := PlanNode{Key: k, Parent: n.parent, Done: n.state == stateDone, NoSpec: n.state == stateNoSpec,
			Blockers: slices.Concat(n.blockers, n.external)}
		if s, ok := p.slots[k]; ok {
			node.Slack = &s.slack
		}
		seen, stack := map[string]bool{}, slices.Clone(dependents[k])
		for len(stack) > 0 {
			d := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !seen[d] {
				seen[d] = true
				stack = append(stack, dependents[d]...)
			}
		}
		node.Unblocks = len(seen)
		out = append(out, node)
	}
	return out
}

// End gives the first day after all open work, in days from today.
func (p Plan) End() int { return p.end }

// Read tells that a read of at least one relation of the plan ended. With none, the map order is not known.
func (p Plan) Read() bool { return p.loaded > 0 }

// Blockers gives the open blockers of the item key: the blockedBy relations of the item and the blocks relations of
// the other items. loaded is false until a read of the relations of the key ends. A failed read gives no blocker.
func (b *Board) Blockers(rel *Relations, key string) (open []string, loaded bool) {
	key = strings.ToUpper(key)
	if done, total, failed := rel.Progress([]string{key}); done+failed < total {
		return nil, false
	}
	all := rel.all()
	var from []string
	for _, r := range all[key] {
		if r.Kind == source.RelBlockedBy {
			from = append(from, strings.ToUpper(r.Item.Key))
		}
	}
	for k, list := range all {
		for _, r := range list {
			if r.Kind == source.RelBlocks && strings.EqualFold(r.Item.Key, key) {
				from = append(from, k)
			}
		}
	}
	slices.SortFunc(from, KeyOrder)
	outside := b.Outside()
	for _, k := range slices.Compact(from) {
		if done, _ := outside(k); !done && k != key {
			open = append(open, k)
		}
	}
	return open, true
}

// sort puts each node after its blockers. Ties go by key.
func (p *Plan) sort() {
	waits, dependents := map[string]int{}, map[string][]string{}
	var ready []string
	for _, k := range slices.SortedFunc(maps.Keys(p.nodes), KeyOrder) {
		waits[k] = len(p.nodes[k].blockers)
		if waits[k] == 0 {
			ready = append(ready, k)
		}
		for _, b := range p.nodes[k].blockers {
			dependents[b] = append(dependents[b], k)
		}
	}
	for len(ready) > 0 {
		k := ready[0]
		ready = ready[1:]
		p.order = append(p.order, k)
		for _, d := range dependents[k] {
			if waits[d]--; waits[d] == 0 {
				n, _ := slices.BinarySearchFunc(ready, d, KeyOrder)
				ready = slices.Insert(ready, n, d)
			}
		}
	}
}

// schedule gives each open node its dates and its slack. A started node keeps its start. Other nodes start when their
// last blocker ends. An external blocker ends today.
func (p *Plan) schedule() {
	open := slices.DeleteFunc(slices.Clone(p.order), func(k string) bool { return p.nodes[k].state == stateDone })
	for _, k := range open {
		n := p.nodes[k]
		s := slot{}
		if n.started {
			s.start, s.end = n.start, max(1, n.start+n.days)
		} else {
			for _, b := range n.blockers {
				s.start = max(s.start, p.slots[b].end)
			}
			s.end = s.start + n.days
		}
		p.slots[k] = s
		p.end = max(p.end, s.end)
	}
	late := map[string]int{} // the latest end of a node that does not move the end of the plan
	for _, k := range slices.Backward(open) {
		s := p.slots[k]
		if _, ok := late[k]; !ok {
			late[k] = p.end
		}
		s.slack = late[k] - s.end
		p.slots[k] = s
		for _, b := range p.nodes[k].blockers {
			latest := late[k] - (s.end - s.start)
			if v, ok := late[b]; !ok || latest < v {
				late[b] = latest
			}
		}
	}
}

// duration is the days from Start to Due, else the days of the Estimate, else 2.
func duration(i source.Item) int {
	start, hasStart := fieldDay(i, source.FieldStart)
	if due, ok := fieldDay(i, source.FieldDue); ok && hasStart {
		return max(1, due-start+1)
	}
	text := strings.ToUpper(strings.TrimSpace(i.Fields[source.FieldEstimate]))
	if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= 60 {
		return n
	}
	return cmp.Or(map[string]int{"S": 1, "M": 2, "L": 4, "XL": 8}[text], 2)
}

// civilDay numbers the day of t in the time zone of this machine.
func civilDay(t time.Time) int {
	y, m, d := t.In(time.Local).Date()
	return int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

func fieldDay(i source.Item, field string) (int, bool) {
	text := i.Fields[field]
	t, err := time.Parse(time.DateOnly, text[:min(10, len(text))])
	return int(t.Unix() / 86400), err == nil
}

// date gives a plan day.
func (p Plan) date(day int) time.Time { return time.Unix(int64(p.today+day)*86400, 0).UTC() }

func (p Plan) isoDay(day int) string { return p.date(day).Format(time.DateOnly) }

func (p Plan) isoTime(t time.Time) string { return p.isoDay(civilDay(t) - p.today) }

// members gives the nodes of an epic, in plan order.
func (p Plan) members(epic string) []string {
	return slices.DeleteFunc(slices.Clone(p.order), func(k string) bool { return p.nodes[k].epic != epic })
}

// steps gives the open nodes of an epic: by start, then state, then key.
func (p Plan) steps(epic string) []string {
	out := slices.DeleteFunc(p.members(epic), func(k string) bool { _, ok := p.slots[k]; return !ok })
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(p.slots[a].start, p.slots[b].start), cmp.Compare(p.nodes[a].state.rank(), p.nodes[b].state.rank()), KeyOrder(a, b))
	})
	return out
}

// forecast is the dates of the open work of an epic. end is the first day after it, nil when no item is open. lateBy is
// the days after the target date, nil with no target date or no open item.
type forecast struct {
	start       int
	end, lateBy *int
}

func (p Plan) forecast(e source.Epic) forecast {
	f := forecast{}
	first := 0
	for _, k := range p.members(e.ID) {
		s, ok := p.slots[k]
		if !ok {
			continue
		}
		if f.end == nil {
			first, f.end = s.start, new(s.end)
		}
		first, *f.end = min(first, s.start), max(*f.end, s.end)
	}
	f.start = first
	if !e.StartDate.IsZero() {
		f.start = civilDay(e.StartDate) - p.today
	}
	if f.end != nil && !e.TargetDate.IsZero() {
		f.lateBy = new(*f.end - (civilDay(e.TargetDate) - p.today + 1))
	}
	return f
}

// title gives the title of a node or of a loaded item, else the key.
func (p Plan) title(key string) string {
	if n, ok := p.nodes[key]; ok {
		return n.title
	}
	if n := slices.IndexFunc(p.snap.Items, func(i source.Item) bool { return i.Key == key }); n >= 0 {
		return p.snap.Items[n].Title
	}
	return key
}

func (p Plan) relationsJSON() map[string]int {
	return map[string]int{"loaded": p.loaded, "total": p.total, "failed": p.failed}
}

func (p Plan) relationsNote() string {
	if p.loaded < p.total {
		return fmt.Sprintf(" Relations %d of %d loaded: the order can change.", p.loaded, p.total)
	}
	return ""
}

// forecastJSON: end is the last day of the open work.
func (p Plan) forecastJSON(e source.Epic) map[string]any {
	f := p.forecast(e)
	out := map[string]any{"start": p.isoDay(f.start)}
	if f.end != nil {
		out["end"] = p.isoDay(*f.end - 1)
	}
	if f.lateBy != nil {
		out["lateBy"] = *f.lateBy
	}
	return out
}

func (p Plan) slotJSON(key string, row map[string]any) {
	if s, ok := p.slots[key]; ok {
		row["start"], row["end"], row["slack"], row["critical"] = p.isoDay(s.start), p.isoDay(s.end-1), s.slack, s.slack <= 0
	}
}

type epicSteps struct {
	done []string
	rows []map[string]any
	next string // the first open step that is not in work and does not wait for an answer
}

// numbered gives the steps of an epic: the done ones count first.
func (p Plan) numbered(epic string) epicSteps {
	out := epicSteps{done: []string{}, rows: []map[string]any{}}
	for _, k := range p.members(epic) {
		if p.nodes[k].state == stateDone {
			out.done = append(out.done, k)
		}
	}
	keys := p.steps(epic)
	number := map[string]int{}
	for n, k := range keys {
		number[k] = len(out.done) + n + 1
	}
	for _, k := range keys {
		n := p.nodes[k]
		row := map[string]any{"number": number[k], "key": k, "title": p.title(k), "state": n.state}
		if i := slices.IndexFunc(n.blockers, func(b string) bool { return number[b] > 0 }); i >= 0 {
			row["waitsOnStep"] = number[n.blockers[i]]
		} else if i := slices.IndexFunc(n.blockers, func(b string) bool { return p.nodes[b].epic != epic }); i >= 0 {
			row["waitsOnKey"] = n.blockers[i]
		} else if len(n.external) > 0 {
			row["waitsOnKey"] = n.external[0]
		}
		p.slotJSON(k, row)
		out.rows = append(out.rows, row)
		if out.next == "" && n.state != stateWorking && n.state != stateInput {
			out.next = k
		}
	}
	return out
}

// EpicText is for example "Review desk: 6 of 9 done. 2 days late. Next: Keyboard review."
func (p Plan) EpicText() string {
	e := *p.scope.Epic
	r := p.snap.rollup(e, p.today)
	text := fmt.Sprintf("%s: %d of %d done.", e.Title, r.done, r.total)
	if late := p.forecast(e).lateBy; late != nil {
		switch {
		case *late == 1:
			text += " 1 day late."
		case *late > 1:
			text += fmt.Sprintf(" %d days late.", *late)
		default:
			text += " On time."
		}
	}
	if next := p.numbered(e.ID).next; next != "" {
		text += " Next: " + p.title(next) + "."
	}
	return text
}

// memberState is the state of a member of an epic, also of one that is no node: of a done item, or of an item of a
// closed epic. ok is false when the status is not known.
func (p Plan) memberState(m member) (state planState, ok bool) {
	k := strings.ToUpper(m.key)
	if n, ok := p.nodes[k]; ok {
		return n.state, true
	}
	if _, ok := p.snap.Option(m.status); !ok {
		return "", false
	}
	if p.snap.Closed(m.status) {
		return stateDone, true
	}
	var n planNode
	for _, b := range p.raw[k] {
		if b != k {
			n = n.withExternal(b, p.finished, p.outside)
		}
	}
	i, ok := p.snap.item(m.id)
	if !ok {
		i = source.Item{ID: m.id, Key: m.key, StatusOptionID: m.status}
	}
	return p.settled(n, i, false, p.sig.Working[k], p.sig.Input[k]).state, true
}

// links gives each link between the members, done or not, also the links of a cycle.
func (p Plan) links(members []member) []PlanLink {
	in := map[string]bool{}
	for _, m := range members {
		in[strings.ToUpper(m.key)] = true
	}
	var out []PlanLink
	for to := range in {
		for _, from := range p.raw[to] {
			if in[from] {
				out = append(out, PlanLink{From: from, To: to})
			}
		}
	}
	slices.SortFunc(out, func(a, b PlanLink) int { return cmp.Or(KeyOrder(a.From, b.From), KeyOrder(a.To, b.To)) })
	return slices.Compact(out)
}

// EpicJSON is the epic, its progress, its members, its links, its numbered steps and its forecast.
func (p Plan) EpicJSON(shortID string) map[string]any {
	e := *p.scope.Epic
	r := p.snap.rollup(e, p.today)
	steps := p.numbered(e.ID)
	out := map[string]any{
		"project": p.snap.Summary.Identifier, "id": e.ID, "shortId": shortID, "title": e.Title, "state": e.State, "url": e.URL,
		"forecast": p.forecastJSON(e), "relations": p.relationsJSON(),
		"progress": map[string]any{"done": r.done, "total": r.total, "open": r.open, "started": r.started, "readyToClose": r.readyToClose},
		"done":     steps.done, "steps": steps.rows,
	}
	if e.Goal != "" {
		out["goal"] = e.Goal
	}
	if e.Health != "" {
		out["health"] = e.Health
	}
	if !e.StartDate.IsZero() {
		out["startDate"] = p.isoTime(e.StartDate)
	}
	if !e.TargetDate.IsZero() {
		out["targetDate"] = p.isoTime(e.TargetDate)
	}
	if r.lateDays > 0 {
		out["lateDays"] = r.lateDays
	}
	all, members := p.snap.members(e.ID), []map[string]any{}
	for _, m := range all {
		if m.key == "" {
			continue
		}
		row := map[string]any{"key": m.key, "title": p.title(m.key)}
		if o, ok := p.snap.Option(m.status); ok {
			row["status"] = o.Name
		}
		if state, ok := p.memberState(m); ok {
			row["state"] = state
		}
		members = append(members, row)
	}
	out["members"] = members
	if links := p.links(all); links != nil {
		out["links"] = links
	}
	if steps.next != "" {
		out["next"] = steps.next
	}
	return out
}

// shown gives the epics of PlanText and PlanJSON.
func (p Plan) shown() []source.Epic {
	if p.scope.Epic != nil {
		return []source.Epic{*p.scope.Epic}
	}
	return p.epics
}

// PlanText is for example "FAKE: 2 open epics, 7 open steps, the work ends Dec 4."
func (p Plan) PlanText() string {
	title, epics, open := p.snap.Summary.Identifier, "", 0
	for _, e := range p.shown() {
		open += len(p.steps(e.ID))
	}
	end := p.end
	if e := p.scope.Epic; e != nil {
		title = e.Title
		if f := p.forecast(*e); f.end != nil {
			end = *f.end
		}
	} else {
		epics = count(len(p.epics), "open epic") + ", "
	}
	text := title + ": " + epics + count(open, "open step")
	if open > 0 {
		text += ", the work ends " + p.date(end-1).Format("Jan 2")
	}
	return text + "." + p.relationsNote()
}

// PlanJSON is the ordered steps of each epic with the slack, the critical path and the forecasts.
func (p Plan) PlanJSON(shortIDs map[string]string) map[string]any {
	rows, shown := []map[string]any{}, map[string]bool{}
	for _, e := range p.shown() {
		shown[e.ID] = true
		steps := []map[string]any{}
		for _, k := range p.steps(e.ID) {
			n := p.nodes[k]
			row := map[string]any{"key": k, "title": n.title, "state": n.state}
			if n.blocked() {
				row["waitsOn"] = slices.Concat(n.blockers, n.external)
			}
			p.slotJSON(k, row)
			steps = append(steps, row)
		}
		rows = append(rows, map[string]any{"id": e.ID, "shortId": shortIDs[epicSlot(e)], "title": e.Title, "state": e.State,
			"forecast": p.forecastJSON(e), "steps": steps})
	}
	critical := []string{}
	for _, k := range p.order {
		if s, ok := p.slots[k]; ok && s.slack <= 0 && shown[p.nodes[k].epic] {
			critical = append(critical, k)
		}
	}
	slices.SortFunc(critical, func(a, b string) int {
		return cmp.Or(cmp.Compare(p.slots[a].start, p.slots[b].start), strings.Compare(a, b))
	})
	return map[string]any{"project": p.snap.Summary.Identifier, "end": p.isoDay(p.end - 1), "relations": p.relationsJSON(),
		"critical": critical, "epics": rows}
}

// leaves gives the open leaf nodes of a run scope.
func (p Plan) leaves() []string {
	return slices.DeleteFunc(slices.Clone(p.order), func(k string) bool {
		n := p.nodes[k]
		return n.state == stateDone || p.scope.Epic != nil && n.epic != p.scope.Epic.ID
	})
}

// ScopeText is for example "Review desk: 5 leaf tickets, 2 with a blocker."
func (p Plan) ScopeText() string {
	title := ""
	if e := p.scope.Epic; e != nil {
		title = e.Title
	} else {
		title = p.scope.Parent.Key + " " + p.scope.Parent.Title
	}
	leaves, blocked := p.leaves(), 0
	for _, k := range leaves {
		if p.nodes[k].blocked() {
			blocked++
		}
	}
	text := title + ": " + count(len(leaves), "leaf ticket")
	if blocked > 0 {
		text += fmt.Sprintf(", %d with a blocker", blocked)
	}
	return text + "." + p.relationsNote()
}

// ScopeJSON is the open leaves in plan order, each with its open parent, its blockers in the scope and its open
// blockers outside the scope. shortID is that of an epic scope.
func (p Plan) ScopeJSON(shortID string) map[string]any {
	items := map[string]source.Item{}
	for _, i := range p.snap.Items {
		items[strings.ToUpper(i.Key)] = i
	}
	leaves := p.leaves()
	rows, parents, seen := []map[string]any{}, []map[string]string{}, map[string]bool{}
	for _, k := range leaves {
		n := p.nodes[k]
		status, _ := p.snap.Option(items[k].StatusOptionID)
		// A blocker of the plan that is not a leaf of the run waits outside the run.
		inside, outside := []string{}, []string{}
		for _, b := range n.blockers {
			if slices.Contains(leaves, b) {
				inside = append(inside, b)
			} else {
				outside = append(outside, b)
			}
		}
		row := map[string]any{"key": k, "title": n.title, "state": n.state, "status": status.Name, "blockers": inside,
			"external": append(outside, n.external...), "unknown": append([]string{}, n.unknown...)}
		if parent := n.parent; parent != "" {
			row["parent"] = parent
			if !seen[parent] {
				seen[parent] = true
				parents = append(parents, map[string]string{"key": parent, "title": cmp.Or(items[parent].Title, parent)})
			}
		}
		rows = append(rows, row)
	}
	out := map[string]any{"project": p.snap.Summary.Identifier, "relations": p.relationsJSON(), "leaves": rows, "parents": parents}
	if e := p.scope.Epic; e != nil {
		out["kind"], out["item"], out["title"], out["epic"], out["shortId"] = "epic", e.EventKey(), e.Title, e.ID, shortID
	} else {
		parent := p.scope.Parent
		out["kind"], out["item"], out["title"], out["key"] = "parent", parent.Key, parent.Title, parent.Key
	}
	return out
}

func count(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
