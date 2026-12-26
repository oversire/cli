package queue

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// The Autopilot switch of each project (OVERSIRE-1273): the switch, the pauses and the ask of an agent. The engine of
// the automations acts on them.

const (
	modeOn  = "on"
	modeOff = "off"
)

// Step is a step of an item in autopilot.
type Step string

const (
	StepPlan  Step = "plan"
	StepShip  Step = "ship"
	StepMerge Step = "merge"
)

// Scope is what a turn on chooses. An empty field keeps the value of the switch, or takes the default.
type Scope struct {
	Slots int
	Epic  string
	Keys  []string
	Plans string // auto or review
}

func (s Scope) record() *wire.AutopilotScope {
	switch {
	case len(s.Keys) > 0:
		return &wire.AutopilotScope{Keys: s.Keys}
	case s.Epic != "":
		return &wire.AutopilotScope{Epic: s.Epic}
	}
	return nil
}

// Pause is the pause that holds. A zero Until: none. All: the global pause.
type Pause struct {
	Until time.Time
	All   bool
}

// AutopilotOptions holds what an Autopilot reads and calls. Each nil function leaves its part of a status out.
type AutopilotOptions struct {
	Queue    *Queue
	Board    *work.Board
	Settings *settings.Book
	Records  fleet.Collection[wire.QueueAutopilot]
	Items    fleet.Collection[wire.QueueAutopilotItem]
	Global   fleet.Collection[wire.QueueAutopilotGlobal]
	Books    *runbook.Definitions
	Machine  string // the home, where autopilot runs
	// Rows gives the autopilot.item_started rows of a project, the oldest first.
	Rows   func(ctx context.Context, project string) ([]wire.Event, error)
	Ready  func() bool // the sessions machine can run agents
	Holds  func(project string) []wire.AutopilotHold
	Limits func() []wire.AutopilotLimited
	Runs   func(ctx context.Context) ([]wire.RunbookRun, error) // the open runs
	Now    func() time.Time
}

// Autopilot is the switch of the projects.
type Autopilot struct {
	o  AutopilotOptions
	mu sync.Mutex // one change of the records at a time
}

func NewAutopilot(o AutopilotOptions) *Autopilot { return &Autopilot{o: o} }

// now has no fraction of a second: the app reads none.
func (a *Autopilot) now() time.Time { return a.o.Now().UTC().Truncate(time.Second) }

// record gives the switch of the project. A project with no record is off.
func (a *Autopilot) record(p work.Snap) (wire.QueueAutopilot, error) {
	pk := p.Summary.Ref.StoreKey()
	r, ok, err := a.o.Records.Get(pk)
	if !ok {
		r = wire.QueueAutopilot{Project: pk, Identifier: p.Summary.Identifier, Mode: modeOff}
	}
	return r, err
}

func (a *Autopilot) put(r wire.QueueAutopilot) error {
	r.UpdatedAt = a.now()
	return a.o.Records.Put(r.Project, r)
}

func (a *Autopilot) global() (wire.QueueAutopilotGlobal, error) {
	g, _, err := a.o.Global.Get("all")
	return g, err
}

func (a *Autopilot) pause(r wire.QueueAutopilot, g wire.QueueAutopilotGlobal) Pause {
	var p Pause
	if until := a.ahead(g.PausedUntil); until != nil {
		p = Pause{Until: *until, All: true}
	}
	if until := a.ahead(r.PausedUntil); until != nil && until.After(p.Until) {
		p = Pause{Until: *until}
	}
	return p
}

// ahead gives the time when it is after now, else nil.
func (a *Autopilot) ahead(t *time.Time) *time.Time {
	if t == nil || !t.After(a.now()) {
		return nil
	}
	return t
}

// State gives the switch of the project and the pause that holds.
func (a *Autopilot) State(project string) (wire.QueueAutopilot, Pause, error) {
	p, err := a.o.Board.Project(project)
	if err != nil {
		return wire.QueueAutopilot{}, Pause{}, err
	}
	r, err := a.record(p)
	if err != nil {
		return r, Pause{}, err
	}
	g, err := a.global()
	return r, a.pause(r, g), err
}

// refusal tells why on does not apply now. "": autopilot can turn on.
func (a *Autopilot) refusal(p work.Snap) string {
	set := a.o.Settings.Now()
	id := p.Summary.Identifier
	low := strings.ToLower(id)
	switch {
	case set.Root(p.Summary.Ref.SettingsProject(id)) == "":
		return low + " has no Orca workspace. Set it in Settings › Projects."
	case set.ReviewMode(p.Summary.Ref.SettingsProject(id)) == "pr":
		return low + " reviews code in pull requests. Autopilot merges only on the home."
	}
	if _, ok := a.o.Books.Ship(id); !ok {
		return low + " has no Ship runbook. Set it in Settings › Runbooks."
	}
	if a.o.Ready != nil && !a.o.Ready() {
		return "No daemon answers on this Mac."
	}
	return ""
}

