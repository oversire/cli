package pace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/config"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

// EntryKind tells how a gate entry names the calls of a worker.
type EntryKind string

const (
	KindSession  EntryKind = "session"  // a session that OverSire started: the ids name the book session
	KindSubagent EntryKind = "subagent" // a subagent: the ids name the agent, or the child session of OpenCode
)

// GateEntry is one paced worker in the gate file. The hook reads it with no network.
type GateEntry struct {
	Kind           EntryKind  `json:"kind"`
	IDs            []string   `json:"ids"`
	Key            string     `json:"key,omitempty"`
	Account        string     `json:"account,omitempty"`
	Label          string     `json:"label,omitempty"`
	Stage          Stage      `json:"stage"`
	UsedPercent    float64    `json:"used"`
	ReservePercent float64    `json:"reserve"`
	Until          *time.Time `json:"until,omitempty"`
}

// GateFile is the pace gate file: the automatic work of this daemon and the stage of each account.
type GateFile struct {
	At      time.Time   `json:"at"`
	Entries []GateEntry `json:"entries"`
}

// MaxGateAge is the age after which the gate file refuses nothing: a daemon that stopped never parks work.
const MaxGateAge = 5 * time.Minute

// GatePath gives <data>/pace/gate.json.
func GatePath(data string) string { return filepath.Join(data, "pace", "gate.json") }

// LoadGateFile reads the gate file. ok is false for a missing file, a bad file and a file older than MaxGateAge.
func LoadGateFile(path string, now time.Time) (GateFile, bool) {
	var f GateFile
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &f) != nil || f.At.IsZero() || now.Sub(f.At) > MaxGateAge || f.At.After(now.Add(time.Minute)) {
		return GateFile{}, false
	}
	return f, true
}

// WriteGateFile writes the gate file through a temporary file, with mode 0600.
func WriteGateFile(path string, f GateFile) error { return config.WriteJSON(path, f) }

// Match finds the entry of a call. A subagent entry matches the agent id, and for OpenCode the session id too: the
// plugin names each session of a task by its own id. A session entry matches OVERSIRE_SESSION, the Orca pane (not
// for OpenCode: the pane of the shared service), the harness session id and "cli:" with that id.
func (f GateFile) Match(c sessionhooks.GateCall) (GateEntry, bool) {
	open := isOpenCode(c.Harness)
	for _, e := range f.Entries {
		if e.Kind == KindSubagent && e.namesSubagent(c, open) {
			return e, true
		}
	}
	for _, e := range f.Entries {
		if e.Kind == KindSession && e.namesSession(c, open) {
			return e, true
		}
	}
	return GateEntry{}, false
}

func (e GateEntry) namesSubagent(c sessionhooks.GateCall, openCode bool) bool {
	return c.Agent != "" && slices.Contains(e.IDs, c.Agent) || openCode && c.Session != "" && slices.Contains(e.IDs, c.Session)
}

func (e GateEntry) namesSession(c sessionhooks.GateCall, openCode bool) bool {
	return c.Env.OversireSession != "" && slices.Contains(e.IDs, c.Env.OversireSession) ||
		!openCode && c.Env.PaneKey != "" && slices.Contains(e.IDs, c.Env.PaneKey) ||
		c.Session != "" && (slices.Contains(e.IDs, c.Session) || slices.Contains(e.IDs, "cli:"+c.Session))
}

func isOpenCode(harness string) bool { return harness == "opencode" || harness == "opencode2" }
