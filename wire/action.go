package wire

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/server"
)

type (
	ActionKind    = server.ActionKind
	ActionArgType = server.ActionArgType
	ActionArg     = server.ActionArg
)

const (
	ActionRead     = server.ActionRead
	ActionChange   = server.ActionChange
	ActionOutward  = server.ActionOutward
	ActionSettings = server.ActionSettings
)

const (
	ArgString  = server.ArgString
	ArgInt     = server.ArgInt
	ArgBool    = server.ArgBool
	ArgStrings = server.ArgStrings
	ArgObject  = server.ArgObject
	ArgObjects = server.ArgObjects
)

// ActionInfo is one entry of GET /v1/actions.
type ActionInfo struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Help      string      `json:"help"`
	Kind      ActionKind  `json:"kind"`
	Command   string      `json:"command,omitempty"`
	Args      []ActionArg `json:"args"`
	HumanOnly bool        `json:"humanOnly,omitempty"`
	HomeOnly  bool        `json:"homeOnly,omitempty"`
	AppOnly   string      `json:"appOnly,omitempty"`
}

// Text gives the text of one operation for an LLM: the help and MCP show it.
func (a ActionInfo) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s", a.ID, a.Kind)
	if a.Command != "" {
		b.WriteString("  oversire " + a.Command)
	}
	b.WriteString("\n  " + a.Help)
	argText(&b, a.Args, "  ")
	if a.HumanOnly {
		b.WriteString("\n  Only a person runs it.")
	}
	if a.HomeOnly {
		b.WriteString("\n  Runs only on the home machine.")
	}
	return b.String()
}

// argText writes one line for each arg, in columns. The fields of an object follow with more indent.
func argText(b *strings.Builder, args []ActionArg, indent string) {
	types := make([]string, len(args))
	names, width := 0, 0
	for i, a := range args {
		types[i] = string(a.Type)
		if a.Required {
			types[i] += ", required"
		}
		names, width = max(names, len(a.Name)), max(width, len(types[i]))
	}
	for i, a := range args {
		fmt.Fprintf(b, "\n%s%-*s  %-*s  %s", indent, names, a.Name, width, types[i], a.Help)
		if len(a.Enum) > 0 {
			b.WriteString(" One of: " + strings.Join(a.Enum, ", ") + ".")
		}
		argText(b, a.Fields, indent+"  ")
	}
}

type ActionsPage struct {
	Actions []ActionInfo `json:"actions"`
}

// ActionRequest is the body of POST /v1/actions/{id}. Agent is empty when a human ran the command.
type ActionRequest struct {
	Args  json.RawMessage `json:"args"`
	Agent string          `json:"agent,omitempty"`
	// Command is the command words without the args, for example "item create".
	Command string `json:"command,omitempty"`
}
