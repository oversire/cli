package queue

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// conditions are the start conditions with their labels.
var conditions = map[string]string{
	wire.QueueSlot: "When a slot frees", wire.QueueCIPassed: "After the one above passes CI",
	wire.QueueDone: "After the one above is done", wire.QueueTonight: "Tonight from 22:00",
}

// Actions gives the entries of the table.
func (q *Queue) Actions() []action.Spec {
	key := action.Arg{Name: "key", Type: action.String, Help: "The key of an item, for example OVERSIRE-12.", Required: true}
	project := action.Arg{Name: "project", Type: action.String, Help: "The project identifier.", Required: true}
	return append([]action.Spec{
		{ID: "queue.list", Title: "Queue", Kind: action.Read, Command: "queue", Run: q.list,
			Help: "Lists the queue lanes: slots, running items, the pins, the ready items of the map (`ready`, Up next), " +
				"and the entries in map order with their start condition, `why` each has its place (pinned, critical, slack N d, not planned) " +
				"and why each waits. Also the open Planner plan changes. `project` keeps one lane and its plan changes. Returns {lanes, plans}.",
			Args: []action.Arg{{Name: "project", Type: action.String, Help: "The project identifier. Optional."}}},
		{ID: "queue.add", Title: "Add to queue", Kind: action.Change, Command: "queue add", Run: q.addAction,
			Help: "Adds the item to the queue lane of its project. The queue starts it when a slot is free. " +
				"The queue holds an item in Backlog or Triage with \"Plan first\", except with the plan runbook. " +
				"`runbook`: a runbook id that runs in place of one session. Leave it out for one session. " +
				"Give `key` or `keys`. `keys` adds many items and keeps the given order: the first goes to its priority place, " +
				"each next one right after it. Keys in the queue stay where they are. Returns {added, queued, unknown}.",
			Args: []action.Arg{{Name: "key", Type: action.String, Help: key.Help},
				{Name: "keys", Type: action.Strings, Help: "The keys of many items, in the given order. Give key or keys."},
				{Name: "runbook", Type: action.String, Help: "A runbook id, for example ship."}}},
		{ID: "queue.remove", Title: "Remove from queue", Kind: action.Change, Command: "queue rm", Run: q.removeAction,
			Help: "Removes the item from its queue lane.", Args: []action.Arg{key}},
		{ID: "queue.pin", Title: "Pin to the top", Kind: action.Change, Command: "queue pin", Run: q.pinAction,
			Help: "Pins the item to the top of the queue of its project, before the map order. The item can be a ready item that is no entry. " +
				"`off` true removes the pin.",
			Args: []action.Arg{key, {Name: "off", Type: action.Bool, Help: "True: remove the pin."}}},
		{ID: "queue.move", Title: "Move in queue", Kind: action.Change, Command: "queue move", Run: q.moveAction,
			Help: "Moves a pinned entry up (negative) or down (positive) among the pins of its lane. " +
				"An entry with no pin follows the map order: pin it with queue.pin.",
			Args: []action.Arg{key, {Name: "by", Type: action.Int, Help: "Steps: -1 is one up, 1 is one down.", Required: true}}},
		{ID: "queue.start", Title: "Start now", Kind: action.Outward, Command: "queue start", HumanOnly: true, Run: q.startAction,
			Help: "Starts the queue entry now, also when no slot is free. `root` sets the Orca workspace of a project that has none.",
			Args: []action.Arg{key, {Name: "root", Type: action.String, Help: "The Orca workspace path."}}},
		{ID: "queue.setSlots", Title: "Set slots", Kind: action.Settings, Command: "queue slots", Run: q.setSlots,
			Help: "Sets how many sessions of a project run at a time (1 to 4).",
			Args: []action.Arg{project, {Name: "slots", Type: action.Int, Help: "1 to 4.", Required: true}}},
		{ID: "queue.setRules", Title: "Set the queue rules", Kind: action.Settings, Command: "queue rules", Run: q.setRules,
			Help: "Sets the queue rules of a project. `startWhen`: when the queue starts the next item of the lane. It wins over the " +
				"start condition of each entry. `afterPlan`: what happens to a plan that passes its review. A missing rule stays as it is.",
			Args: []action.Arg{project, {Name: "startWhen", Type: action.String, Help: "slot, ciPassed, done or tonight."},
				{Name: "afterPlan", Type: action.String, Help: "ship: the plan goes on to Ship. stop: the plan stops for the user."}}},
	}, q.planActions()...)
}

