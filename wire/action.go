package wire

import "encoding/json"

// ActionKind tells what an action does (app-call.json).
type ActionKind string

const (
	ActionRead     ActionKind = "read"
	ActionChange   ActionKind = "change"
	ActionOutward  ActionKind = "outward" // other people see the change
	ActionSettings ActionKind = "settings"
)

type ActionArgType string

const (
	ArgString  ActionArgType = "string"
	ArgInt     ActionArgType = "int"
	ArgBool    ActionArgType = "bool"
	ArgStrings ActionArgType = "strings"
	ArgObject  ActionArgType = "object"
	ArgObjects ActionArgType = "objects"
)

// ActionArg is one argument of an action. Fields lists the fields of an object or of each entry of objects.
type ActionArg struct {
	Name     string        `json:"name"`
	Type     ActionArgType `json:"type"`
	Help     string        `json:"help"`
	Required bool          `json:"required,omitempty"`
	Enum     []string      `json:"enum,omitempty"`
	Fields   []ActionArg   `json:"fields,omitempty"`
	Secret   bool          `json:"secret,omitempty"`
}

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

type ActionsPage struct {
	Actions []ActionInfo `json:"actions"`
}

// ActionRequest is the body of POST /v1/actions/{id}. Agent and Command are as in AppCall.
type ActionRequest struct {
	Args    json.RawMessage `json:"args"`
	Agent   string          `json:"agent,omitempty"`
	Command string          `json:"command,omitempty"`
}
