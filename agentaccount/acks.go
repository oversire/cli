package agentaccount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/oversire/cli/wire"
)

var (
	ErrNoAccount = errors.New("no agent account")
	ErrNoWindow  = errors.New("no window of the agent account")
)

// notFound is ErrNoAccount or ErrNoWindow with the text of the 404 answer.
type notFound struct {
	kind error
	text string
}

func (e notFound) Error() string { return e.text }
func (e notFound) Unwrap() error { return e.kind }

// Actor is who acknowledges or changes the levels. Name has no email: git user.name, else the machine name,
// or harness/session for an agent.
type Actor struct {
	Type    wire.ActorType
	Name    string
	Via     string
	Machine string // the machine of the caller
}

// Ack adds an acknowledge for each matching window at Warn or higher, or removes the matching acks with Undo.
// No account: all accounts. No window: each window. It gives the records that it added or removed.
func (l *Ledger) Ack(ctx context.Context, req wire.AgentAccountAckRequest, by Actor) (wire.AgentAccountAckResult, error) {
	l.mu.Lock()
	now := l.clock().UTC()
	res := wire.AgentAccountAckResult{Acks: []wire.AgentAccountAck{}}
	targets := l.accounts
	if req.Account != "" {
		i := slices.IndexFunc(l.accounts, func(a wire.AgentAccount) bool { return a.ID == req.Account })
		if i < 0 {
			l.mu.Unlock()
			return res, notFound{ErrNoAccount, fmt.Sprintf("No agent account %s.", req.Account)}
		}
		targets = l.accounts[i : i+1]
		if req.Window != "" && !slices.ContainsFunc(l.windows(targets[0]), func(w wire.AgentLimitWindow) bool { return w.Ref() == req.Window }) {
			l.mu.Unlock()
			return res, notFound{ErrNoWindow, fmt.Sprintf("%s has no window %s.", req.Account, req.Window)}
		}
	}
	var rows []wire.EventDraft
	if req.Undo {
		l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k wire.AgentAccountAck) bool {
			if (req.Account != "" && k.Account != req.Account) || (req.Window != "" && k.Window != req.Window) || (req.Level != "" && k.Level != req.Level) {
				return false
			}
			res.Acks = append(res.Acks, k)
			rows = append(rows, ackRow(l.account(k.Account), k, ackActionUndo, by, now))
			return true
		})
	} else {
		for _, a := range targets {
			for _, w := range l.windows(a) {
				if (req.Window != "" && w.Ref() != req.Window) || !atWarn(w.Level) || (req.Level != "" && w.Level.Rank() > req.Level.Rank()) {
					continue
				}
				k := wire.AgentAccountAck{Account: a.ID, Window: w.Ref(), Level: w.Level, ResetsAt: w.ResetsAt, By: by.Name, At: now}
				if slices.ContainsFunc(l.st.Acks, func(o wire.AgentAccountAck) bool { return sameAck(o, k) }) {
					continue
				}
				l.st.Acks = append(l.st.Acks, k)
				res.Acks = append(res.Acks, k)
				rows = append(rows, ackRow(a, k, ackActionAdd, by, now))
			}
		}
	}
	var err error
	if len(rows) > 0 {
		err = l.saveLocked()
	}
	l.mu.Unlock()
	l.emit(ctx, rows)
	return res, err
}

// SetLevels checks and saves the levels, writes settings.changed, and runs the crossings with the new levels.
// The same levels again write nothing. The answer has no via.
func (l *Ledger) SetLevels(ctx context.Context, in wire.AgentLimitLevels, by Actor) (wire.AgentLimitLevels, error) {
	if err := CheckLevels(in); err != nil {
		return wire.AgentLimitLevels{}, err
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
	changed := wire.EventDraft{
		ID:        "limits:" + l.machine() + ":-:settings:" + strconv.FormatInt(now.UnixMilli(), 10),
		At:        now.UTC(),
		Kind:      wire.KindSettingsChanged,
		ActorType: cmp.Or(by.Type, wire.ActorHuman),
		Actor:     by.Name,
		Via:       cmp.Or(by.Via, rowVia),
		Summary:   "Limits settings changed from " + from,
		Payload:   payload(map[string]any{"section": "limits", "keys": keys, "from": from}),
	}
	l.st.Levels = in
	rows, err := l.apply(now)
	l.mu.Unlock()
	l.emit(ctx, append([]wire.EventDraft{changed}, rows...))
	return in, err
}

// account gives the merged account with the id, or an account with only the id when it is gone.
func (l *Ledger) account(id string) wire.AgentAccount {
	if i := slices.IndexFunc(l.accounts, func(a wire.AgentAccount) bool { return a.ID == id }); i >= 0 {
		return l.accounts[i]
	}
	return wire.AgentAccount{ID: id}
}

// ackRow gives the limits.acknowledged row of one added or removed record. A human row keeps the actor of the writer.
func ackRow(a wire.AgentAccount, k wire.AgentAccountAck, action string, by Actor, now time.Time) wire.EventDraft {
	tail := string(k.Level) + ":ack:"
	text := summary(wire.KindLimitsAcknowledged, a, RefWindow(k.Window), k.Level)
	if action == ackActionUndo {
		tail = string(k.Level) + ":unack:"
		text = undoSummary(a, k)
	}
	d := wire.EventDraft{
		ID:        eventID(k.Account, k.Window, k.ResetsAt, tail+strconv.FormatInt(now.UnixMilli(), 10)),
		At:        now,
		Kind:      wire.KindLimitsAcknowledged,
		ActorType: cmp.Or(by.Type, wire.ActorHuman),
		Via:       cmp.Or(by.Via, rowVia),
		Summary:   text,
		Payload: payload(ackPayload{
			Account: k.Account, Harness: a.Harness, Window: k.Window, Level: k.Level, ResetsAt: k.ResetsAt, Action: action,
		}),
	}
	if d.ActorType != wire.ActorHuman {
		d.Actor = by.Name
	}
	return d
}

// sameAck compares the acknowledge key: account, window, level and resetsAt.
func sameAck(a, b wire.AgentAccountAck) bool {
	return a.Account == b.Account && a.Window == b.Window && a.Level == b.Level && sameReset(a.ResetsAt, b.ResetsAt)
}