// check gives the scope of a call with upper case keys and 1 to 4 slots.
func (a *Autopilot) check(s Scope) (Scope, error) {
	if s.Epic != "" && s.Keys != nil {
		return s, action.NotAllowed("Give --epic or --keys, not both.")
	}
	for i, k := range s.Keys {
		if _, err := a.o.Board.Item(k); err != nil {
			return s, action.NotAllowed("OverSire has no loaded item %s.", k)
		}
		s.Keys[i] = strings.ToUpper(k)
	}
	s.Plans = strings.ToLower(s.Plans)
	if s.Plans != "" && s.Plans != "auto" && s.Plans != "review" {
		return s, action.NotAllowed("plans is auto or review.")
	}
	if s.Slots != 0 {
		s.Slots = min(4, max(1, s.Slots))
	}
	return s, nil
}

// On turns autopilot on for the project. An agent with no right gets the ask of the status: the switch stays until a
// person answers. A second ask joins the first.
func (a *Autopilot) On(ctx context.Context, who server.Who, project string, s Scope) (wire.AutopilotStatus, error) {
	var none wire.AutopilotStatus
	p, err := a.o.Board.Project(project)
	if err != nil {
		return none, err
	}
	if s, err = a.check(s); err != nil {
		return none, err
	}
	if why := a.refusal(p); why != "" {
		return none, action.NotAllowed("%s", why)
	}
	asked, err := a.askOrTurnOn(ctx, who, p, s)
	if err != nil {
		return none, err
	}
	st, err := a.status(ctx, p)
	if !asked {
		st.Ask = nil
	}
	return st, err
}

func (a *Autopilot) askOrTurnOn(ctx context.Context, who server.Who, p work.Snap, s Scope) (asked bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.record(p)
	if err != nil {
		return false, err
	}
	agent := who.Type == wire.ActorAgent
	if !agent || r.AgentsMay {
		return false, a.turnOn(ctx, who, p, s, agent, false)
	}
	if r.Ask != nil && r.Ask.State == wire.AskWaits {
		return true, nil
	}
	r.Ask = &wire.QueueAutopilotAsk{Agent: cmp.Or(who.Name, "agent"), At: a.now(), State: wire.AskWaits,
		Slots: s.Slots, Epic: s.Epic, Keys: s.Keys, Plans: s.Plans}
	return true, a.put(r)
}

// turnOn writes the switch. A global pause stays. A second on with the same values writes no row. The caller holds a.mu.
func (a *Autopilot) turnOn(ctx context.Context, who server.Who, p work.Snap, s Scope, asked, confirmed bool) error {
	r, err := a.record(p)
	if err != nil {
		return err
	}
	old, wasOn := r, r.Mode == modeOn
	r.Mode, r.PausedUntil, r.By = modeOn, nil, by(who)
	if wasOn {
		r.Scope, r.Plans = cmp.Or(s.record(), r.Scope), cmp.Or(s.Plans, r.Plans)
	} else {
		since := a.now()
		r.Scope, r.Plans, r.Since = s.record(), s.Plans, &since
		if err := a.dropSkipped(r.Project); err != nil {
			return err
		}
	}
	if s.Slots != 0 {
		if err := a.o.Queue.saveSlots(ctx, who, r.Project, s.Slots); err != nil {
			return err
		}
	}
	if reflect.DeepEqual(old, r) {
		return nil
	}
	if err := a.put(r); err != nil {
		return err
	}
	id, slots := p.Summary.Identifier, a.o.Queue.Slots(r.Project)
	payload := map[string]any{"project": id, "slots": slots}
	summary := "Autopilot of " + id + " on, " + number(slots, "slot")
	if r.Plans != "" {
		payload["plans"] = r.Plans
	}
	if sc := r.Scope; sc != nil {
		payload["scope"] = sc
		if sc.Epic != "" {
			summary += ", epic " + sc.Epic
		} else {
			summary += ", " + number(len(sc.Keys), "item")
		}
	}
	if asked {
		payload["asked"], payload["confirmed"] = true, confirmed
		if confirmed {
			summary += " (the agent asked, you confirmed)"
		} else {
			summary += " (the agent asked)"
		}
	}
	a.o.Queue.row(ctx, who, "on", wire.KindAutopilotTurnedOn, "", id, summary, payload)
	return nil
}

