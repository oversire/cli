package agentaccount

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
)

const (
	rowActor = "agent-limits"
	rowVia   = "daemon"

	// rejectedRef is the window ref of a refused call when the account gives no window.
	rejectedRef = "rejected"
)

// The payloads of the limits.* kinds. Each holds only the fields of its own schema.
type (
	warnedPayload struct {
		Account     string                `json:"account"`
		Harness     string                `json:"harness"`
		Plan        string                `json:"plan,omitempty"`
		Window      string                `json:"window"`
		Level       agent.AgentLimitLevel `json:"level"`
		UsedPercent float64               `json:"usedPercent"`
		ResetsAt    *time.Time            `json:"resetsAt,omitempty"`
		FullAt      *time.Time            `json:"fullAt,omitempty"`
	}
	reachedPayload struct {
		Account     string     `json:"account"`
		Harness     string     `json:"harness"`
		Plan        string     `json:"plan,omitempty"`
		Window      string     `json:"window"`
		UsedPercent *float64   `json:"usedPercent,omitempty"`
		ResetsAt    *time.Time `json:"resetsAt,omitempty"`
		Rejected    bool       `json:"rejected,omitempty"`
	}
	resetPayload struct {
		Account  string                `json:"account"`
		Harness  string                `json:"harness"`
		Plan     string                `json:"plan,omitempty"`
		Window   string                `json:"window"`
		From     agent.AgentLimitLevel `json:"from"`
		ResetsAt *time.Time            `json:"resetsAt,omitempty"`
	}
	ackPayload struct {
		Account  string                `json:"account"`
		Harness  string                `json:"harness,omitempty"`
		Window   string                `json:"window"`
		Level    agent.AgentLimitLevel `json:"level"`
		ResetsAt *time.Time            `json:"resetsAt,omitempty"`
		Action   string                `json:"action"`
	}
)

const (
	ackActionAdd  = "acknowledged"
	ackActionUndo = "undone"
)

// eventID gives limits:<account>:<window>:<resetsAt Unix s or ->:<tail>.
func eventID(account, window string, resetsAt *time.Time, tail string) string {
	at := "-"
	if resetsAt != nil {
		at = strconv.FormatInt(resetsAt.Unix(), 10)
	}
	return "limits:" + account + ":" + window + ":" + at + ":" + tail
}

// ShortAccount gives … and the last 4 characters of the id, or scope/agent/KEY for an account with only secret origins.
func ShortAccount(a agent.AgentAccount) string {
	var secret *agent.AgentAccountOrigin
	for i, o := range a.Origins {
		if o.Kind != agent.OriginSecret {
			secret = nil
			break
		}
		if secret == nil {
			secret = &a.Origins[i]
		}
	}
	if secret != nil {
		return secret.Scope + "/" + secret.Agent + "/" + secret.Key
	}
	id := []rune(a.ID)
	if len(id) > 4 {
		id = id[len(id)-4:]
	}
	return "…" + string(id)
}

// summary gives the text of a limits.* row. It holds no email, no token and no vendor account id.
// level is the new level, or the level before the reset for limits.reset.
func summary(kind string, a agent.AgentAccount, w agent.AgentLimitWindow, level agent.AgentLimitLevel) string {
	name := Title(a.Harness)
	if kind != agent.KindLimitsAcknowledged && a.Plan != "" {
		name += " " + Title(a.Plan)
	}
	name += " " + ShortAccount(a)
	refused := a.Limits != nil && a.Limits.Rejected
	switch kind {
	case agent.KindLimitsReset:
		return fmt.Sprintf("%s: %s window reset (was %s)", name, WindowName(w), Title(string(level)))
	case agent.KindLimitsAcknowledged:
		return fmt.Sprintf("%s acknowledged: %s, %s window", Title(string(level)), name, WindowName(w))
	}
	if w.Key == rejectedRef {
		return fmt.Sprintf("%s: the vendor refused a call (%s)", name, Title(string(level)))
	}
	s := fmt.Sprintf("%s: %s window at %d%% (%s)", name, WindowName(w), int(w.UsedPercent), Title(string(level)))
	if kind == agent.KindLimitsReached && refused {
		s += ", the vendor refused a call"
	}
	return s
}

// undoSummary gives the text of a limits.acknowledged row for an undo.
func undoSummary(a agent.AgentAccount, k agent.AgentAccountAck) string {
	return fmt.Sprintf("%s acknowledge removed: %s, %s window", Title(string(k.Level)),
		strings.TrimSpace(Title(a.Harness)+" "+ShortAccount(a)), WindowName(RefWindow(k.Window)))
}

// WindowName gives "5 h" for five_hour, else the key with spaces, and " (scope)" for a scoped window.
func WindowName(w agent.AgentLimitWindow) string {
	name := map[string]string{"five_hour": "5 h"}[w.Key]
	if name == "" {
		name = strings.ReplaceAll(w.Key, "_", " ")
	}
	if w.Scope != "" {
		name += " (" + w.Scope + ")"
	}
	return name
}

// refWindow gives the key and the scope of a window ref (key or key/scope).
func RefWindow(ref string) agent.AgentLimitWindow {
	key, scope, _ := strings.Cut(ref, "/")
	return agent.AgentLimitWindow{Key: key, Scope: scope}
}

// Title gives s with a capital first letter.
func Title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// systemRow gives a row of the actor agent-limits. AddFor sets the home machine.
func systemRow(id, kind, text string, p any, now time.Time) event.Draft {
	return event.Draft{
		ID: id, At: now.UTC(), Kind: kind, ActorType: event.ActorSystem, Actor: rowActor, Via: rowVia,
		Summary: text, Payload: payload(p),
	}
}

func payload(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
