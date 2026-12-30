package launch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// MachineSessions are the sessions of one machine of the group. An offline machine has none.
type MachineSessions struct {
	Machine  string
	Sessions []session.DaemonSession
	Offline  bool
	LastSeen *time.Time
}

// All reads the sessions of each machine of the group, in parallel.
func (d *Desk) All(ctx context.Context) []MachineSessions {
	members := d.members()
	out := make([]MachineSessions, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			list, err := d.sessionsOf(ctx, m.Machine)
			out[i] = MachineSessions{Machine: m.Machine, Sessions: list, Offline: err != nil, LastSeen: m.LastSeen}
		})
	}
	wg.Wait()
	return out
}

func (d *Desk) members() []fleet.GroupMember {
	if list := d.o.Group.Members(); len(list) > 0 {
		return list
	}
	return []fleet.GroupMember{d.o.Group.Self()}
}

func (d *Desk) member(name string) (fleet.GroupMember, bool) {
	list := d.members()
	i := slices.IndexFunc(list, func(m fleet.GroupMember) bool { return strings.EqualFold(m.Machine, name) })
	if i < 0 {
		return fleet.GroupMember{}, false
	}
	return list[i], true
}

func (d *Desk) sessionsOf(ctx context.Context, machine string) ([]session.DaemonSession, error) {
	var page session.DaemonSessionsPage
	if err := d.reach(ctx, machine, listWait, methodGet, "/v1/sessions?schema=3", nil, &page); err != nil {
		return nil, err
	}
	for i := range page.Sessions {
		page.Sessions[i].Machine = machine
	}
	return page.Sessions, nil
}

// offline is the text of a machine that does not answer.
func (d *Desk) offline(machine string, lastSeen *time.Time) string {
	if lastSeen == nil {
		return machine + " is offline. It was never seen."
	}
	n := max(d.o.Now().Sub(*lastSeen), 0)
	ago := fmt.Sprintf("%dd", int(n.Hours()/24))
	switch {
	case n < time.Minute:
		ago = fmt.Sprintf("%ds", int(n.Seconds()))
	case n < time.Hour:
		ago = fmt.Sprintf("%dm", int(n.Minutes()))
	case n < 24*time.Hour:
		ago = fmt.Sprintf("%dh", int(n.Hours()))
	}
	return fmt.Sprintf("%s is offline. Last seen %s ago.", machine, ago)
}

// Session gives the session of the item key, on any machine of the group. It looks at the start keys of the item (Work,
// runbook step, Plan), then at the link of the item, then at the only live session in its folder. The first of these
// with a live session wins, else the first with an ended one.
func (d *Desk) Session(ctx context.Context, key string) (session.DaemonSession, bool, error) {
	var none session.DaemonSession
	key = strings.ToUpper(strings.TrimSpace(key))
	all := d.All(ctx)
	var list []session.DaemonSession
	for _, m := range all {
		list = append(list, m.Sessions...)
	}
	link, _, err := d.o.Links.Get(key)
	if err != nil {
		return none, false, err
	}
	started, live := d.startedSession(ctx, key, link.Pane, all, list)
	if live {
		return started, true, nil
	}
	if s, ok := d.folderSession(key, list); ok {
		return s, true, nil
	}
	if started.ID != "" {
		return started, true, nil
	}
	// The session can be on a machine that does not answer.
	for _, m := range all {
		if m.Offline && (m.Machine == d.Machine() || m.Machine == link.Workspace.Account.ID) {
			return none, false, errors.New(d.offline(m.Machine, m.LastSeen))
		}
	}
	return none, false, nil
}

// startedSession looks at the start keys of the item, then at pane, the pane of its link. It gives the first live
// session, else the first ended one with live false.
func (d *Desk) startedSession(ctx context.Context, key, pane string, all []MachineSessions, list []session.DaemonSession) (
	s session.DaemonSession, live bool) {
	var steps []string
	var ended session.DaemonSession
	for _, match := range []func(session.DaemonSession) bool{
		func(s session.DaemonSession) bool { return s.Key == "work:"+key },
		func(s session.DaemonSession) bool { return slices.Contains(steps, s.ID) },
		func(s session.DaemonSession) bool { return slices.Contains(session.PlanItems(s), key) },
		func(s session.DaemonSession) bool { return pane != "" && s.ID == pane },
	} {
		s, ok := newest(list, match)
		if ok && session.Live(s) {
			return s, true
		}
		if ok && ended.ID == "" {
			ended = s
		}
		// The runs are read only when no Work session is live.
		if steps == nil {
			steps = d.stepSessions(ctx, key, all)
		}
	}
	return ended, false
}

