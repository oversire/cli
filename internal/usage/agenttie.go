package usage

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The tie math ties the agent spans that have no exact item (OVERSIRE-928). The rules go from the most sure to the
// least sure. Each rule sets its own tie value, so the data keeps the reason of each tie.
//
// Main lane: exact, manual, action, created, orchestrator, carry.
// Subagent lane: exact, manual, epic, keys, parent, action, created, orchestrator, carry. Then a ticket number at the
// start of the task name wins over each tie except task, prompt and manual.

// RulesVersion grows when the rules change, so that the home daemon ties all stored rows again one time.
const RulesVersion = 2

const (
	// Gap is the range of the action rule around a span, and the largest gap of a carry.
	Gap = 30 * time.Minute
	// Batch is the time in which more creations count as one batch.
	Batch = 5 * time.Minute
)

// Action is an agent item event of the session.
type Action struct {
	At         time.Time
	Kind, Item string
	ParentItem string
}

// Manual is an item.time_tied or an item.time_untied row of the session. Agent "" is all agents. A zero bound is no bound.
type Manual struct {
	At           time.Time
	Item, Agent  string
	Since, Until time.Time
	Untie        bool
}

// Epic is an epic key and its tracker id with no dashes, in lower case.
type Epic struct{ Key, Hex string }

// Homes gives the epic and the parent of an item. EpicOf of an epic key gives the key.
type Homes interface {
	EpicOf(item string) string
	ParentOf(item string) string
}

// Session holds the spans of one session (all lanes) and its clues. Tasks maps a subagent id to its task text.
type Session struct {
	Spans   []AgentSpan
	Actions []Action
	Manual  []Manual
	Tasks   map[string]string
	Epics   []Epic
	Homes   Homes
}

// Change sets the item and the tie of the span ID. Item "" with Tie "" unties it.
type Change struct {
	ID, Item string
	Tie      SpanTie
}

var (
	keyRE     = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)
	epicKeyRE = regexp.MustCompile(`(?i)\bEPIC-[0-9A-F]{6,}\b`)
	hexRE     = regexp.MustCompile(`(?i)\b[0-9A-F]{6,}\b`)
	// numberRE finds "1346: move the code" and "416 Cloud host". The group 2 is the rest of a range or a list ("417-419").
	numberRE = regexp.MustCompile(`^\s*#?(\d{3,})\b(\s*(?:[-–,&+/]|and\b)\s*#?\d+)?`)
)

// Exact tells if a span keeps its tie: an exact tie, an unknown tie, or an item with no tie (a row of an older daemon).
// Only the number rule changes it.
func Exact(sp AgentSpan) bool {
	return (sp.Tie.Fixed() && sp.Tie != TieManual) || (sp.Tie == "" && sp.Item != "")
}

type slot struct {
	sp   *AgentSpan
	item string
	tie  SpanTie
}

func (s *slot) tied() bool { return s.item != "" }

type engine struct {
	Session
	actions  []Action // in time order
	creates  []Action
	orch     []Action
	commons  map[string]string
	mainLane []*slot
	all      []*slot
}

// Infer applies the rules to each span that is not exact. It gives a change only when the item or the tie differs.
func Infer(s Session) []Change {
	e := &engine{Session: s, commons: map[string]string{}}
	e.actions = slices.Clone(s.Actions)
	slices.SortStableFunc(e.actions, func(a, b Action) int { return a.At.Compare(b.At) })
	for _, a := range e.actions {
		switch a.Kind {
		case "item.created", "epic.created":
			e.creates = append(e.creates, a)
		}
		switch a.Kind {
		case "epic.created", "epic.item_added":
			e.orch = append(e.orch, a)
		}
	}
	lanes := map[string][]*slot{}
	var names []string
	for i := range s.Spans {
		sp := &s.Spans[i]
		if _, ok := lanes[sp.Subagent]; !ok {
			names = append(names, sp.Subagent)
		}
		sl := &slot{sp: sp}
		if Exact(*sp) {
			sl.item, sl.tie = sp.Item, sp.Tie
		}
		lanes[sp.Subagent] = append(lanes[sp.Subagent], sl)
		e.all = append(e.all, sl)
	}
	for _, l := range lanes {
		slices.SortStableFunc(l, func(a, b *slot) int { return a.sp.Start.Compare(b.sp.Start) })
	}
	slices.Sort(names) // the main lane "" first: the parent rule of a subagent reads it
	e.mainLane = lanes[""]
	var out []Change
	for _, name := range names {
		l := lanes[name]
		e.lane(name, l)
		for _, sl := range l {
			if sl.item != sl.sp.Item || sl.tie != sl.sp.Tie {
				out = append(out, Change{ID: sl.sp.ID, Item: sl.item, Tie: sl.tie})
			}
		}
	}
	return out
}

