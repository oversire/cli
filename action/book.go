// Package action keeps the table of actions of the daemon. One entry is one operation. Commands, clicks on each
// Mac and old versions all come to this table (OVERSIRE-1252).
package action

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/oversire/cli/appcall"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type Kind = wire.ActionKind

const (
	Read     = wire.ActionRead
	Change   = wire.ActionChange
	Outward  = wire.ActionOutward // other people see the change
	Settings = wire.ActionSettings
)

type (
	Arg     = wire.ActionArg
	ArgType = wire.ActionArgType
)

const (
	String  = wire.ArgString
	Int     = wire.ArgInt
	Bool    = wire.ArgBool
	Strings = wire.ArgStrings
	Object  = wire.ArgObject
	Objects = wire.ArgObjects
)

// Spec is one action of the table.
type Spec struct {
	ID    string // item.setStatus
	Title string
	Help  string // for an agent and a person: what it does and its limits
	Kind  Kind
	// Command is the command words, for example "item status". Empty only with AppOnly.
	Command   string
	Args      []Arg
	HumanOnly bool   // refuses each agent, at each door
	HostOnly  bool   // only from the home machine
	AppOnly   string // the reason why only a page runs it
	Run       func(ctx context.Context, c Call) (Answer, error)
}

// Door is the way of a call.
type Door string

const (
	DoorCLI Door = "cli" // the route, app calls and MCP
	DoorApp Door = "app" // the clicks of a client app
)

type Call struct {
	Who  server.Who
	Door Door
	Args json.RawMessage
}

// AtHome refuses a click on a client Mac. home is the home machine.
func (c Call) AtHome(home string) error {
	if c.Door == DoorApp && c.Who.Machine != home {
		return NotAllowed("This Mac is a client. Run it on the home Mac %s.", home)
	}
	return nil
}

// Decode reads the args into v. Args that do not decode give notAllowed.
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

// Set changes a field of a record when a call gives a value.
func Set[T any](field, given *T) {
	if given != nil {
		*field = *given
	}
}

// Refuse makes an error of one of the kinds a call that did not run. Each other error stays.
func Refuse(err error, kinds ...error) error {
	if slices.ContainsFunc(kinds, func(k error) bool { return errors.Is(err, k) }) {
		return notAllowed(err.Error())
	}
	return err
}

var (
	ErrUnknown = errors.New("no such action")
	ErrNotHome = errors.New("This machine is not home.")
)

// Owner tells who has the state of the automatic work (lease.Keeper).
type Owner interface {
	Owns() bool
	AppHolds() bool
	// Wait ends when the daemon owns or an app holds the lease.
	Wait(ctx context.Context) error
}

type Options struct {
	Keeper Owner              // nil: the daemon always owns
	Home   appcall.HomeCaller // nil: this machine is home
	// AppHere tells if the app of this Mac is connected.
	AppHere func() bool
	// NoHome is why this machine runs no action as home (Windows). Empty: it can.
	NoHome  string
	Machine string
	Version string // the version of the daemon, for MCP
	Log     *slog.Logger
}

type Book struct {
	o     Options
	specs map[string]Spec
}

func NewBook(o Options) *Book {
	o.Log = cmp.Or(o.Log, slog.Default())
	return &Book{o: o, specs: map[string]Spec{}}
}

// Add puts entries in the table. A bad entry is a panic, so the daemon does not start with it.
func (b *Book) Add(specs ...Spec) {
	for _, s := range specs {
		_, double := b.specs[s.ID]
		switch {
		case double:
			panic("action: two entries " + s.ID)
		case s.ID == "" || s.Title == "" || s.Help == "" || s.Kind == "" || s.Run == nil:
			panic("action: " + s.ID + " needs an id, a title, a help, a kind and a method")
		case s.Command == "" && s.AppOnly == "":
			panic("action: " + s.ID + " needs a command")
		}
		checkArgs(s, s.Args)
		b.specs[s.ID] = s
	}
}

func checkArgs(s Spec, args []Arg) {
	names := map[string]bool{}
	for _, a := range args {
		switch {
		case a.Help == "" || names[a.Name]:
			panic("action: " + s.ID + ": the arg " + a.Name + " needs a help and one name")
		case a.Fields != nil && a.Type != Object && a.Type != Objects:
			panic("action: " + s.ID + ": the arg " + a.Name + " has fields and is no object")
		case a.Secret && !s.HumanOnly:
			panic("action: " + s.ID + ": the secret arg " + a.Name + " needs HumanOnly")
		}
		names[a.Name] = true
		checkArgs(s, a.Fields)
	}
}

// Specs gives the entries sorted by id.
func (b *Book) Specs() []Spec {
	out := make([]Spec, 0, len(b.specs))
	for _, id := range slices.Sorted(maps.Keys(b.specs)) {
		out = append(out, b.specs[id])
	}
	return out
}