// folderSession gives the only live session in the folder that the item is bound to.
func (d *Desk) folderSession(key string, list []session.DaemonSession) (session.DaemonSession, bool) {
	var none session.DaemonSession
	b, ok := d.o.Bindings.Get(key)
	if !ok || b.Mode == binding.WorktreeParent {
		return none, false
	}
	var in []session.DaemonSession
	for _, s := range list {
		if session.Live(s) && strings.EqualFold(s.Machine, b.Machine) && inside(s.Cwd, b.Dir()) {
			in = append(in, s)
		}
	}
	if len(in) != 1 {
		return none, false
	}
	return in[0], true
}

// newest gives the last updated match. A live session is before an ended one.
func newest(list []session.DaemonSession, match func(session.DaemonSession) bool) (session.DaemonSession, bool) {
	var best session.DaemonSession
	found := false
	for _, s := range list {
		if !match(s) {
			continue
		}
		live, was := session.Live(s), session.Live(best)
		if !found || (live && !was) || (live == was && s.UpdatedAt.After(best.UpdatedAt)) {
			best, found = s, true
		}
	}
	return best, found
}

// stepRuns is the part of a runbook run that names the sessions of its steps. internal/flow/runbook has the whole
// run: it imports this package.
type stepRuns struct {
	Steps []struct {
		DaemonSession string `json:"daemonSession"`
	} `json:"steps"`
}

// stepSessions gives the ids of the sessions of the runbook runs of key, from each machine that has a step session.
func (d *Desk) stepSessions(ctx context.Context, key string, all []MachineSessions) []string {
	ids := []string{}
	for _, m := range all {
		if !slices.ContainsFunc(m.Sessions, func(s session.DaemonSession) bool { return strings.HasPrefix(s.Key, "runbook:") }) {
			continue
		}
		var runs []stepRuns
		if err := d.Call(ctx, m.Machine, methodGet, "/v1/runbook-runs?item="+url.QueryEscape(key), nil, &runs); err != nil {
			continue
		}
		for _, run := range runs {
			for _, st := range run.Steps {
				if st.DaemonSession != "" {
					ids = append(ids, st.DaemonSession)
				}
			}
		}
	}
	return ids
}

