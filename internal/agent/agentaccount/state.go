package agentaccount

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/oversire/cli/internal/agent"

	"github.com/oversire/cli/internal/core/config"
)

const stateVersion = 1

// state is the file <data>/agent-accounts.json on home. It is not in the home store: the store syncs each
// record to all apps, and the daemon keeps its own ledger also with a cloud home (as <data>/leases.json).
type state struct {
	Version   int                     `json:"version"`
	Levels    agent.AgentLimitLevels  `json:"levels"`
	Acks      []agent.AgentAccountAck `json:"acks"`
	Crossings map[string]crossing     `json:"crossings"`
	History   map[string]window       `json:"history"`
	Machines  map[string]snapshot     `json:"machines"`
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

// loadState reads path. found is false for a missing file. A bad file gives a warning and an empty state.
func loadState(path string, log *slog.Logger) (st state, found bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newState(), false
	}
	if err != nil {
		log.Warn("agentaccount: cannot read the ledger; it starts empty", "path", path, "err", err)
		return newState(), true
	}
	st = newState()
	if err := json.Unmarshal(data, &st); err != nil {
		log.Warn("agentaccount: the ledger is not valid; it starts empty", "path", path, "err", err)
		return newState(), true
	}
	if err := CheckLevels(st.Levels); err != nil {
		log.Warn("agentaccount: the levels of the ledger are not valid; the defaults apply", "path", path)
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

func (st state) save(path string) error { return config.WriteJSON(path, st) }