// Run runs one action for a Go caller, with no access check.
func (b *Book) Run(ctx context.Context, id string, c Call) (Answer, error) {
	s, ok := b.specs[id]
	if !ok {
		return Answer{}, ErrUnknown
	}
	return s.Run(ctx, c)
}

// Invoke runs the action id for who from Go code, with args as its arguments, and reads its data into out.
func (b *Book) Invoke(ctx context.Context, who server.Who, id string, args map[string]any, out any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	a, err := b.Run(ctx, id, Call{Who: who, Door: DoorCLI, Args: raw})
	if err != nil {
		return err
	}
	if raw, err = json.Marshal(a.Data); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Take answers an app call (appcall.LocalCaller).
func (b *Book) Take(ctx context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
	call := Call{Who: server.Who{Type: wire.ActorHuman, Via: "cli", Machine: b.o.Machine}, Door: DoorCLI, Args: c.Args}
	if c.Client != nil {
		call.Who.Via, call.Who.Machine = "cli@"+c.Client.Machine, c.Client.Machine
	}
	if c.Agent != "" {
		call.Who.Type, call.Who.Name = wire.ActorAgent, c.Agent
	}
	return b.take(ctx, c, call, c.Client != nil)
}

// TakeMember answers a member call (membercall.Relay.Local).
func (b *Book) TakeMember(ctx context.Context, c wire.MemberCall) (wire.AppCallResult, bool, error) {
	call := Call{Who: server.Who{Type: wire.ActorHuman, Via: "app@" + c.From.Machine, Machine: c.From.Machine}, Door: DoorApp, Args: c.Args}
	if c.CLI != nil {
		call.Door = DoorCLI
		call.Who.Via = "cli@" + c.From.Machine
		if c.From.Machine == b.o.Machine {
			call.Who.Via = "cli"
		}
		if c.CLI.Agent != "" {
			call.Who.Type, call.Who.Name = wire.ActorAgent, c.CLI.Agent
		}
	}
	return b.take(ctx, wire.AppCall{ID: c.ID, Action: c.Action, Args: c.Args}, call, true)
}

// take runs a call that came for an app. handled false: the call goes to the app. A call with a client does not go
// on to home.
func (b *Book) take(ctx context.Context, c wire.AppCall, call Call, client bool) (wire.AppCallResult, bool, error) {
	home := b.awayFrom()
	// No app can run a call here, so the call does not go to one.
	if home == "" && b.o.NoHome != "" {
		return result(c.ID, Answer{}, NotAllowed("%s", b.o.NoHome)), true, nil
	}
	s, ok := b.specs[c.Action]
	if !ok {
		return wire.AppCallResult{}, false, nil
	}
	if home != "" {
		// The args can hold a secret, so they do not leave this machine.
		if s.HostOnly && call.Door == DoorCLI {
			return result(c.ID, Answer{}, hostOnly(s, home)), true, nil
		}
		if client {
			return wire.AppCallResult{}, true, ErrNotHome
		}
		res, err := b.o.Home.Do(ctx, c)
		return res, true, err
	}
	if k := b.o.Keeper; k != nil && !k.Owns() {
		if k.AppHolds() || !b.o.AppHere() {
			return wire.AppCallResult{}, false, nil
		}
		// A new app is connected and did not give its state yet.
		wait, cancel := context.WithTimeout(ctx, appcall.Wait)
		defer cancel()
		if err := k.Wait(wait); errors.Is(err, context.DeadlineExceeded) {
			return result(c.ID, Answer{}, fmt.Errorf("OverSire on %s did not give its state to the daemon yet. Try again in a minute.", b.o.Machine)), true, nil
		} else if err != nil {
			return wire.AppCallResult{}, true, err
		}
		if !k.Owns() {
			return wire.AppCallResult{}, false, nil
		}
	}
	res, err := b.answer(ctx, c.ID, s, call)
	return res, true, err
}

// awayFrom gives the home machine when it is not this machine, else "".
func (b *Book) awayFrom() string {
	if b.o.Home == nil {
		return ""
	}
	if home, _ := b.o.Home.Home(); home != b.o.Machine {
		return home
	}
	return ""
}

func hostOnly(s Spec, home string) error {
	return NotAllowed("%s runs only from a CLI on %s.", s.ID, home)
}

// answer checks the access and runs the method, at most appcall.Wait. The end of the context is an error of the
// call, not an answer. The log never holds the args.
func (b *Book) answer(ctx context.Context, id string, s Spec, c Call) (wire.AppCallResult, error) {
	ctx, cancel := context.WithTimeout(ctx, appcall.Wait)
	defer cancel()
	var a Answer
	var err error
	switch {
	case s.AppOnly != "" && c.Door == DoorCLI:
		err = NotAllowed("The app does not run %s from the CLI.", s.ID)
	case s.HumanOnly && c.Who.Type == wire.ActorAgent:
		err = NotAllowed("An agent cannot run %s. Ask the user to run it.", s.ID)
	case s.HostOnly && c.Door == DoorCLI && c.Who.Machine != b.o.Machine:
		err = hostOnly(s, b.o.Machine)
	default:
		a, err = s.Run(ctx, c)
	}
	if err != nil && ctx.Err() != nil {
		b.o.Log.Warn("action: no result", "id", s.ID, "door", c.Door, "actor", c.Who.Type, "err", ctx.Err())
		return wire.AppCallResult{}, ctx.Err()
	}
	res := result(id, a, err)
	b.o.Log.Info("action", "id", s.ID, "door", c.Door, "actor", c.Who.Type, "name", c.Who.Name, "via", c.Who.Via, "status", res.Status)
	return res, nil
}

func result(id string, a Answer, err error) wire.AppCallResult {
	res := wire.AppCallResult{ID: id, Status: wire.AppCallOK, Summary: a.Summary}
	if a.Data != nil {
		var bad error
		res.Data, bad = json.Marshal(a.Data)
		err = cmp.Or(err, bad)
	}
	if err != nil {
		res.Status, res.Summary = wire.AppCallFailed, err.Error()
		if Refused(err) {
			res.Status = wire.AppCallNotAllowed
		}
	}
	return res
}

// info is the entry as the list, the help and MCP show it.
func (s Spec) info() wire.ActionInfo {
	return wire.ActionInfo{ID: s.ID, Title: s.Title, Help: s.Help, Kind: s.Kind, Command: s.Command,
		Args: append([]Arg{}, s.Args...), HumanOnly: s.HumanOnly, HomeOnly: s.HostOnly, AppOnly: s.AppOnly}
}

// Routes gives the route of one action, the list of the table and MCP.
func (b *Book) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/actions/{id}", Access: server.Member, Handle: server.LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions/{id}", Access: server.Member, Handle: server.LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions", Access: server.Member, Handle: b.serveList},
		{Pattern: "POST /v1/mcp", Access: server.Member, Handle: server.LocalOrForwarded((&mcp{book: b}).serve)},
	}
}