func inside(path, dir string) bool {
	path, dir = filepath.ToSlash(path), filepath.ToSlash(dir)
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// KeyOf gives the item key of a session, or "": of its start key, its link, its bound folder, else its group folder.
func (d *Desk) KeyOf(s session.DaemonSession) string {
	if k, ok := session.ItemOf(session.DaemonSession{Key: s.Key}); ok {
		return k
	}
	if s.ID != "" { // a link holds a session id
		if links, err := d.o.Links.All(); err == nil {
			for key, l := range links {
				if l.Pane == s.ID {
					return key
				}
			}
		}
	}
	if b, ok := d.o.Bindings.On(s.Machine, s.Cwd); ok {
		return b.Key
	}
	s.Key = ""
	name, _ := session.ItemOf(s)
	key, _ := session.NormalKey(name)
	return key
}

// Send types text into the session of the item and presses Return.
func (d *Desk) Send(ctx context.Context, key, text string) error {
	if text == "" {
		return app.NotAllowed("The text is empty.")
	}
	s, err := d.of(ctx, key)
	if err != nil {
		return err
	}
	_, err = d.Order(ctx, s.Machine, session.SendPayload{Session: s.Ref(), Text: text}, sendWait)
	return err
}

// of is Session for a call that needs one.
func (d *Desk) of(ctx context.Context, key string) (session.DaemonSession, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if key == "" {
		return session.DaemonSession{}, app.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	s, ok, err := d.Session(ctx, key)
	if err == nil && !ok {
		err = app.NotAllowed("%s has no session.", key)
	}
	return s, err
}

// talk are the actions on the sessions that run.
func (d *Desk) talk() []app.Action {
	need := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help, Required: true}
	}
	lines := func(help string) app.ActionArg { return app.ActionArg{Name: "lines", Type: app.ArgInt, Help: help} }
	key := need("key", "The item key, for example OVERSIRE-12.")
	machine := need("machine", "The machine name.")
	session := need("session", "The session id from machine.sessions.")
	return []app.Action{
		{ID: "session.send", Title: "Send to session", Kind: app.ActionOutward, Command: "session send", HumanOnly: true, Run: d.send,
			Help: "Types the text into the agent terminal of the item or of the session, and presses Return. Give `key` or `session`.",
			Args: []app.ActionArg{arg("key", key.Help), arg("session", "The session id from session.list, in place of a key."),
				arg("machine", "The machine of `session`. Default: this machine."), need("text", "The text.")}},
		{ID: "session.stop", Title: "Stop session", Kind: app.ActionChange, Command: "session stop", HumanOnly: true, Run: d.stop,
			Help: "Stops the agent of a session. The worktree and the turns stay.",
			Args: []app.ActionArg{need("id", "The session id from session.list."), arg("machine", "The machine of the session. Default: this machine.")}},
		{ID: "session.history", Title: "Session history", Kind: app.ActionRead, Command: "session history", Run: d.history,
			Help: "Reads the turns of the agent session of the item: the first prompt, earlier turns and the last turn.",
			Args: []app.ActionArg{key}},
		{ID: "session.tail", Title: "Session screen", Kind: app.ActionRead, Command: "session tail", Run: d.tail,
			Help: "Reads the last lines of the agent terminal of the item.",
			Args: []app.ActionArg{key, lines("The number of lines, at most 200. Default 40.")}},
		{ID: "session.list", Title: "Sessions", Kind: app.ActionRead, Command: "session ls", Run: d.list,
			Help: "Lists the agent sessions of each machine of the group. Returns {sessions, offline}, each session with " +
				"its id and the item key when OverSire knows it."},
		{ID: "session.reveal", Title: "Show terminal", Kind: app.ActionChange, Command: "session reveal", Run: d.reveal,
			Help: "Shows the agent terminal of the item in Orca. Only on the machine of the session.",
			Args: []app.ActionArg{arg("key", key.Help), arg("card", "An Orca card id, in place of a key.")}},
		{ID: "session.read", Title: "Read session", Kind: app.ActionRead, Command: "machine read", Run: d.read,
			Help: "Reads an agent session on a machine of the group: its state, prompt, last message and the last screen lines.",
			Args: []app.ActionArg{machine, session, lines("Screen lines, at most 200. Default 40.")}},
		{ID: "session.ask", Title: "Ask session", Kind: app.ActionOutward, Command: "machine ask", HumanOnly: true, Run: d.ask,
			Help: "Types the text into an agent session on a machine of the group and waits for the reply. With `readOnly` " +
				"(default), the agent gets the rule to answer only and change no files.",
			Args: []app.ActionArg{machine, session, need("text", "The question."),
				{Name: "timeoutSec", Type: app.ArgInt, Help: "10 to 600. Default 180."},
				{Name: "readOnly", Type: app.ArgBool, Help: "Default true."}}},
		{ID: "machine.sessions", Title: "Machine sessions", Kind: app.ActionRead, Command: "machine sessions", Run: d.machineSessions,
			Help: "Lists the agent sessions on a machine of the group: id, agent, repo, branch, state and the last message.",
			Args: []app.ActionArg{machine}},
		{ID: "order.start", Title: "Start on machine", Kind: app.ActionOutward, Command: "machine start", HumanOnly: true, Run: d.startOn,
			Help: "Starts an agent session for the item on another machine of the group. `repo` is the repo path on that machine.",
			Args: []app.ActionArg{machine, key, need("repo", "The repo path on the machine."),
				arg("agent", "The agent name. Empty: the project default."), arg("prompt", "Empty: the project prompt of the item.")}},
		{ID: "order.get", Title: "Order state", Kind: app.ActionRead, Command: "machine order", Run: d.order,
			Help: "Reads the state and the result of a work order on a machine of the group.",
			Args: []app.ActionArg{machine, need("id", "The order id.")}},
		{ID: "question.answerRemote", Title: "Answer on machine", Kind: app.ActionChange, Command: "question answer", Run: d.answerOn,
			Help: "Answers an agent question on a machine of the group. `answers` maps each question item id to an option label, " +
				"a list of labels, or text.",
			Args: []app.ActionArg{machine, need("id", "The question id."),
				{Name: "answers", Type: app.ArgObject, Help: "Item id → label, labels or text.", Required: true},
				arg("note", "A note for the agent.")}},
	}
}

