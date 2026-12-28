package agentaccount

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

// Actor is who acknowledges or changes the levels. Name has no email: git user.name, else the machine name,
// or harness/session for an agent.
type Actor struct {
	Type    event.ActorType
	Name    string
	Via     string
	Machine string // the machine of the caller
}

// Ack adds an acknowledge for each matching window at Warn or higher, or removes the matching acks with Undo.
// No account: all accounts. No window: each window. It gives the records that it added or removed.
func (l *Ledger) Ack(ctx context.Context, req agent.AgentAccountAckRequest, by Actor) (agent.AgentAccountAckResult, error) {
	l.mu.Lock()
	now := l.clock().UTC()
	res := agent.AgentAccountAckResult{Acks: []agent.AgentAccountAck{}}
	targets, err := l.targets(req)
	if err != nil {
		l.mu.Unlock()
		return res, err
	}
	var rows []event.Draft
	if req.Undo {
		res.Acks, rows = l.removeAcks(req, by, now)
	} else {
		res.Acks, rows = l.addAcks(targets, req, by, now)
	}
	l.mu.Unlock()
	if len(rows) > 0 {
		err = l.save(ctx)
	}
	l.emit(ctx, rows)
	return res, err
}

// targets gives the accounts of the request. An account or a window that is not there is an error.
func (l *Ledger) targets(req agent.AgentAccountAckRequest) ([]agent.AgentAccount, error) {
	if req.Account == "" {
		return l.accounts, nil
	}
	i := slices.IndexFunc(l.accounts, func(a agent.AgentAccount) bool { return a.ID == req.Account })
	if i < 0 {
		return nil, app.Refuse(app.NotFound, "No agent account %s.", req.Account)
	}
	if req.Window != "" && !slices.ContainsFunc(l.windows(l.accounts[i]), func(w agent.AgentLimitWindow) bool { return w.Ref() == req.Window }) {
		return nil, app.Refuse(app.NotFound, "%s has no window %s.", req.Account, req.Window)
	}
	return l.accounts[i : i+1], nil
}

// removeAcks removes the acks that match req. It gives them and their rows.
func (l *Ledger) removeAcks(req agent.AgentAccountAckRequest, by Actor, now time.Time) (acks []agent.AgentAccountAck, rows []event.Draft) {
	acks = []agent.AgentAccountAck{}
	l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k agent.AgentAccountAck) bool {
		if (req.Account != "" && k.Account != req.Account) || (req.Window != "" && k.Window != req.Window) || (req.Level != "" && k.Level != req.Level) {
			return false
		}
		acks = append(acks, k)
		rows = append(rows, ackRow(l.account(k.Account), k, ackActionUndo, by, now))
		return true
	})
	return acks, rows
}

// addAcks adds the acks of the targets that are not there. It gives them and their rows.
func (l *Ledger) addAcks(targets []agent.AgentAccount, req agent.AgentAccountAckRequest, by Actor, now time.Time) (acks []agent.AgentAccountAck, rows []event.Draft) {
	acks = []agent.AgentAccountAck{}
	for _, a := range targets {
		for _, w := range l.windows(a) {
			if (req.Window != "" && w.Ref() != req.Window) || !atWarn(w.Level) || (req.Level != "" && w.Level.Rank() > req.Level.Rank()) {
				continue
			}
			k := agent.AgentAccountAck{Account: a.ID, Window: w.Ref(), Level: w.Level, ResetsAt: w.ResetsAt, By: by.Name, At: now}
			if slices.ContainsFunc(l.st.Acks, func(o agent.AgentAccountAck) bool { return sameAck(o, k) }) {
				continue
			}
			l.st.Acks = append(l.st.Acks, k)
			acks = append(acks, k)
			rows = append(rows, ackRow(a, k, ackActionAdd, by, now))
		}
	}
	return acks, rows
}