// serveRun answers 404 for an unknown id and while the daemon does not own the actions. The CLI then sends an app call.
// A GET has the args in the query, and runs only a read: a browser with no full access reads with it.
func (b *Book) serveRun(w http.ResponseWriter, r *http.Request) {
	s, ok := b.specs[r.PathValue("id")]
	if !ok || b.o.Keeper != nil && !b.o.Keeper.Owns() {
		server.WriteError(w, http.StatusNotFound, ErrUnknown.Error())
		return
	}
	var in wire.ActionRequest
	var err error
	switch {
	case r.Method == http.MethodPost:
		err = server.ReadJSON(r, appcall.MaxCallBody, &in)
	case s.Kind != Read:
		w.Header().Set("Allow", http.MethodPost)
		server.WriteError(w, http.StatusMethodNotAllowed, "Only a read runs with GET.")
		return
	default:
		if args := r.URL.Query().Get("args"); args != "" {
			if in.Args = json.RawMessage(args); !json.Valid(in.Args) {
				server.WriteError(w, http.StatusBadRequest, "args: bad json")
				return
			}
		}
	}
	switch {
	case errors.Is(err, server.ErrTooLarge):
		server.WriteError(w, http.StatusRequestEntityTooLarge, "The call is too large.")
		return
	case err != nil:
		server.WriteError(w, http.StatusBadRequest, "bad json")
		return
	}
	c := Call{Who: server.WhoCalls(r, b.o.Machine), Door: DoorCLI, Args: in.Args}
	if in.Agent != "" {
		c.Who.Type, c.Who.Name = wire.ActorAgent, in.Agent
	}
	res, err := b.answer(r.Context(), "a-"+wire.RandomHex(8), s, c)
	if err != nil {
		a := appcall.Action{Name: s.ID, Args: in.Args, Read: s.Kind == Read}
		server.WriteError(w, http.StatusGatewayTimeout, a.TimeoutMessage("The daemon"))
		return
	}
	server.WriteJSON(w, http.StatusOK, res)
}

// serveList answers also while the daemon does not own: the table has no secret and no data of the user.
func (b *Book) serveList(w http.ResponseWriter, _ *http.Request) {
	page := wire.ActionsPage{Actions: []wire.ActionInfo{}}
	for _, s := range b.Specs() {
		page.Actions = append(page.Actions, s.info())
	}
	server.WriteJSON(w, http.StatusOK, page)
}