func (d *Desk) send(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Key, Session, Machine, Text string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	switch {
	case (in.Key == "") == (in.Session == ""):
		return app.Answer{}, app.NotAllowed("Give the key of an item or the id of a session.")
	case in.Key != "" && in.Machine != "":
		return app.Answer{}, app.NotAllowed("Give a machine only with the id of a session.")
	case in.Key != "":
		if err := d.Send(ctx, in.Key, in.Text); err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: "Sent to the session of " + strings.ToUpper(strings.TrimSpace(in.Key)) + "."}, nil
	case in.Text == "":
		return app.Answer{}, app.NotAllowed("The text is empty.")
	}
	s, err := d.byID(ctx, in.Machine, in.Session)
	if err != nil {
		return app.Answer{}, err
	}
	// A session whose turn ended is done. It still takes a text.
	if s.State == session.PhaseFailed {
		return app.Answer{}, app.NotAllowed("The session ended already.")
	}
	if _, err := d.Order(ctx, s.Machine, session.SendPayload{Session: s.Ref(), Text: in.Text}, sendWait); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "Sent to the session."}, nil
}

// byID gives the session with the id on machine. Empty: this machine.
func (d *Desk) byID(ctx context.Context, machine, id string) (session.DaemonSession, error) {
	var none session.DaemonSession
	name := cmp.Or(machine, d.o.Group.Self().Machine)
	m, ok := d.member(name)
	if !ok {
		return none, app.NotAllowed("%s is not in the group.", name)
	}
	list, err := d.sessionsOf(ctx, m.Machine)
	if err != nil {
		return none, errors.New(d.offline(m.Machine, m.LastSeen))
	}
	i := slices.IndexFunc(list, func(s session.DaemonSession) bool { return s.ID == id })
	if i < 0 {
		return none, app.NotAllowed("No session with this id on %s.", m.Machine)
	}
	return list[i], nil
}

func (d *Desk) stop(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ ID, Machine string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := d.byID(ctx, in.Machine, in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	if !session.Live(s) {
		return app.Answer{}, app.NotAllowed("The session ended already.")
	}
	if _, err := d.Order(ctx, s.Machine, session.StopPayload{Session: s.Ref()}, sendWait); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "The session stops."}, nil
}