func (e *engine) lane(agent string, l []*slot) {
	e.manual(agent, l)
	if agent != "" {
		task := e.Tasks[agent]
		epic := EpicIn(task, e.Epics)
		e.each(l, func(*slot) (string, SpanTie) { return epic, TieEpic })
		if keys := distinctKeys(task); len(keys) >= 2 {
			home := Common(keys, e.Homes)
			e.each(l, func(*slot) (string, SpanTie) { return home, TieKeys })
		}
		parent := e.parent(agent)
		e.each(l, func(*slot) (string, SpanTie) { return parent, TieParent })
	}
	e.each(l, e.action)
	e.created(agent, l)
	e.orchestrator(l)
	e.carry(agent, l)
	if agent != "" {
		e.number(e.Tasks[agent], l)
	}
}

// number ties the lane to the ticket whose number starts the task name, when the ticket is near the item of the lane:
// in the same epic, or with the same parent. The project is the project of the item.
func (e *engine) number(task string, l []*slot) {
	m := numberRE.FindStringSubmatch(task)
	if m == nil || m[2] != "" || e.Homes == nil {
		return
	}
	for _, sl := range l {
		if !sl.tied() || sl.tie == TieTask || sl.tie == TiePrompt || sl.tie == TieManual {
			continue
		}
		project := keyProject(sl.item)
		if sl.item == sl.sp.Item && sl.sp.Project != "" {
			project = sl.sp.Project // the key of an epic does not name its project
		}
		if key := strings.ToUpper(project) + "-" + m[1]; e.near(key, sl.item) {
			sl.item, sl.tie = key, TieTask
		}
	}
}

func (e *engine) near(key, item string) bool {
	if epic := e.Homes.EpicOf(key); epic != "" && epic == e.Homes.EpicOf(item) {
		return true
	}
	parent := e.Homes.ParentOf(key)
	return parent != "" && (parent == item || parent == e.Homes.ParentOf(item))
}

// each gives each open slot the item of rule. Slots tied in the same pass do not change the rule of the others.
func (e *engine) each(l []*slot, rule func(*slot) (string, SpanTie)) {
	for _, sl := range l {
		if !sl.tied() {
			if item, tie := rule(sl); item != "" {
				sl.item, sl.tie = item, tie
			}
		}
	}
}

func (e *engine) manual(agent string, l []*slot) {
	for _, sl := range l {
		if Exact(*sl.sp) {
			continue
		}
		var last *Manual
		for i := range e.Manual {
			m := &e.Manual[i]
			if m.covers(agent, sl.sp.Start) {
				last = m
			}
		}
		if last != nil && !last.Untie && last.Item != "" {
			sl.item, sl.tie = last.Item, TieManual
		}
	}
}

func (m Manual) covers(agent string, at time.Time) bool {
	switch m.Agent {
	case "":
	case AgentMain:
		if agent != "" {
			return false
		}
	default:
		if m.Agent != agent {
			return false
		}
	}
	return (m.Since.IsZero() || !at.Before(m.Since)) && (m.Until.IsZero() || at.Before(m.Until))
}

// parent gives the item of the main-session span that waits on the subagent.
func (e *engine) parent(agent string) string {
	for _, sl := range e.mainLane {
		if sl.sp.Kind == SpanSubagent && sl.sp.WaitsOn == agent && sl.tied() {
			return sl.item
		}
	}
	return ""
}

func (e *engine) action(sl *slot) (string, SpanTie) {
	from, to := sl.sp.Start.Add(-Gap), sl.sp.End.Add(Gap)
	i, _ := slices.BinarySearchFunc(e.actions, from, func(a Action, t time.Time) int { return a.At.Compare(t) })
	count := map[string]int{}
	near := map[string]time.Duration{}
	var items []string
	for ; i < len(e.actions) && !e.actions[i].At.After(to); i++ {
		a := e.actions[i]
		if a.Item == "" {
			continue
		}
		if count[a.Item] == 0 {
			items = append(items, a.Item)
			near[a.Item] = distance(sl.sp, a.At)
		}
		count[a.Item]++
		near[a.Item] = min(near[a.Item], distance(sl.sp, a.At))
	}
	switch len(items) {
	case 0:
		return "", ""
	case 1:
		return items[0], TieAction
	}
	if c := e.common(items); c != "" {
		return c, TieAction
	}
	best := items[0]
	for _, it := range items[1:] {
		if count[it] > count[best] || (count[it] == count[best] && near[it] < near[best]) {
			best = it
		}
	}
	return best, TieAction
}

