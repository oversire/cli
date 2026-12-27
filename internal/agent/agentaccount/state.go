package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/store"
)

const stateVersion = 1

// The documents in core.db. The head has the id of the old file. The machines and the window histories change
// often, so each one is a document of its own.
const (
	ledgerKind    = "agent.accounts"
	headID        = "agent-accounts"
	machinePrefix = "machine/"
	historyPrefix = "history/"
)

// state is the ledger on home. It is not in the home store: the store syncs each record to all apps, and the
// daemon keeps its own ledger also with a cloud home (as <data>/leases.json).
type state struct {
	Version   int                     `json:"version"`
	Levels    agent.AgentLimitLevels  `json:"levels"`
	Acks      []agent.AgentAccountAck `json:"acks"`
	Crossings map[string]crossing     `json:"crossings"`
	History   map[string]window       `json:"history,omitempty"`
	Machines  map[string]snapshot     `json:"machines,omitempty"`
	Secrets   []agent.AgentAccount    `json:"secrets"`
}

// crossing is the highest level that a window crossed since its resetsAt.
type crossing struct {
	ResetsAt      *time.Time            `json:"resetsAt,omitempty"`
	Level         agent.AgentLimitLevel `json:"level"`
	FirstRejected *time.Time            `json:"firstRejected,omitempty"`
}

// snapshot is the last report of one machine.
type snapshot struct {
	Report agent.AgentAccountReport `json:"report"`
	SeenAt time.Time                `json:"seenAt"`
}

func newState() state {
	return state{
		Version:   stateVersion,
		Levels:    agent.DefaultAgentLimitLevels,
		Acks:      []agent.AgentAccountAck{},
		Crossings: map[string]crossing{},
		History:   map[string]window{},
		Machines:  map[string]snapshot{},
		Secrets:   []agent.AgentAccount{},
	}
}

// MoveState copies <data>/agent-accounts.json into core.db, one time. A file that does not read does not stop
// the start.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	err := db.Docs(ledgerKind).Copy(ctx, data, headID+".json", nil)
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		slog.WarnContext(ctx, "agentaccount: cannot read the old ledger; it starts empty", "err", err)
		return nil
	}
	return err
}

// parseHead reads the head document. ok is false for a bad one, which gives an empty state.
func parseHead(body []byte, log *slog.Logger) (st state, ok bool) {
	st = newState()
	if err := json.Unmarshal(body, &st); err != nil {
		log.Warn("agentaccount: the ledger is not valid; it starts empty", "err", err)
		return newState(), false
	}
	if err := CheckLevels(st.Levels); err != nil {
		log.Warn("agentaccount: the levels of the ledger are not valid; the defaults apply")
		st.Levels = agent.DefaultAgentLimitLevels
	}
	st.Levels.Via = ""
	st.Version = stateVersion
	if st.Acks == nil {
		st.Acks = []agent.AgentAccountAck{}
	}
	if st.Crossings == nil {
		st.Crossings = map[string]crossing{}
	}
	if st.History == nil {
		st.History = map[string]window{}
	}
	if st.Machines == nil {
		st.Machines = map[string]snapshot{}
	}
	if st.Secrets == nil {
		st.Secrets = []agent.AgentAccount{}
	}
	return st, true
}

// stateDocs keeps the state in core.db. It holds the body of each document, so a save writes only what changed.
type stateDocs struct {
	db    *store.DB
	saved map[string][]byte
}

// load reads the documents. found is false without the head.
func (d *stateDocs) load(ctx context.Context, log *slog.Logger) (st state, found bool, err error) {
	list, err := d.db.Docs(ledgerKind).All(ctx)
	if err != nil {
		return newState(), false, fmt.Errorf("agentaccount: read the ledger: %w", err)
	}
	d.saved = map[string][]byte{}
	for _, doc := range list {
		d.saved[doc.ID] = doc.Body
	}
	head, found := d.saved[headID]
	if !found {
		return newState(), false, nil
	}
	st, ok := parseHead(head, log)
	if !ok {
		return st, true, nil
	}
	for id, body := range d.saved {
		if name, is := strings.CutPrefix(id, machinePrefix); is {
			var s snapshot
			if json.Unmarshal(body, &s) == nil {
				st.Machines[name] = s
			}
		} else if key, is := strings.CutPrefix(id, historyPrefix); is {
			var w window
			if json.Unmarshal(body, &w) == nil {
				st.History[key] = w
			}
		}
	}
	return st, true, nil
}

// save writes the documents that changed and deletes those that are gone, in one transaction.
func (d *stateDocs) save(ctx context.Context, st state) error {
	next, err := st.documents()
	if err != nil || maps.EqualFunc(next, d.saved, bytes.Equal) {
		return err
	}
	docs := d.db.Docs(ledgerKind)
	err = d.db.Tx(ctx, func(tx *store.Tx) error {
		for id, body := range next {
			if !bytes.Equal(body, d.saved[id]) {
				if err := docs.PutTx(tx, id, json.RawMessage(body)); err != nil {
					return err
				}
			}
		}
		for id := range d.saved {
			if _, ok := next[id]; !ok {
				if err := docs.DeleteTx(tx, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		d.saved = next
	}
	return err
}

// documents gives the body of each document of st.
func (st state) documents() (map[string][]byte, error) {
	all := map[string]any{}
	for name, s := range st.Machines {
		all[machinePrefix+name] = s
	}
	for key, w := range st.History {
		all[historyPrefix+key] = w
	}
	st.Machines, st.History = nil, nil
	all[headID] = st
	out := make(map[string][]byte, len(all))
	for id, v := range all {
		body, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[id] = body
	}
	return out, nil
}
