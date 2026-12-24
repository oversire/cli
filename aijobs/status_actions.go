package aijobs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
)

// Hooks are what the actions of a session result do outside of the record.
type Hooks struct {
	Send    func(ctx context.Context, key, text string) error
	Release func(key string) // frees the queue slot of the item
}

func (j *Status) WithHooks(h Hooks) *Status {
	j.hooks = h
	return j
}

const snoozeFor = 24 * time.Hour

func (j *Status) resultActions() []action.Spec {
	args := []action.Arg{
		{Name: "key", Type: action.String, Help: "The key of the item, for example OVERSIRE-12."},
		{Name: "id", Type: action.String, Help: "The status id."},
		{Name: "result", Type: action.Object, Help: "A result that the app made with no AI. The daemon keeps it, then acts."},
	}
	spec := func(id, title, command, help string, act func(context.Context, Record) error) action.Spec {
		return action.Spec{ID: id, Title: title, Kind: action.Change, Command: command,
			Help: help + " Give the item key or the status id.", Args: args,
			Run: func(ctx context.Context, c action.Call) (action.Answer, error) {
				r, err := j.result(c)
				if err == nil {
					err = act(ctx, r)
				}
				if err != nil {
					return action.Answer{}, err
				}
				return action.Answer{Summary: title + ": " + r.Key + ".", Data: j.current(r)}, nil
			}}
	}
	set := func(change func(*Record)) func(context.Context, Record) error {
		return func(_ context.Context, r Record) error { return j.change(r, change) }
	}
	return []action.Spec{
		spec("status.approve", "Approve result", "session result approve",
			"Accepts the end-of-turn result of the session. A stuck session gets its nudge. A finished one frees its queue slot.", j.approve),
		spec("status.ask", "Ask the agent", "session result ask",
			"Asks the agent to go on with the open steps of a result that is not finished.", j.ask),
		spec("status.hold", "Hold result", "session result hold", "Keeps the result open for later.",
			set(func(r *Record) { r.Handled = "held" })),
		spec("status.markBlocked", "Mark blocked", "session result blocked",
			"Marks the session as not finished: it waits for the developer.", set(func(r *Record) {
				r.Reply.State = "blocked"
				if len(r.Reply.NeedsYou) == 0 {
					for _, next := range r.Reply.Next {
						r.Reply.NeedsYou = append(r.Reply.NeedsYou, Step{Text: next, Kind: "other"})
					}
				}
				r.Ticks = make([]bool, len(r.Reply.NeedsYou))
			})),
		spec("status.snooze", "Snooze result", "session result snooze", "Hides the result for one day.",
			set(func(r *Record) {
				until := j.o.Now().Add(snoozeFor).UTC().Truncate(time.Second)
				r.SnoozedUntil = &until
			})),
	}
}

// result gives the record that a call names: by id, else by key. A result that the call gives is kept first, when
// the store has no newer one.
func (j *Status) result(c action.Call) (Record, error) {
	var in struct {
		Key, ID string
		Result  *Record
	}
	if err := c.Decode(&in); err != nil {
		return Record{}, err
	}
	if in.Result != nil {
		if err := j.keep(*in.Result); err != nil {
			return Record{}, err
		}
	}
	if in.ID != "" {
		bodies, err := j.o.Out.Bodies(statusKind)
		if err != nil {
			return Record{}, err
		}
		for _, b := range bodies {
			var r Record
			if json.Unmarshal(b, &r) == nil && r.ID == in.ID {
				return r, nil
			}
		}
	}
	if in.Key != "" {
		if r, raw := j.stored(strings.ToUpper(in.Key)); raw != nil {
			return r, nil
		}
	}
	name := in.Key
	if name == "" {
		name = in.ID
	}
	if name == "" {
		name = "it"
	}
	return Record{}, action.NotAllowed("No session result for %s.", name)
}

func (j *Status) keep(r Record) error {
	if r.ID == "" || r.Key == "" {
		return action.NotAllowed("The result needs an id and a key.")
	}
	r.Key = strings.ToUpper(r.Key)
	j.write.Lock()
	defer j.write.Unlock()
	if cur, raw := j.stored(r.Key); raw != nil && (cur.ID == r.ID || cur.At.After(r.At)) {
		return nil
	}
	return j.o.Out.Put(statusKind, r.Key, r.Message, r, statusKeep)
}

// change writes r with f. A new result of the item came in the meantime: it stays open.
func (j *Status) change(r Record, f func(*Record)) error {
	j.write.Lock()
	defer j.write.Unlock()
	cur, raw := j.stored(r.Key)
	if raw == nil || cur.ID != r.ID {
		return nil
	}
	f(&cur)
	return j.o.Out.Put(statusKind, cur.Key, cur.Message, cur, statusKeep)
}

// current is the record of the item of r now.
func (j *Status) current(r Record) Record {
	if cur, raw := j.stored(r.Key); raw != nil && cur.ID == r.ID {
		return cur
	}
	return r
}

func approved(r *Record) { r.Handled = "approved" }

func (j *Status) approve(ctx context.Context, r Record) error {
	if r.Reply.State == "stuck" && r.Reply.Nudge != "" {
		return j.tell(ctx, r, r.Reply.Nudge)
	}
	if r.Reply.State == "done" && slices.Contains([]string{"", "quiet", "done"}, r.Phase) {
		j.hooks.Release(r.Key)
	}
	return j.change(r, approved)
}

func (j *Status) ask(ctx context.Context, r Record) error {
	text := "The goal of " + r.Key + " is not met yet. Continue."
	if len(r.Reply.Next) > 0 {
		text = "The goal of " + r.Key + " is not met yet. Continue with:\n- " + strings.Join(r.Reply.Next, "\n- ")
	}
	return j.tell(ctx, r, text)
}

// tell sends text to the session. A failed send keeps the result open.
func (j *Status) tell(ctx context.Context, r Record, text string) error {
	if err := j.hooks.Send(ctx, r.Key, text); err != nil {
		return fmt.Errorf("Could not send to the session of %s: %s", r.Key, err)
	}
	return j.change(r, approved)
}