// distance is the time from the span to at. It is 0 inside the span.
func distance(sp *AgentSpan, at time.Time) time.Duration {
	switch {
	case at.Before(sp.Start):
		return sp.Start.Sub(at)
	case at.After(sp.End):
		return at.Sub(sp.End)
	}
	return 0
}

func (e *engine) common(items []string) string {
	sorted := slices.Clone(items)
	slices.Sort(sorted)
	k := strings.Join(sorted, " ")
	if c, ok := e.commons[k]; ok {
		return c
	}
	c := Common(items, e.Homes)
	e.commons[k] = c
	return c
}

// tiedSlots gives the tied slots of l, in the order of l.
func tiedSlots(l []*slot) []*slot {
	var out []*slot
	for _, sl := range l {
		if sl.tied() {
			out = append(out, sl)
		}
	}
	return out
}

// created ties an open span to the next creation of the session, when no span of the lane tied to another item comes
// between. A span tied to the created item, or to an item of its batch, does not stop the rule: the action rule ties the
// time just before a creation to the created item. A subagent lane ends early, so for a subagent the tied spans of the
// main lane also stop the rule.
func (e *engine) created(agent string, l []*slot) {
	if len(e.creates) == 0 {
		return
	}
	tied := tiedSlots(l)
	if agent != "" {
		tied = append(tied, tiedSlots(e.mainLane)...)
		slices.SortStableFunc(tied, func(a, b *slot) int { return a.sp.Start.Compare(b.sp.Start) })
	}
	for _, sl := range l {
		if sl.tied() {
			continue
		}
		c, batch, ok := e.nextCreation(sl.sp.Start)
		if !ok {
			continue
		}
		item := c.Item
		if len(batch) > 1 {
			item = cmp.Or(e.common(batch), c.Item)
		}
		if item != "" && !otherBetween(tied, sl.sp.End, c.At, item, batch) {
			sl.item, sl.tie = item, TieCreated
		}
	}
}

// nextCreation gives the first creation after at, and the items of its batch.
func (e *engine) nextCreation(at time.Time) (Action, []string, bool) {
	i, found := slices.BinarySearchFunc(e.creates, at, func(a Action, t time.Time) int { return a.At.Compare(t) })
	for found && i < len(e.creates) && e.creates[i].At.Equal(at) {
		i++
	}
	if i == len(e.creates) {
		return Action{}, nil, false
	}
	c := e.creates[i]
	var batch []string
	for _, b := range e.creates[i:] {
		if b.At.Sub(c.At) > Batch {
			break
		}
		if b.Item != "" && !slices.Contains(batch, b.Item) {
			batch = append(batch, b.Item)
		}
	}
	return c, batch, true
}

// otherBetween tells if a tied span that starts from from to before to has an item other than item and the batch.
// tied is in start order.
func otherBetween(tied []*slot, from, to time.Time, item string, batch []string) bool {
	j, _ := slices.BinarySearchFunc(tied, from, func(t *slot, at time.Time) int { return t.sp.Start.Compare(at) })
	for ; j < len(tied) && tied[j].sp.Start.Before(to); j++ {
		if tied[j].item != item && !slices.Contains(batch, tied[j].item) {
			return true
		}
	}
	return false
}

// orchestrator ties an open span inside the epic work of the session to the epic of the nearest epic row.
func (e *engine) orchestrator(l []*slot) {
	if len(e.orch) == 0 {
		return
	}
	start, end := e.orch[0].At, e.epicWorkEnd()
	for _, sl := range l {
		if sl.tied() || sl.sp.Start.Before(start) || sl.sp.Start.After(end) {
			continue
		}
		if ep := e.nearestEpic(sl.sp); ep != "" {
			sl.item, sl.tie = ep, TieOrchestrator
		}
	}
}

// epicWorkEnd gives the time of the last epic row, or the later end of a span tied to such an epic or to its items.
func (e *engine) epicWorkEnd() time.Time {
	epics := map[string]bool{}
	for _, a := range e.orch {
		if ep := orchEpic(a); ep != "" {
			epics[ep] = true
		}
	}
	end := e.orch[len(e.orch)-1].At
	// The items of the other lanes are the items that the rules gave them so far: the main lane goes first.
	for _, sl := range e.all {
		if sl.sp.End.After(end) && sl.tied() && (epics[sl.item] || (e.Homes != nil && epics[e.Homes.EpicOf(sl.item)])) {
			end = sl.sp.End
		}
	}
	return end
}