// The rows of queue.list.
type listEntry struct {
	Key       string `json:"key"`
	Title     string `json:"title"`
	Condition string `json:"condition"`
	Source    string `json:"source"`
	Pinned    bool   `json:"pinned"`
	Why       string `json:"why"`
	Position  int    `json:"position"`
	Waits     string `json:"waits,omitempty"`
}

type listLane struct {
	Project   string      `json:"project"`
	Slots     int         `json:"slots"`
	Running   []string    `json:"running"`
	StartWhen string      `json:"startWhen"`
	AfterPlan string      `json:"afterPlan"`
	Pins      []string    `json:"pins"`
	Ready     []string    `json:"ready"`
	Error     string      `json:"error,omitempty"`
	Entries   []listEntry `json:"entries"`
}

func (q *Queue) list(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	lanes, err := q.Lanes()
	if err != nil {
		return action.Answer{}, err
	}
	states, err := q.states.All()
	if err != nil {
		return action.Answer{}, err
	}
	projects, err := q.o.Board.Projects()
	if err != nil {
		return action.Answer{}, err
	}
	// A read shows the lanes also when the sessions machine does not answer, with no running item.
	f, err := q.facts(ctx)
	if err != nil {
		q.o.Log.Debug("queue: list", "err", err)
	}
	out, shown, entries := []listLane{}, map[string]bool{}, 0
	for _, l := range lanes {
		entries += len(l.Entries)
		if in.Project != "" && !strings.EqualFold(l.Identifier, in.Project) {
			continue
		}
		shown[l.Project] = true
		i := slices.IndexFunc(projects, func(s work.Snap) bool { return s.Summary.Ref.StoreKey() == l.Project })
		var snap work.Snap
		if i >= 0 {
			snap = projects[i]
		} else {
			// The lane of a project that is not loaded shows with no plan.
			account, id, _ := strings.Cut(l.Project, "/")
			snap.Summary.Identifier, snap.Summary.Ref = l.Identifier, wire.ProjectRef{Account: wire.AccountID{ID: account}, ID: id}
		}
		v, err := q.view(snap, f)
		if err != nil {
			return action.Answer{}, err
		}
		out = append(out, v.listLane(l, states[l.Project]))
	}
	open, err := q.openPlans()
	if err != nil {
		return action.Answer{}, err
	}
	plans := []map[string]any{}
	for _, p := range open {
		lane := p.subject.lane()
		if in.Project == "" || shown[lane] {
			row := map[string]any{"id": p.ID, "lane": nil}
			if lane != "" {
				row["lane"] = lane
			}
			plans = append(plans, row)
		}
	}
	return action.Answer{Summary: number(entries, "item") + " in " + number(len(lanes), "lane") + ".",
		Data: map[string]any{"lanes": out, "plans": plans}}, nil
}

func (v *view) listLane(l wire.QueueLane, state wire.QueueLaneState) listLane {
	rules := v.q.o.Settings.Now().Project(l.Identifier).Queue
	running := v.running()
	out := listLane{Project: l.Identifier, Slots: v.slots(), Running: nonNil(running), StartWhen: rules.StartWhen, AfterPlan: rules.AfterPlan,
		Pins: nonNil(l.Pins), Ready: []string{}, Error: state.Error, Entries: []listEntry{}}
	if out.StartWhen == "" {
		out.StartWhen = wire.QueueSlot
	}
	if out.AfterPlan == "" {
		out.AfterPlan = "ship"
	}
	o := v.order(l.Pins)
	if v.plan.Read() {
		var ready []string
		for _, n := range v.plan.Nodes() {
			if !n.Done && len(n.Blockers) == 0 && !slices.Contains(running, n.Key) {
				ready = append(ready, n.Key)
			}
		}
		out.Ready = nonNil(o.sorted(ready))
	}
	pick := v.pick(l, state.LastStarted)
	for i, e := range l.Entries {
		why, slack := o.why(e.Key)
		if slack != nil {
			why = fmt.Sprintf("slack %d d", *slack)
		}
		row := listEntry{Key: e.Key, Title: e.Title, Condition: e.Condition, Source: e.Source, Pinned: slices.Contains(l.Pins, e.Key),
			Why: why, Position: i + 1}
		h, held := pick.holds[e.Key]
		switch {
		case state.Error != "":
			row.Waits = state.Error
		case held:
			row.Waits = h.sentence()
		case pick.next != "" && pick.next != e.Key:
			row.Waits = pick.next + " starts first."
		case pick.start == "":
			if busy := len(running); busy >= out.Slots {
				row.Waits = fmt.Sprintf("No free slot: %d of %d sessions run.", busy, out.Slots)
			} else {
				row.Waits = "The start condition: " + conditions[e.Condition] + "."
			}
		}
		out.Entries = append(out.Entries, row)
	}
	return out
}