func (d *Desk) history(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Key string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := d.of(ctx, in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	res, err := d.Order(ctx, s.Machine, session.HistoryPayload{Session: s.Ref()}, sendWait)
	if err != nil {
		return app.Answer{}, err
	}
	if res.Digest == nil {
		return app.Answer{}, fmt.Errorf("%s gave no history.", s.Machine) //nolint:staticcheck // a person reads the text
	}
	return app.Answer{Summary: fmt.Sprintf("%d turns.", res.Digest.Turns), Data: res.Digest}, nil
}

// screen reads the last lines of s: 40 with no number, at most 200.
func (d *Desk) screen(ctx context.Context, s session.DaemonSession, lines *int) ([]string, error) {
	n := 40
	if lines != nil {
		n = min(max(*lines, 1), 200)
	}
	res, err := d.Order(ctx, s.Machine, session.ReadPayload{Session: s.Ref(), Lines: n}, sendWait)
	if err != nil {
		return nil, err
	}
	return res.Lines, nil
}

func (d *Desk) tail(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key   string
		Lines *int
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := d.of(ctx, in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	lines, err := d.screen(ctx, s, in.Lines)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: cmp.Or(strings.Join(lines, "\n"), "The screen is empty.")}, nil
}

// firstLine gives the first line of text, at most n runes.
func firstLine(text string, n int) string {
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	if r := []rune(text); len(r) > n {
		return string(r[:n]) + "…"
	}
	return text
}

func (d *Desk) list(ctx context.Context, c app.Call) (app.Answer, error) {
	data := session.MachineSessions{Sessions: []session.SessionRow{}}
	for _, m := range d.All(ctx) {
		if m.Offline {
			data.Offline = append(data.Offline, session.OfflineMachine{Machine: m.Machine, LastSeen: m.LastSeen})
		}
		for _, s := range m.Sessions {
			state := string(s.State)
			if s.Reason == session.ReasonQuestion {
				state = "needsInput"
			}
			message := strings.TrimSpace(s.LastMessage)
			if r := []rune(message); len(r) > 300 {
				message = string(r[:300]) + "…"
			}
			row := session.SessionRow{Machine: m.Machine, ID: s.ID, Key: d.KeyOf(s), Local: m.Machine == c.Who.Machine,
				Agent: s.Harness, Runtime: s.Runtime, Account: s.Account, View: s.View, State: state, Since: s.StateSince,
				Repo: s.Repo, Branch: s.Branch, Workspace: s.Workspace, Message: message, Auto: s.Auto, Limit: s.Limit,
				Title: firstLine(s.Prompt, 100)}
			if kind, _, found := strings.Cut(s.Key, ":"); found {
				row.Kind = kind
			}
			if d.o.Board != nil && row.Key != "" {
				if it, err := d.o.Board.Item(row.Key); err == nil {
					row.Title = it.Item.Title
				}
			}
			data.Sessions = append(data.Sessions, row)
		}
	}
	return app.Answer{Summary: count(len(data.Sessions), "session"), Data: data}, nil
}

func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s.", n, word)
}

// reveal shows a terminal in Orca. Only the user at the machine of the session sees it.
func (d *Desk) reveal(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Key, Card string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	self := d.o.Group.Self().Machine
	var t shown
	var err error
	if in.Card != "" {
		t, err = d.cardTerminal(ctx, self, in.Card)
	} else {
		t, err = d.itemTerminal(ctx, in.Key)
	}
	if err != nil {
		return app.Answer{}, err
	}
	elsewhere := fmt.Errorf("Orca cannot show the %s: it runs on %s.", t.what, t.at) //nolint:staticcheck // a person reads the text
	if t.at != self || c.Who.Machine != self {
		return app.Answer{}, elsewhere
	}
	if t.ref.ID == "" {
		return app.Answer{}, errors.New("Orca cannot show the worktree: The worktree has no live terminal.") //nolint:staticcheck // a person reads the text
	}
	err = d.reach(ctx, self, sendWait, methodPost, "/v1/reveal", t.ref, nil)
	if remote, ok := errors.AsType[*fleet.RemoteError](err); ok && remote.Code == statusNotImplemented {
		return app.Answer{}, elsewhere // this machine has no screen for the runtime
	}
	if err != nil {
		return app.Answer{}, fmt.Errorf("Orca cannot show the %s: %w", t.what, err) //nolint:staticcheck // a person reads the text
	}
	return app.Answer{Summary: t.done}, nil
}

// shown is the terminal that reveal shows: what it is, the answer of a show, and the machine that has it.
type shown struct {
	ref            session.SessionRef
	what, done, at string
}

// cardTerminal gives the terminal of the Orca card on self, the machine of the daemon.
func (d *Desk) cardTerminal(ctx context.Context, self, card string) (shown, error) {
	t := shown{what: "worktree", done: "Orca shows the worktree.", at: self}
	var page session.DaemonWorkspacesPage
	if err := d.Call(ctx, self, methodGet, "/v1/workspaces", nil, &page); err != nil {
		return t, err
	}
	for _, w := range page.Workspaces {
		i := slices.IndexFunc(w.Terminals, func(t session.DaemonTerminal) bool { return !t.Orphaned })
		if w.ID == card && i >= 0 {
			t.ref = session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: w.Runtime, ID: "local"}, ID: w.ID}, ID: w.Terminals[i].ID}
		}
	}
	// A card that is not here is a card of the sessions machine.
	if t.ref.ID == "" {
		t.at = d.Machine()
	}
	return t, nil
}