// nearestEpic gives the epic of the epic row nearest to the span, or "".
func (e *engine) nearestEpic(sp *AgentSpan) string {
	var best string
	var bestD time.Duration
	for _, a := range e.orch {
		ep := orchEpic(a)
		if d := distance(sp, a.At); ep != "" && (best == "" || d < bestD) {
			best, bestD = ep, d
		}
	}
	return best
}

// orchEpic gives the epic of an epic.created or epic.item_added row.
func orchEpic(a Action) string {
	if a.Kind == "epic.created" {
		return a.Item
	}
	return a.ParentItem
}

// carry ties an open span to the nearest tied span of the lane, when the gap is under Gap. On the same gap the span
// before wins. A subagent with no tied span carries from the main lane.
func (e *engine) carry(agent string, l []*slot) {
	tied := tiedSlots(l)
	if len(tied) == 0 && agent != "" {
		tied = tiedSlots(e.mainLane)
	}
	if len(tied) == 0 {
		return
	}
	// lastEnd[i] is the tied span with the latest end among tied[:i+1].
	lastEnd := make([]*slot, len(tied))
	for i, t := range tied {
		lastEnd[i] = t
		if i > 0 && lastEnd[i-1].sp.End.After(t.sp.End) {
			lastEnd[i] = lastEnd[i-1]
		}
	}
	for _, sl := range l {
		if sl.tied() {
			continue
		}
		// A slot that gets an item here is not in tied, so it gives no item to the next slot.
		if item := carried(sl.sp, tied, lastEnd); item != "" {
			sl.item, sl.tie = item, TieCarry
		}
	}
}

// carried gives the item of the tied span nearest to sp with a gap under Gap, or "".
func carried(sp *AgentSpan, tied, lastEnd []*slot) string {
	j, _ := slices.BinarySearchFunc(tied, sp.Start, func(t *slot, at time.Time) int { return t.sp.Start.Compare(at) })
	var best string
	bestGap := Gap
	if j > 0 {
		before := lastEnd[j-1]
		if g := max(0, sp.Start.Sub(before.sp.End)); g < bestGap {
			best, bestGap = before.item, g
		}
	}
	if j < len(tied) {
		if g := max(0, tied[j].sp.Start.Sub(sp.End)); g < bestGap {
			best = tied[j].item
		}
	}
	return best
}

// Common gives the one epic of all items, else their one parent, else "". An item that is the parent of another item
// in the list counts as its own parent.
func Common(items []string, h Homes) string {
	if len(items) == 0 || h == nil {
		return ""
	}
	if epic := h.EpicOf(items[0]); epic != "" && all(items, func(it string) bool { return h.EpicOf(it) == epic }) {
		return epic
	}
	parentOf := func(it string) string { return cmp.Or(h.ParentOf(it), it) }
	p := parentOf(items[0])
	if all(items, func(it string) bool { return parentOf(it) == p }) && slices.ContainsFunc(items, func(it string) bool { return it != p }) {
		return p
	}
	return ""
}

func all(items []string, f func(string) bool) bool {
	for _, it := range items {
		if !f(it) {
			return false
		}
	}
	return true
}

// EpicIn gives the epic that the text names: an epic key, or a hex token of 6 or more digits that ends the id of exactly
// one epic. A token must hold a decimal digit, so that a word such as "facade" is no token. Two epics give "".
func EpicIn(text string, epics []Epic) string {
	var found []string
	add := func(k string) {
		if !slices.Contains(found, k) {
			found = append(found, k)
		}
	}
	for _, k := range epicKeyRE.FindAllString(text, -1) {
		add(strings.ToUpper(k))
	}
	for _, tok := range hexRE.FindAllString(epicKeyRE.ReplaceAllString(text, " "), -1) {
		if !strings.ContainsAny(tok, "0123456789") {
			continue
		}
		tok = strings.ToLower(tok)
		var match string
		n := 0
		for _, ep := range epics {
			if ep.Hex != "" && strings.HasSuffix(ep.Hex, tok) {
				match, n = ep.Key, n+1
			}
		}
		if n == 1 {
			add(match)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}

func distinctKeys(text string) []string {
	var out []string
	for _, k := range keyRE.FindAllString(text, -1) {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}