func (q *Queue) addAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key, Runbook string
		Keys         []string
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	keys := slices.DeleteFunc(in.Keys, func(k string) bool { return k == "" })
	if (in.Key == "") == (len(keys) == 0) {
		return action.Answer{}, action.NotAllowed("Give key or keys.")
	}
	if len(keys) > maxKeys {
		return action.Answer{}, action.NotAllowed("Give at most %d keys.", maxKeys)
	}
	if in.Key != "" {
		keys = []string{in.Key}
	}
	r, err := q.Add(ctx, c.Who, keys, in.Runbook)
	if err != nil {
		return action.Answer{}, err
	}
	return q.addAnswer(r, in.Runbook)
}

// addAnswer gives one sentence for the added keys of each project, then one for the keys that were in the queue, and one
// for the keys that no project has.
func (q *Queue) addAnswer(r Added, runbookID string) (action.Answer, error) {
	with := ""
	if runbookID != "" {
		b, err := q.o.Books.Find(runbookID)
		if err != nil {
			return action.Answer{}, err
		}
		with = " with " + b.Name
	}
	var projects []string
	keys := map[string][]string{}
	for _, k := range r.Added {
		it, err := q.o.Board.Item(k)
		if err != nil {
			return action.Answer{}, err
		}
		p := it.Project.Summary.Identifier
		if keys[p] == nil {
			projects = append(projects, p)
		}
		keys[p] = append(keys[p], k)
	}
	be := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	var lines []string
	for _, p := range projects {
		lines = append(lines, and(keys[p])+" "+be(len(keys[p]), "is", "are")+" in the queue of "+p+with+".")
	}
	if n := len(r.Queued); n > 0 {
		if len(r.Added) == 0 {
			lines = append(lines, and(r.Queued)+" "+be(n, "is", "are")+" in the queue.")
		} else {
			lines = append(lines, and(r.Queued)+" "+be(n, "was", "were")+" in it.")
		}
	}
	unknown := "OverSire has no loaded item " + and(r.Unknown) + "."
	if len(lines) == 0 {
		return action.Answer{}, action.NotAllowed("%s", unknown)
	}
	if len(r.Unknown) > 0 {
		lines = append(lines, unknown)
	}
	return action.Answer{Summary: strings.Join(lines, " "), Data: r}, nil
}

func (q *Queue) removeAction(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Key string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	key := strings.ToUpper(in.Key)
	ok, err := q.Remove(key)
	if err != nil {
		return action.Answer{}, err
	}
	if !ok {
		if key == "" {
			key = "It"
		}
		return action.Answer{}, action.NotAllowed("%s is not in the queue.", key)
	}
	return action.Answer{Summary: key + " is out of the queue."}, nil
}

func (q *Queue) pinAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string
		Off bool
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	it, err := q.o.Board.Item(in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if _, err := q.Pin(ctx, c.Who, it.Item.Key, !in.Off); err != nil {
		return action.Answer{}, err
	}
	key := strings.ToUpper(it.Item.Key)
	if in.Off {
		return action.Answer{Summary: key + " is not pinned."}, nil
	}
	return action.Answer{Summary: key + " is first in the queue of " + it.Project.Summary.Identifier + "."}, nil
}

func (q *Queue) moveAction(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string
		By  int
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Key == "" {
		return action.Answer{}, action.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	line, err := q.Move(in.Key, in.By)
	return action.Answer{Summary: line}, err
}

func (q *Queue) startAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Key, Root string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	key := strings.ToUpper(in.Key)
	if key == "" {
		key = "It"
	}
	// The start goes on when the caller leaves. A repeat of the call waits for the first one.
	return q.o.Board.Finish(ctx, "queue.start "+string(c.Args), func(ctx context.Context) (action.Answer, error) {
		r, err := q.Start(ctx, c.Who, key, StartOptions{Root: in.Root})
		if err != nil {
			return action.Answer{}, err
		}
		return action.Answer{Summary: key + " starts.", Data: r}, nil
	})
}