// itemTerminal gives the terminal of the session of the item key.
func (d *Desk) itemTerminal(ctx context.Context, key string) (shown, error) {
	s, ok, err := d.Session(ctx, key)
	if err != nil {
		return shown{}, err
	}
	if !ok {
		return shown{}, app.NotAllowed("Give the key of an item with a session.")
	}
	t := shown{what: "terminal", done: "Orca shows the terminal of " + strings.ToUpper(strings.TrimSpace(key)) + ".", at: s.Machine,
		ref: s.Ref()}
	t.ref.ID = cmp.Or(s.Terminal, t.ref.ID)
	return t, nil
}

// onMachine runs an action on the machine name. A machine that is offline or unknown gives an answer, not an error.
func (d *Desk) onMachine(title, name string, run func(machine string) (app.Answer, error)) (app.Answer, error) {
	gone := func(why string) (app.Answer, error) {
		return app.Answer{Summary: why, Data: map[string]any{"offline": true}}, nil
	}
	m, ok := d.member(name)
	if !ok {
		return gone(name + " is not in the group.")
	}
	a, err := run(m.Machine)
	switch {
	case errors.Is(err, fleet.ErrDown) || errors.Is(err, errNoDaemon):
		return gone(d.offline(m.Machine, m.LastSeen))
	case err != nil && !app.Refused(err):
		err = fmt.Errorf("%s on %s: %w", title, m.Machine, err)
	}
	return a, err
}

func (d *Desk) machineSessions(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Machine string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	return d.onMachine("Machine sessions", in.Machine, func(m string) (app.Answer, error) {
		list, err := d.sessionsOf(ctx, m)
		if list == nil {
			list = []session.DaemonSession{}
		}
		return app.Answer{Summary: count(len(list), "session"), Data: list}, err
	})
}

func (d *Desk) read(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Machine, Session string
		Lines            *int
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	return d.onMachine("Read session", in.Machine, func(m string) (app.Answer, error) {
		var s session.DaemonSession
		if err := d.reach(ctx, m, callWait, methodGet, "/v1/sessions/"+url.PathEscape(in.Session)+"?schema=3", nil, &s); err != nil {
			return app.Answer{}, err
		}
		s.Machine = m
		data := map[string]any{"session": s}
		if s.Workspace != "" {
			// A screen that cannot be read does not stop the read of the session.
			if lines, err := d.screen(ctx, s, in.Lines); err == nil {
				data["screen"] = lines
			}
		}
		return app.Answer{Summary: fmt.Sprintf("%s on %s: %s. %s", s.Harness, m, s.State, s.LastMessage), Data: data}, nil
	})
}

func (d *Desk) ask(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Machine, Session, Text string
		TimeoutSec             int
		ReadOnly               *bool
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if in.Text == "" {
		return app.Answer{}, app.NotAllowed("The text is empty.")
	}
	a := session.SessionAsk{Text: in.Text, ReadOnly: in.ReadOnly, TimeoutSec: min(max(cmp.Or(in.TimeoutSec, session.DefaultAskTimeout), 10), session.MaxAskTimeout)}
	return d.onMachine("Ask session", in.Machine, func(m string) (app.Answer, error) {
		var r session.SessionAskReply
		err := d.reach(ctx, m, a.Timeout()+30*time.Second, methodPost, "/v1/sessions/"+url.PathEscape(in.Session)+"/ask", a, &r)
		if remote, ok := errors.AsType[*fleet.RemoteError](err); ok && json.Unmarshal(remote.Body, &r) == nil && r.Message != "" {
			why := r.Message
			if r.ScreenTail != "" {
				why += "\nScreen:\n" + r.ScreenTail
			}
			err = errors.New(why)
		}
		if err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: cmp.Or(r.Reply, "The turn ended with no reply."), Data: r}, nil
	})
}