// dropSkipped forgets the items that you skipped: a new on takes them again.
func (a *Autopilot) dropSkipped(pk string) error {
	items, err := a.items(pk)
	for _, i := range items {
		if i.State == "skipped" {
			err = cmp.Or(err, a.o.Items.Delete(i.Key))
		}
	}
	return err
}

// answer is the answer of a person to the ask of an agent. always: agents turn autopilot on with no question from now on.
func (a *Autopilot) answer(ctx context.Context, who server.Who, p work.Snap, answer string) (string, error) {
	if answer != "yes" && answer != "no" && answer != "always" {
		return "", action.NotAllowed("answer is yes, no or always.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.record(p)
	if err != nil {
		return "", err
	}
	id, title := p.Summary.Identifier, name(p)
	if r.Ask == nil || r.Ask.State != wire.AskWaits {
		return "", action.NotAllowed("No agent waits for an answer in %s.", title)
	}
	ask := *r.Ask
	r.Ask.At = a.now()
	if answer == "no" {
		r.Ask.State = wire.AskDeclined
		if err := a.put(r); err != nil {
			return "", err
		}
		a.o.Queue.row(ctx, who, "autopilot.decline", wire.KindAutopilotDeclined, "", id,
			"Autopilot of "+id+" declined for "+ask.Agent, map[string]any{"project": id, "agent": ask.Agent})
		return "You said no. Autopilot of " + title + " does not change.", nil
	}
	// The ask waits on after a refusal: the person can answer again.
	if why := a.refusal(p); why != "" {
		return "", action.NotAllowed("%s", why)
	}
	if answer == "always" && !r.AgentsMay {
		r.AgentsMay = true
		a.settingsRow(ctx, who, id, "autopilotAgents")
	}
	r.Ask.State = wire.AskConfirmed
	if err := a.put(r); err != nil {
		return "", err
	}
	agent := server.Who{Type: wire.ActorAgent, Name: ask.Agent, Via: who.Via, Machine: who.Machine}
	err = a.turnOn(ctx, agent, p, Scope{Slots: ask.Slots, Epic: ask.Epic, Keys: ask.Keys, Plans: ask.Plans}, true, true)
	return "Autopilot of " + title + " is on.", err
}

// edit changes the record of the project and writes it when the change tells that it changed something.
func (a *Autopilot) edit(p work.Snap, change func(*wire.QueueAutopilot) (bool, error)) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.record(p)
	if err != nil {
		return false, err
	}
	changed, err := change(&r)
	if err != nil || !changed {
		return false, err
	}
	return true, a.put(r)
}

func (a *Autopilot) settingsRow(ctx context.Context, who server.Who, project, field string) {
	a.o.Queue.row(ctx, who, "settings", wire.KindProjectSettingsChanged, "", project,
		"Settings of "+project+" changed: "+field, map[string]any{"project": project, "fields": []string{field}})
}

// setAgents keeps if agents turn autopilot on with no question.
func (a *Autopilot) setAgents(ctx context.Context, who server.Who, p work.Snap, on bool) error {
	changed, err := a.edit(p, func(r *wire.QueueAutopilot) (bool, error) {
		was := r.AgentsMay
		r.AgentsMay = on
		return was != on, nil
	})
	if changed {
		a.settingsRow(ctx, who, p.Summary.Identifier, "autopilotAgents")
	}
	return err
}

// setPlans keeps what a plan that passes its review does. The switch and the pause stay.
func (a *Autopilot) setPlans(ctx context.Context, who server.Who, p work.Snap, plans string) error {
	changed, err := a.edit(p, func(r *wire.QueueAutopilot) (bool, error) {
		if cmp.Or(r.Plans, "auto") == plans {
			return false, nil
		}
		r.Plans = plans
		return true, nil
	})
	if changed {
		a.settingsRow(ctx, who, p.Summary.Identifier, "autopilotPlans")
	}
	return err
}

// Off turns autopilot off. The running steps finish. It is false when it was off. With a reason, the engine turns it off.
func (a *Autopilot) Off(ctx context.Context, who server.Who, project, reason string) (bool, error) {
	p, err := a.o.Board.Project(project)
	if err != nil {
		return false, err
	}
	var since int64
	changed, err := a.edit(p, func(r *wire.QueueAutopilot) (bool, error) {
		if r.Mode != modeOn {
			return false, nil
		}
		if r.Since != nil {
			since = r.Since.Unix()
		}
		r.Mode, r.PausedUntil = modeOff, nil
		if reason == "" {
			r.By = by(who)
		}
		return true, nil
	})
	if err != nil || !changed {
		return false, err
	}
	id := p.Summary.Identifier
	if reason == "" {
		a.o.Queue.row(ctx, who, "off", wire.KindAutopilotTurnedOff, "", id, "Autopilot of "+id+" off", map[string]any{"project": id})
		return true, nil
	}
	// The row of one period has a fixed id.
	raw, _ := json.Marshal(map[string]string{"project": id, "reason": reason})
	a.o.Board.Wrote(ctx, who, "off", &wire.EventDraft{ID: fmt.Sprintf("autopilot:%s:off:scope:%d", strings.ToLower(id), since),
		Kind: wire.KindAutopilotTurnedOff, Project: strings.ToLower(id), Summary: "Autopilot of " + id + " off: the scope is done",
		Payload: raw}, wire.VendorRefresh{})
	return true, nil
}

// pauseProject pauses the new starts of the project until a time.
func (a *Autopilot) pauseProject(ctx context.Context, who server.Who, p work.Snap, until time.Time, spec string) error {
	id := p.Summary.Identifier
	if _, err := a.edit(p, func(r *wire.QueueAutopilot) (bool, error) {
		if r.Mode != modeOn {
			return false, action.NotAllowed("Autopilot is off for %s.", strings.ToLower(id))
		}
		r.PausedUntil, r.By = &until, by(who)
		return true, nil
	}); err != nil {
		return err
	}
	a.o.Queue.row(ctx, who, "pause", wire.KindAutopilotPaused, "", id, "Autopilot of "+id+" paused until "+a.when(until),
		map[string]any{"project": id, "until": until, "spec": spec})
	return nil
}

// resume ends the pause of the project. It is false when no pause of the project holds.
func (a *Autopilot) resume(ctx context.Context, who server.Who, p work.Snap) (bool, error) {
	changed, err := a.edit(p, func(r *wire.QueueAutopilot) (bool, error) {
		if a.ahead(r.PausedUntil) == nil {
			return false, nil
		}
		r.PausedUntil, r.By = nil, by(who)
		return true, nil
	})
	if changed {
		id := p.Summary.Identifier
		a.o.Queue.row(ctx, who, "resume", wire.KindAutopilotResumed, "", id, "Autopilot of "+id+" resumed", map[string]any{"project": id})
	}
	return changed, err
}

// pauseAll pauses the new starts of all projects until a time. The switches stay.
func (a *Autopilot) pauseAll(ctx context.Context, who server.Who, until time.Time, spec string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.o.Global.Put("all", wire.QueueAutopilotGlobal{ID: "all", PausedUntil: &until, Spec: spec, By: by(who), UpdatedAt: a.now()}); err != nil {
		return err
	}
	a.o.Queue.row(ctx, who, "pause-all", wire.KindAutopilotPausedAll, "", "", "All projects paused until "+a.when(until),
		map[string]any{"until": until, "spec": spec})
	return nil
}

// resumeAll ends the global pause. It is false when no global pause holds.
func (a *Autopilot) resumeAll(ctx context.Context, who server.Who) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	g, err := a.global()
	if err != nil || a.ahead(g.PausedUntil) == nil {
		return false, err
	}
	if err := a.o.Global.Put("all", wire.QueueAutopilotGlobal{ID: "all", By: by(who), UpdatedAt: a.now()}); err != nil {
		return false, err
	}
	a.o.Queue.row(ctx, who, "resume-all", wire.KindAutopilotResumedAll, "", "", "All projects resumed", map[string]any{})
	return true, nil
}