// projectOf decodes the args into in and finds the project of the name.
func (q *Queue) projectOf(c action.Call, in any, name *string) (work.Snap, error) {
	if err := c.Decode(in); err != nil {
		return work.Snap{}, err
	}
	return q.o.Board.Project(*name)
}

func (q *Queue) setSlots(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string
		Slots   int
	}
	snap, err := q.projectOf(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	n := min(4, max(1, in.Slots))
	if err := q.saveSlots(ctx, c.Who, snap.Summary.Ref.StoreKey(), n); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: snap.Summary.Identifier + " runs " + number(n, "session") + " at a time."}, nil
}

// saveSlots keeps how many sessions of the project run at a time.
func (q *Queue) saveSlots(ctx context.Context, who server.Who, pk string, n int) error {
	if _, err := q.o.Settings.Edit(ctx, who, settings.Agents, func(v map[string]any) error {
		slots, _ := v["slots"].(map[string]any)
		if slots == nil {
			slots = map[string]any{}
		}
		slots[pk] = n
		v["slots"] = slots
		return nil
	}); err != nil {
		return err
	}
	return q.copySlots(pk, n)
}

// copySlots puts the slots in the Planner settings of the project: the cloud reads them there.
func (q *Queue) copySlots(pk string, n int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	s, ok, err := q.planner.Get(pk)
	if err != nil || ok && s.Slots == n {
		return err
	}
	if !ok {
		s = wire.PlannerSettings{Project: pk, Mode: "hourly", HoldLimit: defaultHoldLimit, SharedFeature: "serial"}
	}
	s.Slots, s.UpdatedAt = n, q.now()
	return q.planner.Put(pk, s)
}

func (q *Queue) setRules(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project              string
		StartWhen, AfterPlan *string
	}
	snap, err := q.projectOf(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	if in.StartWhen == nil && in.AfterPlan == nil {
		return action.Answer{}, action.NotAllowed("Give a rule to set.")
	}
	id := snap.Summary.Identifier
	old := q.o.Settings.Now().Project(id).Queue
	rules := settings.QueueRules{StartWhen: old.StartWhen, AfterPlan: old.AfterPlan}
	if rules.StartWhen == "" {
		rules.StartWhen = wire.QueueSlot
	}
	if rules.AfterPlan == "" {
		rules.AfterPlan = "ship"
	}
	var fields []string
	if in.StartWhen != nil {
		if conditions[*in.StartWhen] == "" {
			return action.Answer{}, action.NotAllowed("startWhen is slot, ciPassed, done or tonight.")
		}
		if *in.StartWhen != rules.StartWhen {
			rules.StartWhen, fields = *in.StartWhen, append(fields, "startWhen")
		}
	}
	if in.AfterPlan != nil {
		if *in.AfterPlan != "ship" && *in.AfterPlan != "stop" {
			return action.Answer{}, action.NotAllowed("afterPlan is ship or stop.")
		}
		if *in.AfterPlan != rules.AfterPlan {
			rules.AfterPlan, fields = *in.AfterPlan, append(fields, "afterPlan")
		}
	}
	after := "goes on to Ship"
	if rules.AfterPlan == "stop" {
		after = "stops for you"
	}
	label := conditions[rules.StartWhen]
	first, size := utf8.DecodeRuneInString(label)
	line := id + " starts the next item " + string(unicode.ToLower(first)) + label[size:] + ". A plan that passes its review " + after + "."
	if len(fields) > 0 {
		err = q.o.Settings.EditProject(ctx, c.Who, id, func(project, _ map[string]any) ([]string, error) {
			project["queue"] = map[string]any{"startWhen": rules.StartWhen, "afterPlan": rules.AfterPlan}
			return fields, nil
		})
	}
	return action.Answer{Summary: line}, err
}

// and gives "A", "A and B" or "A, B and C".
func and(keys []string) string {
	if len(keys) < 2 {
		return strings.Join(keys, "")
	}
	return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}

func number(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return strconv.Itoa(n) + " " + word
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
