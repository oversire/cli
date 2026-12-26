package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oversire/cli/internal/core/event"
)

// The risk of an action. read: shows data. change: changes the work. outward: other people see it. settings:
// changes how OverSire works.
//
//contract:actions
//contract:app-call
//contract:doc app-call ActionKind read: changes nothing. change: changes data. outward: other people see the change. settings: changes a setting.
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

// One argument of an action. fields lists the fields of an object or of each entry of objects. Absent: the keys
// are free. secret: the value is a secret.
//
//contract:app-call
type ActionArg struct {
	Name     string        `json:"name" contract:"minLength=1"`
	Type     ActionArgType `json:"type"`
	Help     string        `json:"help" contract:"minLength=1"`
	Required bool          `json:"required,omitempty"`
	// The values of a string.
	Enum   []string    `json:"enum,omitempty"`
	Fields []ActionArg `json:"fields,omitempty"`
	Secret bool        `json:"secret,omitempty"`
}

// Action is one operation of the action table of the daemon.
type Action struct {
	ID    string // item.setStatus
	Title string
	Help  string // for an agent and a person: what it does and its limits
	Kind  ActionKind
	// Command is the command words, for example "item status". Empty only with AppOnly.
	Command   string
	Args      []ActionArg
	HumanOnly bool   // refuses each agent, at each door
	HostOnly  bool   // only from the home machine
	AppOnly   string // the reason why it has no command: only Go code runs it
	Run       func(ctx context.Context, c Call) (Answer, error)
}

// Call is one run of an action.
type Call struct {
	Who  event.Actor
	Args json.RawMessage
}

// Decode reads the args into v. Args that do not decode give the error of NotAllowed.
func (c Call) Decode(v any) error {
	if len(c.Args) > 0 && json.Unmarshal(c.Args, v) != nil {
		return NotAllowed("The args of the call are not valid.")
	}
	return nil
}

// Answer is the result of an action. Data also goes out with a failed call, for example a partial output.
type Answer struct {
	Summary string
	Data    any
}

type notAllowed string

func (e notAllowed) Error() string { return string(e) }

// NotAllowed gives the error of a call that did not run. Each other error of an action gives the status failed.
func NotAllowed(format string, a ...any) error { return notAllowed(fmt.Sprintf(format, a...)) }

// Refused tells if err is the error of a call that did not run.
func Refused(err error) bool {
	_, ok := errors.AsType[notAllowed](err)
	return ok
}