// skip makes autopilot drop the item until the next turn on. A running run goes on.
func (a *Autopilot) skip(ctx context.Context, who server.Who, key string) (string, error) {
	it, err := a.o.Board.Item(key)
	if err != nil {
		return "", action.NotAllowed("OverSire has no loaded item %s.", key)
	}
	p, err := a.o.Board.Project(it.Project.Summary.Ref.StoreKey())
	if err != nil {
		return "", err
	}
	k := strings.ToUpper(it.Item.Key)
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok, err := a.o.Items.Get(k)
	if err != nil {
		return "", err
	}
	if !ok {
		step := StepShip
		if _, unplanned := p.Unplanned(it.Item); unplanned {
			step = StepPlan
		}
		r = wire.QueueAutopilotItem{Key: k, Project: p.Summary.Ref.StoreKey(), Step: string(step), StartedAt: a.now()}
	}
	if r.State != "skipped" {
		r.State, r.Stop, r.Note, r.UpdatedAt = "skipped", "", "", a.now()
		if err := a.o.Items.Put(k, r); err != nil {
			return "", err
		}
	}
	id := p.Summary.Identifier
	a.o.Queue.row(ctx, who, "skip", wire.KindAutopilotItemSkipped, k, id, k+" skipped until the next turn on", map[string]any{"project": id})
	return k + " is skipped until the next turn on.", nil
}

