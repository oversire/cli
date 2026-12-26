package notices

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/wire"
)

type sound int

const (
	asks sound = iota + 1
	fails
	ready
)

func (s sound) on(set wire.NoticeSounds) bool {
	return s == asks && set.Asks || s == fails && set.Fails || s == ready && set.Ready
}

// needKinds are the kinds of Needs you that make a notice. CI notices come from the events.
var needKinds = map[wire.NeedsKind]struct {
	head  string
	level wire.NoticeLevel
	sound sound
}{
	wire.NeedsQuestion:    {"? Question", wire.NoticeTimeSensitive, asks},
	wire.NeedsPermission:  {"? Permission", wire.NoticeTimeSensitive, asks},
	wire.NeedsGate:        {"⏸ Runbook waits", wire.NoticeTimeSensitive, asks},
	wire.NeedsInput:       {"⏸ Needs your input", wire.NoticeTimeSensitive, asks},
	wire.NeedsBlocked:     {"⏸ Waits on you", wire.NoticeActive, asks},
	wire.NeedsStepEnded:   {"⏸ Runbook waits", wire.NoticeTimeSensitive, asks},
	wire.NeedsRoundLimit:  {"⏸ Runbook waits", wire.NoticeTimeSensitive, asks},
	wire.NeedsUsageLimit:  {"◆ Usage limit", wire.NoticeActive, fails},
	wire.NeedsStuck:       {"⚠ Looks stuck", wire.NoticeActive, fails},
	wire.NeedsNotFinished: {"⚠ Not finished", wire.NoticeActive, fails},
	wire.NeedsDone:        {"✓ Agent done", wire.NoticeActive, ready},
	wire.NeedsReview:      {"→ Review", wire.NoticeActive, ready},
	wire.NeedsMention:     {"@ Mentioned you", wire.NoticeActive, ready},
}

// needs makes a notice for each new row, and closes the notice of a row that went away. The caller holds mu.
func (d *Desk) needs(list wire.NeedsList, questions []wire.QuestionRow) {
	set := d.s.Settings()
	present := map[string]bool{}
	for _, r := range list.Rows {
		kind, ok := needKinds[r.Kind]
		if !ok {
			continue
		}
		id := ID("need:" + r.Key)
		present[id] = true
		if d.rows[r.Key] == r.ID {
			continue
		}
		d.rows[r.Key] = r.ID
		if d.now().Sub(r.At) > fresh || muted(set, r.Key, r.Detail) || !waitsNotice(set, r) {
			d.drop(id)
			continue
		}
		n := &notice{source: "need", Notice: wire.Notice{ID: id, At: r.At, Title: kind.head + " · " + r.Key,
			Subtitle: r.Title, Body: excerpt(r.Reason, 200), Thread: thread(r.Key), Level: kind.level,
			Sound: kind.sound.on(set.Notices.Sound), Route: RowRoute(r)}}
		if r.Kind == wire.NeedsQuestion || r.Kind == wire.NeedsPermission {
			if i := slices.IndexFunc(questions, func(q wire.QuestionRow) bool { return "needs/"+q.ID == r.Page }); i >= 0 {
				n.question(questions[i])
			}
		} else {
			n.buttons = RowButtons(r)
		}
		d.put(n)
	}
	for id, n := range d.open {
		if n.source == "need" && !present[id] {
			d.drop(id)
		}
	}
	for key := range d.rows {
		if !present[ID("need:"+key)] {
			delete(d.rows, key)
		}
	}
}

// waitsNotice applies the switches of the agent notices.
func waitsNotice(set settings.Settings, r wire.NeedsRow) bool {
	items := set.ItemNotices(project(r.Key))
	switch r.Kind {
	case wire.NeedsInput, wire.NeedsQuestion, wire.NeedsPermission:
		return items.AgentWaiting
	case wire.NeedsDone:
		return set.Notices.SessionDone && items.AgentDone
	case wire.NeedsMention:
		return items.Mention
	}
	return true
}

// RowButtons gives the buttons of a row of Needs you from its acts. A session that waits and a mention also
// take a text.
func RowButtons(r wire.NeedsRow) (out []Button) {
	page := RowRoute(r)
	for _, a := range r.Acts {
		switch {
		case r.Kind == wire.NeedsInput && a.Path == "":
			out = append(out, route("Open session", page))
		// A row that asks first opens its page, which asks.
		case a.Path == "" || a.Ask != "":
			out = append(out, route(a.Label, page))
		default:
			out = append(out, call(a.Label, post(a.Path, a.Body)))
		}
	}
	switch r.Kind {
	case wire.NeedsInput:
		if isKey(r.Key) {
			out = append(out, reply(action("session.send", map[string]any{"key": r.Key}), "text", "Write to the session"))
		}
	case wire.NeedsMention:
		out = append(out, reply(action("item.comment", map[string]any{"key": r.Key}), "body", "Write a comment"))
	}
	return out
}

// question gives the answer buttons. The labels of the options go in the body of the call: a label of a button
// is never text of an agent.
func (n *notice) question(q wire.QuestionRow) {
	session := n.Route
	if q.Key != nil && isKey(*q.Key) {
		session = "item/" + *q.Key + "/session"
	}
	answer := func(label, value string) Button {
		b := call(label, action("question.answer", map[string]any{"id": q.ID, "answer": value}))
		b.Answers = true
		return b
	}
	if len(q.Items) == 1 && q.Answerable {
		item := q.Items[0]
		switch {
		case item.Kind == wire.QuestionApprove:
			deny := answer("Deny", wire.OptionDeny)
			deny.Destructive = true
			n.buttons = append(n.buttons, answer("Approve", wire.OptionAllow), deny)
		case item.Kind == wire.QuestionSingle && len(item.Options) <= 3:
			for i, option := range item.Options {
				n.buttons = append(n.buttons, answer(strconv.Itoa(i+1), option))
				n.Body += fmt.Sprintf("\n%d. %s", i+1, excerpt(option, 80))
			}
		}
		if (item.Kind == wire.QuestionFree || item.AllowsOther) && len(n.buttons) < 3 {
			b := reply(action("question.answer", map[string]any{"id": q.ID}), "answer", "Write an answer")
			b.Answers = true
			n.buttons = append(n.buttons, b)
		}
	}
	n.buttons = append(n.buttons, route("Open session", session))
}

// isKey tells that a key of Needs you names an item, not a run, a repo or a session.
func isKey(key string) bool {
	_, number, ok := strings.Cut(key, "-")
	_, err := strconv.Atoi(number)
	return ok && err == nil
}

// project gives the identifier of the project of a key, or "".
func project(key string) string {
	if !isKey(key) {
		return ""
	}
	p, _, _ := strings.Cut(key, "-")
	return strings.ToUpper(p)
}

func thread(key string) string { return strings.ToLower(project(key)) }

// muted tells that the project of the key or the machine sends no notice.
func muted(set settings.Settings, key, machine string) bool {
	return project(key) != "" && set.Project(project(key)).Muted ||
		machine != "" && slices.ContainsFunc(set.Notices.MutedMachines, func(m string) bool { return strings.EqualFold(m, machine) })
}

// RowRoute gives the route of the page of a row. A pull request has the address of the code host.
func RowRoute(r wire.NeedsRow) string {
	rest, ok := strings.CutPrefix(r.Page, "https://github.com/")
	if !ok {
		return r.Page
	}
	if p := strings.Split(rest, "/"); len(p) == 4 && p[2] == "pull" {
		return "pr/" + p[0] + "/" + p[1] + "/" + p[3]
	}
	return "prs"
}