// startOn gives a start to the machine and does not wait for it: order.get reads it.
func (d *Desk) startOn(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Machine, Key, Repo, Agent, Prompt string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	return d.onMachine("Start on machine", in.Machine, func(m string) (app.Answer, error) {
		if in.Repo == "" {
			return app.Answer{}, app.NotAllowed("Give the repo path on %s.", m)
		}
		it, err := d.o.Board.Item(in.Key)
		if err != nil {
			return app.Answer{}, app.NotAllowed("No loaded item %s.", in.Key)
		}
		key, ref := it.Item.Key, it.Ref()
		set := d.o.Settings.Now()
		project := set.Project(it.Project.Summary.Identifier)
		standard := cmp.Or(project.Agent, set.Projects.Runtime.Agent)
		name := cmp.Or(in.Agent, standard)
		ag, err := d.agentOn(m, name, it.Project, Vars{Name: key, Key: key, Title: it.Item.Title})
		if err != nil {
			return app.Answer{}, app.NotAllowed("%s", err)
		}
		if name == standard && project.AgentModel != "" {
			ag.Model = project.AgentModel
		}
		ag.Command = "" // the daemon of m makes its own command
		req := session.LaunchRequest{Repo: in.Repo, Item: &ref, Prompt: cmp.Or(in.Prompt,
			workPrompt(cmp.Or(project.Prompt, set.Projects.Runtime.Prompt), it.Item, ".wt/"+strings.ToLower(key)))}
		ag.Apply(&req)
		id, now := "wo-"+app.RandomHex(8), d.o.Now().UTC()
		o := orders.WorkOrder{ID: id, Runner: m, Runtime: agent.RuntimeOversire, Suggestion: id, CreatedAt: now, ExpiresAt: now.Add(startWait),
			State: orders.StateQueued, Payload: req}
		if err := d.reach(ctx, m, callWait, methodPost, "/v1/orders", o, nil); err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: fmt.Sprintf("Order %s starts %s on %s. Read it with order.get.", id, key, m),
			Data: map[string]any{"id": id}}, nil
	})
}

func (d *Desk) order(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Machine, ID string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	return d.onMachine("Order state", in.Machine, func(m string) (app.Answer, error) {
		var st orders.OrderState
		if err := d.reach(ctx, m, callWait, methodGet, "/v1/orders/"+url.PathEscape(in.ID), nil, &st); err != nil {
			return app.Answer{}, err
		}
		summary := fmt.Sprintf("The order is %s.", st.State)
		if st.Result != nil && st.Result.Error != "" {
			summary += " " + st.Result.Error
		}
		return app.Answer{Summary: summary, Data: st}, nil
	})
}

func (d *Desk) answerOn(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Machine, ID, Note string
		Answers           map[string]any
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	a := session.QuestionAnswer{ID: in.ID, Note: in.Note}
	for id, v := range in.Answers {
		item := session.QuestionAnswerItem{ID: id, Choices: []string{}}
		switch v := v.(type) {
		case string:
			item.Other = v
		case []any:
			for _, x := range v {
				if label, ok := x.(string); ok {
					item.Choices = append(item.Choices, label)
				}
			}
		}
		a.Items = append(a.Items, item)
	}
	if len(a.Items) == 0 {
		return app.Answer{}, app.NotAllowed("Give the answers.")
	}
	slices.SortFunc(a.Items, func(x, y session.QuestionAnswerItem) int { return strings.Compare(x.ID, y.ID) })
	return d.onMachine("Answer on machine", in.Machine, func(m string) (app.Answer, error) {
		var res session.DaemonAnswerResult
		err := d.reach(ctx, m, sendWait, methodPost, "/v1/questions/"+url.PathEscape(in.ID)+"/answer", a, &res)
		if remote, ok := errors.AsType[*fleet.RemoteError](err); ok && json.Unmarshal(remote.Body, &res) == nil && res.Message != "" {
			err = errors.New(res.Message)
		}
		if err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: "The answer is sent.", Data: res}, nil
	})
}