// items gives the items that autopilot took in the project of the store key, by key. An empty pk: all projects.
func (a *Autopilot) items(pk string) ([]wire.QueueAutopilotItem, error) {
	all, err := a.o.Items.All()
	var out []wire.QueueAutopilotItem
	for _, i := range all {
		if pk == "" || i.Project == pk {
			out = append(out, i)
		}
	}
	slices.SortFunc(out, func(x, y wire.QueueAutopilotItem) int { return work.KeyOrder(x.Key, y.Key) })
	return out, err
}

// The engine of the automations reads and changes the records through the next calls.

// Records gives the switch of each project, by store key, and the global pause.
func (a *Autopilot) Records() (map[string]wire.QueueAutopilot, wire.QueueAutopilotGlobal, error) {
	records, err := a.o.Records.All()
	if err != nil {
		return nil, wire.QueueAutopilotGlobal{}, err
	}
	g, err := a.global()
	return records, g, err
}

// Items gives the items that autopilot took in all projects, by key.
func (a *Autopilot) Items() ([]wire.QueueAutopilotItem, error) { return a.items("") }

// EditItem changes the record of key and writes it when change tells so. ok is false when there is no record. A skip
// of a person cannot come between the read and the write.
func (a *Autopilot) EditItem(key string, change func(r *wire.QueueAutopilotItem, ok bool) bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok, err := a.o.Items.Get(key)
	if err != nil || !change(&r, ok) {
		return err
	}
	r.UpdatedAt = a.now()
	return a.o.Items.Put(key, r)
}

// DeleteItem removes the record of key.
func (a *Autopilot) DeleteItem(key string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.o.Items.Delete(key)
}

// by gives the writer of a record: human, or the name of the agent.
func by(who server.Who) string {
	if who.Type == wire.ActorHuman {
		return "human"
	}
	return cmp.Or(who.Name, "agent")
}

// name is the name of a project in a sentence.
func name(p work.Snap) string { return cmp.Or(p.Summary.Title, p.Summary.Identifier) }

// when gives "14:12" for a time of today, else "Tue 09:00".
func (a *Autopilot) when(t time.Time) string {
	now := a.o.Now()
	t = t.In(now.Location())
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

var pauseForms = regexp.MustCompile(`^(?:([1-9]|[1-6][0-9]|7[0-2])h|([1-7])d|until ([01]?[0-9]|2[0-3]):([0-5][0-9])|until (tomorrow|mon|tue|wed|thu|fri|sat|sun))$`)

// pauseUntil gives the end of the pause of a spec, in the time zone of now. A time of day or a weekday that passed goes
// to the next day or week. A day starts at 09:00.
func pauseUntil(spec string, now time.Time) (time.Time, bool) {
	m := pauseForms.FindStringSubmatch(strings.ToLower(strings.TrimSpace(spec)))
	if m == nil {
		return time.Time{}, false
	}
	num := func(s string) int { n, _ := strconv.Atoi(s); return n }
	at := func(days, hour, minute int) time.Time {
		y, month, d := now.Date()
		return time.Date(y, month, d+days, hour, minute, 0, 0, now.Location())
	}
	switch {
	case m[1] != "":
		return now.Add(time.Duration(num(m[1])) * time.Hour), true
	case m[2] != "":
		return now.AddDate(0, 0, num(m[2])), true
	case m[3] != "":
		if t := at(0, num(m[3]), num(m[4])); t.After(now) {
			return t, true
		}
		return at(1, num(m[3]), num(m[4])), true
	case m[5] == "tomorrow":
		return at(1, 9, 0), true
	}
	day := slices.Index([]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}, m[5])
	days := (day - int(now.Weekday()) + 7) % 7
	if t := at(days, 9, 0); t.After(now) {
		return t, true
	}
	return at(days+7, 9, 0), true
}

// autopilotArgs are the args of all autopilot actions.
type autopilotArgs struct {
	Project, Epic, Plans, For, Key, Answer string
	Dirs, Keys                             []string
	On                                     *bool
	Slots                                  int
}

func (in autopilotArgs) scope() Scope {
	return Scope{Slots: in.Slots, Epic: in.Epic, Keys: in.Keys, Plans: in.Plans}
}