// SetLevels checks and saves the levels, writes settings.changed, and runs the crossings with the new levels.
// The same levels again write nothing. The answer has no via.
func (l *Ledger) SetLevels(ctx context.Context, in agent.AgentLimitLevels, by Actor) (agent.AgentLimitLevels, error) {
	if err := CheckLevels(in); err != nil {
		return agent.AgentLimitLevels{}, err
	}
	in.Via = ""
	l.mu.Lock()
	old := l.st.Levels
	if old == in {
		l.mu.Unlock()
		return in, nil
	}
	keys := []string{}
	if old.WarnAt != in.WarnAt {
		keys = append(keys, "warnAt")
	}
	if old.HighAt != in.HighAt {
		keys = append(keys, "highAt")
	}
	now := l.clock()
	from := cmp.Or(by.Machine, l.machine())
	changed := event.Draft{
		ID:        "limits:" + l.machine() + ":-:settings:" + strconv.FormatInt(now.UnixMilli(), 10),
		At:        now.UTC(),
		Kind:      settings.KindSettingsChanged,
		ActorType: cmp.Or(by.Type, event.ActorHuman),
		Actor:     by.Name,
		Via:       cmp.Or(by.Via, rowVia),
		Summary:   "Limits settings changed from " + from,
		Payload:   payload(map[string]any{"section": "limits", "keys": keys, "from": from}),
	}
	l.st.Levels = in
	rows := l.apply(now)
	l.mu.Unlock()
	err := l.save(ctx)
	l.emit(ctx, append([]event.Draft{changed}, rows...))
	return in, err
}

// account gives the merged account with the id, or an account with only the id when it is gone.
func (l *Ledger) account(id string) agent.AgentAccount {
	if i := slices.IndexFunc(l.accounts, func(a agent.AgentAccount) bool { return a.ID == id }); i >= 0 {
		return l.accounts[i]
	}
	return agent.AgentAccount{ID: id}
}

// ackRow gives the limits.acknowledged row of one added or removed record. A human row keeps the actor of the writer.
func ackRow(a agent.AgentAccount, k agent.AgentAccountAck, action string, by Actor, now time.Time) event.Draft {
	tail := string(k.Level) + ":ack:"
	text := summary(agent.KindLimitsAcknowledged, a, RefWindow(k.Window), k.Level)
	if action == ackActionUndo {
		tail = string(k.Level) + ":unack:"
		text = undoSummary(a, k)
	}
	d := event.Draft{
		ID:        eventID(k.Account, k.Window, k.ResetsAt, tail+strconv.FormatInt(now.UnixMilli(), 10)),
		At:        now,
		Kind:      agent.KindLimitsAcknowledged,
		ActorType: cmp.Or(by.Type, event.ActorHuman),
		Via:       cmp.Or(by.Via, rowVia),
		Summary:   text,
		Payload: payload(ackPayload{
			Account: k.Account, Harness: a.Harness, Window: k.Window, Level: k.Level, ResetsAt: k.ResetsAt, Action: action,
		}),
	}
	if d.ActorType != event.ActorHuman {
		d.Actor = by.Name
	}
	return d
}

// sameAck compares the acknowledge key: account, window, level and resetsAt.
func sameAck(a, b agent.AgentAccountAck) bool {
	return a.Account == b.Account && a.Window == b.Window && a.Level == b.Level && sameReset(a.ResetsAt, b.ResetsAt)
}

// OpenLevel gives the worst level of a window at Warn or higher that no acknowledge holds, or "".
func OpenLevel(a agent.AgentAccount, acks []agent.AgentAccountAck) agent.AgentLimitLevel {
	var windows []agent.AgentLimitWindow
	if a.Limits != nil {
		windows = a.Limits.Windows
		if a.Limits.Rejected && atWarn(a.Level) && !slices.ContainsFunc(windows, func(w agent.AgentLimitWindow) bool { return atWarn(w.Level) }) {
			windows = append(slices.Clone(windows), agent.AgentLimitWindow{Key: rejectedRef, Level: a.Level})
		}
	}
	var worst agent.AgentLimitLevel
	for _, w := range windows {
		ref := w.Ref()
		acked := slices.ContainsFunc(acks, func(k agent.AgentAccountAck) bool {
			return k.Account == a.ID && k.Window == ref && k.Level.Rank() >= w.Level.Rank() && (ref == rejectedRef || sameReset(k.ResetsAt, w.ResetsAt))
		})
		if atWarn(w.Level) && !acked && (worst == "" || w.Level.Rank() > worst.Rank()) {
			worst = w.Level
		}
	}
	return worst
}