// Actions gives the entries of the table.
func (a *Autopilot) Actions() []action.Spec {
	str := func(name, help string) action.Arg { return action.Arg{Name: name, Type: action.String, Help: help} }
	project := str("project", "The project identifier. Optional.")
	dirs := action.Arg{Name: "dirs", Type: action.Strings, Help: "Folders of the caller. The workspace folder that holds one of them picks the project."}
	slots := action.Arg{Name: "slots", Type: action.Int, Help: "1 to 4."}
	epic := str("epic", "The id or the key of an epic: autopilot takes its ready items. Not with keys.")
	keys := action.Arg{Name: "keys", Type: action.Strings, Help: "The keys of the items that autopilot takes. Not with epic."}
	plans := str("plans", "auto: a plan that passes its review goes on to Ship. review: it stops for you.")
	on := func(help string) action.Arg {
		return action.Arg{Name: "on", Type: action.Bool, Help: help, Required: true}
	}
	length := action.Arg{Name: "for", Type: action.String, Help: "How long: 1h to 72h, 1d to 7d, until HH:MM, until tomorrow, or until mon to sun.", Required: true}
	key := action.Arg{Name: "key", Type: action.String, Help: "The key of an item, for example OVERSIRE-12.", Required: true}
	return []action.Spec{
		{ID: "autopilot.get", Title: "Autopilot status", Kind: action.Read, Command: "autopilot", Run: a.atProject(a.get),
			Args: []action.Arg{project, dirs},
			Help: "Gives the Autopilot switch of a project and what runs: on, paused until a time, or off. Give `project`, or `dirs` (folders) " +
				"to find the project. Returns AutopilotStatus."},
		{ID: "autopilot.preview", Title: "Autopilot dry run", Kind: action.Read, Command: "autopilot on", Run: a.atProject(a.previewAction),
			Args: []action.Arg{project, dirs, slots, epic, keys, plans},
			Help: "Gives what autopilot does in a project when it is on: the items that start first, the runbooks, the merge rule and the stop rules. " +
				"It changes nothing. `slots`, `epic`, `keys` and `plans` are those of autopilot.set. Give `project`, or `dirs` (folders) to find the project. " +
				"Returns AutopilotPreview."},
		{ID: "autopilot.set", Title: "Turn autopilot on or off", Kind: action.Outward, Command: "autopilot on", Run: a.atProject(a.set),
			Args: []action.Arg{project, dirs, on("True: turn autopilot on. False: turn it off."), {Name: "slots", Type: action.Int,
				Help: "1 to 4. The other args apply with on."}, epic, keys, plans},
			Help: "Turns autopilot on or off for a project. On: it plans, ships, merges on the home and sets Done, in `slots` (1 to 4); it never pushes. " +
				"A person turns it on at once. An agent gets a question, unless the project lets agents do it: a person answers it in OverSire or " +
				"with autopilot.answer. `epic` or `keys` limit the items, `plans` says what a passed plan does. `on` false with `plans` changes only " +
				"the plans: the switch stays. Give `project`, or `dirs` (folders) to find the project. Returns AutopilotStatus."},
		{ID: "autopilot.answer", Title: "Answer an agent", Kind: action.Outward, Command: "autopilot answer", HumanOnly: true,
			Run: a.atProject(a.answerAction), Args: []action.Arg{project, dirs,
				{Name: "answer", Type: action.String, Help: "yes, no or always. always: yes, and agents turn autopilot on with no question.", Required: true}},
			Help: "Answers the agent that asks to turn autopilot on for a project. Returns AutopilotStatus."},
		{ID: "autopilot.agents", Title: "Let agents turn on autopilot", Kind: action.Settings, Command: "autopilot agents",
			Run: a.atProject(a.agentsAction), Args: []action.Arg{project, dirs, on("True: agents turn autopilot on with no question.")},
			Help: "Sets if agents turn autopilot on for a project with no question. Returns AutopilotStatus."},
		{ID: "autopilot.pause", Title: "Pause autopilot", Kind: action.Change, Command: "autopilot pause", Run: a.atProject(a.pauseAction),
			Args: []action.Arg{project, dirs, length},
			Help: "Pauses the new starts of a project until a time. The running steps finish. `for` says how long. Returns AutopilotStatus."},
		{ID: "autopilot.resume", Title: "Resume autopilot", Kind: action.Change, Command: "autopilot resume", Run: a.atProject(a.resumeAction),
			Args: []action.Arg{project, dirs},
			Help: "Ends the pause of a project now. A global pause stays. Returns AutopilotStatus."},
		{ID: "autopilot.skip", Title: "Skip an item", Kind: action.Change, Command: "autopilot skip", Run: a.skipAction,
			Args: []action.Arg{key},
			Help: "Autopilot no longer follows the item, until the next turn on. A running step goes on."},
		{ID: "autopilot.list", Title: "List autopilot", Kind: action.Read, Command: "autopilot", Run: a.list,
			Args: []action.Arg{project, dirs},
			Help: "Gives the Autopilot switch of each project, and the global pause. When `project` or `dirs` (folders) names a project, " +
				"`here` holds its full status. Returns AutopilotOverview."},
		{ID: "autopilot.pauseAll", Title: "Pause all projects", Kind: action.Change, Command: "autopilot pause", Run: a.pauseAllAction,
			Args: []action.Arg{length},
			Help: "Pauses the new starts of all projects until a time. The switches stay, so autopilot comes back at the time. `for` says how long. " +
				"Returns AutopilotOverview."},
		{ID: "autopilot.resumeAll", Title: "Resume all projects", Kind: action.Change, Command: "autopilot resume", Run: a.resumeAllAction,
			Help: "Ends the global pause now. A project with its own pause stays paused. Returns AutopilotOverview."},
		{ID: "queue.view", Title: "Queue pages", Kind: action.Read, Command: "queue show", Run: a.viewAction,
			Args: []action.Arg{str("project", "The project identifier. Optional: without it, all projects.")},
			Help: "Gives the queue of each project for the queue pages: the autopilot status, the lane, the map order, the items " +
				"that need you, the items that merged today and the open plan changes. Returns QueueView."},
	}
}

// project finds the project of the args.
func (a *Autopilot) project(in autopilotArgs) (work.Snap, error) {
	p, err := a.o.Board.ProjectAt(in.Project, in.Dirs)
	if err != nil {
		return work.Snap{}, err
	}
	return a.o.Board.Project(p.Summary.Ref.StoreKey())
}

// atProject decodes the args and finds the project of the call.
func (a *Autopilot) atProject(run func(context.Context, server.Who, work.Snap, autopilotArgs) (action.Answer, error)) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		var in autopilotArgs
		if err := c.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		p, err := a.project(in)
		if err != nil {
			return action.Answer{}, err
		}
		return run(ctx, c.Who, p, in)
	}
}

// answered gives the summary with the status of the project.
func (a *Autopilot) answered(ctx context.Context, p work.Snap, summary string, err error) (action.Answer, error) {
	if err != nil {
		return action.Answer{}, err
	}
	st, err := a.status(ctx, p)
	return action.Answer{Summary: summary, Data: st}, err
}

func (a *Autopilot) get(ctx context.Context, _ server.Who, p work.Snap, _ autopilotArgs) (action.Answer, error) {
	st, err := a.status(ctx, p)
	slots := number(st.Slots, "slot")
	var line string
	switch st.State {
	case modeOn:
		line = fmt.Sprintf("Autopilot on · %s · %d of %s busy", name(p), st.Busy, slots)
	case "paused":
		line = "Autopilot paused until " + a.when(*st.Until)
		if st.PausedBy == "all" {
			line += " in all projects"
		}
		line += " · " + name(p)
	default:
		line = "Autopilot off · " + name(p)
	}
	return action.Answer{Summary: line, Data: st}, err
}

func (a *Autopilot) previewAction(ctx context.Context, _ server.Who, p work.Snap, in autopilotArgs) (action.Answer, error) {
	s, err := a.check(in.scope())
	if err != nil {
		return action.Answer{}, err
	}
	pv, err := a.preview(ctx, p, s)
	summary := fmt.Sprintf("Dry run for %s: %s, %s now.", name(p), number(pv.Slots, "slot"), number(len(pv.Order)+pv.MoreReady, "ready item"))
	if pv.Refusal != "" {
		summary += " Autopilot does not turn on: " + pv.Refusal
	}
	return action.Answer{Summary: summary, Data: pv}, err
}

func (a *Autopilot) set(ctx context.Context, who server.Who, p work.Snap, in autopilotArgs) (action.Answer, error) {
	if in.On == nil {
		return action.Answer{}, action.NotAllowed("Give on: true or false.")
	}
	id := p.Summary.Identifier
	if *in.On {
		st, err := a.On(ctx, who, id, in.scope())
		summary := "Autopilot of " + name(p) + " is on."
		if st.Ask != nil {
			summary = "Autopilot of " + name(p) + " waits for your yes in OverSire."
		}
		return action.Answer{Summary: summary, Data: st}, err
	}
	s, err := a.check(in.scope())
	if err != nil {
		return action.Answer{}, err
	}
	if s.Plans != "" {
		next := "goes on to Ship"
		if s.Plans == "review" {
			next = "stops for you"
		}
		return a.answered(ctx, p, "In "+name(p)+", a plan that passes its review "+next+".", a.setPlans(ctx, who, p, s.Plans))
	}
	was, err := a.Off(ctx, who, id, "")
	verb := "was"
	if was {
		verb = "is"
	}
	return a.answered(ctx, p, "Autopilot of "+name(p)+" "+verb+" off.", err)
}

func (a *Autopilot) answerAction(ctx context.Context, who server.Who, p work.Snap, in autopilotArgs) (action.Answer, error) {
	summary, err := a.answer(ctx, who, p, strings.ToLower(in.Answer))
	return a.answered(ctx, p, summary, err)
}

func (a *Autopilot) agentsAction(ctx context.Context, who server.Who, p work.Snap, in autopilotArgs) (action.Answer, error) {
	if in.On == nil {
		return action.Answer{}, action.NotAllowed("Give on: true or false.")
	}
	summary := "An agent asks before it turns on autopilot of " + name(p) + "."
	if *in.On {
		summary = "Agents turn on autopilot of " + name(p) + " with no question."
	}
	return a.answered(ctx, p, summary, a.setAgents(ctx, who, p, *in.On))
}

// length gives the end of a pause of the args.
func (a *Autopilot) length(spec string) (time.Time, error) {
	until, ok := pauseUntil(spec, a.o.Now())
	if !ok {
		return until, action.NotAllowed("Give 1h to 72h, 1d to 7d, until HH:MM, until tomorrow, or until mon to sun.")
	}
	return until.UTC().Truncate(time.Second), nil
}

func (a *Autopilot) pauseAction(ctx context.Context, who server.Who, p work.Snap, in autopilotArgs) (action.Answer, error) {
	until, err := a.length(in.For)
	if err != nil {
		return action.Answer{}, err
	}
	return a.answered(ctx, p, "Autopilot of "+name(p)+" is paused.", a.pauseProject(ctx, who, p, until, strings.TrimSpace(in.For)))
}

func (a *Autopilot) resumeAction(ctx context.Context, who server.Who, p work.Snap, _ autopilotArgs) (action.Answer, error) {
	was, err := a.resume(ctx, who, p)
	summary := "Autopilot of " + name(p) + " was not paused."
	if was {
		summary = "Autopilot of " + name(p) + " is resumed."
	}
	return a.answered(ctx, p, summary, err)
}

func (a *Autopilot) skipAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in autopilotArgs
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Key == "" {
		return action.Answer{}, action.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	summary, err := a.skip(ctx, c.Who, in.Key)
	return action.Answer{Summary: summary}, err
}

func (a *Autopilot) list(ctx context.Context, c action.Call) (action.Answer, error) {
	var in autopilotArgs
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	o, err := a.overview(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	// A call with no project of its own lists the projects only.
	if p, err := a.project(in); err == nil {
		st, err := a.status(ctx, p)
		if err != nil {
			return action.Answer{}, err
		}
		o.Here = &st
	}
	on := 0
	for _, l := range o.Projects {
		if l.State != modeOff {
			on++
		}
	}
	line := "Autopilot is on in no project."
	if on > 0 {
		line = "Autopilot on in " + number(on, "project")
	}
	if o.AllPausedUntil != nil {
		line += " · all paused until " + o.AllPausedUntil.In(a.o.Now().Location()).Format("Mon 15:04")
	}
	return action.Answer{Summary: line, Data: o}, nil
}

func (a *Autopilot) pauseAllAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in autopilotArgs
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	until, err := a.length(in.For)
	if err != nil {
		return action.Answer{}, err
	}
	if err := a.pauseAll(ctx, c.Who, until, strings.TrimSpace(in.For)); err != nil {
		return action.Answer{}, err
	}
	o, err := a.overview(ctx)
	return action.Answer{Summary: "All projects are paused until " + until.In(a.o.Now().Location()).Format("Mon 15:04") + ".", Data: o}, err
}

func (a *Autopilot) resumeAllAction(ctx context.Context, c action.Call) (action.Answer, error) {
	was, err := a.resumeAll(ctx, c.Who)
	if err != nil {
		return action.Answer{}, err
	}
	summary := "No global pause."
	if was {
		summary = "All projects are resumed."
	}
	o, err := a.overview(ctx)
	return action.Answer{Summary: summary, Data: o}, err
}
