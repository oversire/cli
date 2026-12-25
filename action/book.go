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
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/provider"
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
	AppOnly   string // the reason why it has no command: only Go code runs it
	Run       func(ctx context.Context, c Call) (Answer, error)
}

type Call struct {
	Who  server.Who
	Args json.RawMessage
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
	// Hint tells why the daemon does not own, and what to do.
	Hint() string
}

type Options struct {
	Keeper Owner    // nil: the daemon always owns
	Home   *Forward // nil: this machine is home
	// NoHome is why this machine runs no action as home (Windows). Empty: it can.
	NoHome  string
	Machine string
	Version string // the version of the daemon, for MCP
	Log     *slog.Logger
	// Human names a person on the rows of the ticket store.
	Human string
}

// WithCaller puts the caller into ctx: it is the actor of the rows of the ticket store, and an agent is the author
// of its writes. human names a person.
func WithCaller(ctx context.Context, who server.Who, human string) context.Context {
	name, agent := who.Name, ""
	switch who.Type {
	case wire.ActorHuman:
		name = cmp.Or(name, human)
	case wire.ActorAgent:
		agent = cmp.Or(name, "agent")
		name = agent
	}
	ctx = provider.WithAgent(ctx, agent)
	return event.WithActor(ctx, event.Actor{Type: string(cmp.Or(who.Type, wire.ActorSystem)), Name: cmp.Or(name, "oversire"),
		Via: cmp.Or(who.Via, "daemon"), Machine: who.Machine})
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

// Run runs one action for a Go caller, with no access check. It has a log line of its own.
func (b *Book) Run(ctx context.Context, id string, c Call) (a Answer, err error) {
	s, ok := b.specs[id]
	if !ok {
		return Answer{}, ErrUnknown
	}
	ctx, line := obs.Unit(obs.WithLogger(ctx, b.o.Log), "op", s.ID)
	line.Add(slog.String("actor", string(c.Who.Type)), slog.String("via", c.Who.Via))
	if s.Kind == Read {
		line.Read()
	}
	defer func() { line.End(err) }()
	return s.Run(WithCaller(ctx, c.Who, b.o.Human), c)
}

// Invoke runs the action id for who from Go code, with args as its arguments, and reads its data into out.
func (b *Book) Invoke(ctx context.Context, who server.Who, id string, args map[string]any, out any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	a, err := b.Run(ctx, id, Call{Who: who, Args: raw})
	if err != nil {
		return err
	}
	if raw, err = json.Marshal(a.Data); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Command runs an action for who from Go code, as a command does.
func (b *Book) Command(ctx context.Context, who server.Who, id string, in wire.ActionRequest) (wire.AppCallResult, error) {
	s, ok := b.specs[id]
	if !ok {
		return wire.AppCallResult{}, ErrUnknown
	}
	return b.command(ctx, s, who, true, in, nil)
}

// command runs the call of a command: here on home, else on home by the forward. hop is false for a call that came
// from another machine. line is the log line of the request that is the call; nil: the call has a line of its own. An
// error is a CallError or the end of the context.
func (b *Book) command(ctx context.Context, s Spec, who server.Who, hop bool, in wire.ActionRequest, line *obs.Work) (wire.AppCallResult, error) {
	var none wire.AppCallResult
	id := "a-" + wire.RandomHex(8)
	away := b.away()
	switch {
	case away == "" && b.o.NoHome != "":
		return result(id, Answer{}, NotAllowed("%s", b.o.NoHome)), nil
	case away == "":
	// The args can hold a secret, so they do not leave this machine.
	case s.HostOnly:
		return none, &CallError{http.StatusConflict, hostOnly(s, away).Error()}
	case !hop:
		return none, &CallError{http.StatusConflict, ErrNotHome.Error()}
	default:
		res, err := b.o.Home.Do(ctx, s.ID, in)
		if errors.Is(err, errNoAnswer) {
			err = &CallError{http.StatusGatewayTimeout, s.timeoutText(away+" (home)", in.Args)}
		}
		return res, err
	}
	if err := b.owned(); err != nil {
		return none, err
	}
	if in.Agent != "" {
		who.Type, who.Name = wire.ActorAgent, in.Agent
	}
	return b.answer(ctx, id, s, Call{Who: who, Args: in.Args}, line)
}

// away gives the home machine when it is not this machine, else "".
func (b *Book) away() string {
	if b.o.Home == nil {
		return ""
	}
	if _, name, isHome, _ := b.o.Home.Home(); !isHome {
		return name
	}
	return ""
}

// owned gives nil when the daemon has the state of the automatic work. It runs no action without it.
func (b *Book) owned() error {
	if k := b.o.Keeper; k != nil && !k.Owns() {
		return &CallError{http.StatusServiceUnavailable, k.Hint()}
	}
	return nil
}

func hostOnly(s Spec, home string) error {
	return NotAllowed("%s runs only from a CLI on %s.", s.ID, home)
}

// answer checks the access and runs the method, at most Wait. The end of the context is an error of the
// call, not an answer. The log never holds the args.
func (b *Book) answer(ctx context.Context, id string, s Spec, c Call, line *obs.Work) (wire.AppCallResult, error) {
	own := line == nil
	if own {
		ctx, line = obs.Unit(obs.WithLogger(ctx, b.o.Log), "op", s.ID)
	} else {
		line.Rename("op", s.ID)
	}
	line.Add(slog.String("actor", string(c.Who.Type)), slog.String("via", c.Who.Via))
	ctx, cancel := context.WithTimeout(ctx, Wait)
	defer cancel()
	var a Answer
	var err error
	switch {
	case s.AppOnly != "":
		err = NotAllowed("%s does not run from the CLI (%s).", s.ID, s.AppOnly)
	case s.HumanOnly && c.Who.Type == wire.ActorAgent:
		err = NotAllowed("An agent cannot run %s. Ask the user to run it.", s.ID)
	case s.HostOnly && c.Who.Machine != b.o.Machine:
		err = hostOnly(s, b.o.Machine)
	default:
		a, err = s.Run(WithCaller(ctx, c.Who, b.o.Human), c)
	}
	if err != nil && ctx.Err() != nil {
		line.Level(slog.LevelWarn)
		line.Add(slog.String("status", "noResult"))
		if own {
			line.End(ctx.Err())
		}
		return wire.AppCallResult{}, ctx.Err()
	}
	res := result(id, a, err)
	line.Add(slog.String("status", string(res.Status)))
	if s.Kind == Read && res.Status == wire.AppCallOK {
		server.MarkRead(ctx)
	}
	if own {
		line.End(err)
	}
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

// Routes gives the route of one action, the list of the table, MCP, and the answers to an older oversire and app.
func (b *Book) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/actions/{id}", Access: server.Member, Handle: server.LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions/{id}", Access: server.Member, Handle: server.LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions", Access: server.Member, Handle: b.serveList},
		{Pattern: "POST /v1/mcp", Access: server.Member, Handle: server.LocalOrForwarded((&mcp{book: b}).serve)},
		{Pattern: "POST /v1/member-calls", Access: server.Member, Handle: serveOldApp},
		{Pattern: "POST /v1/app-calls", Access: server.Member, Handle: serveOld},
		{Pattern: "PUT /v1/app/settings", Access: server.LoopbackOnly, Handle: serveOld},
	}
}

// serveOld answers the routes that an older oversire calls. It shows the text and stops.
func serveOld(w http.ResponseWriter, _ *http.Request) {
	server.WriteError(w, http.StatusServiceUnavailable, "This oversire is older than the daemon. Run: oversire update")
}

// serveOldApp answers the clicks of an older OverSire app.
func serveOldApp(w http.ResponseWriter, _ *http.Request) {
	server.WriteError(w, http.StatusServiceUnavailable, "Update OverSire on this Mac.")
}

// serveRun runs one action. A GET has the args in the query, and runs only a read: a browser with no full access
// reads with it.
func (b *Book) serveRun(w http.ResponseWriter, r *http.Request) {
	s, ok := b.specs[r.PathValue("id")]
	if !ok {
		server.WriteError(w, http.StatusNotFound, ErrUnknown.Error())
		return
	}
	var in wire.ActionRequest
	var err error
	switch {
	case r.Method == http.MethodPost:
		err = server.ReadJSON(r, MaxCallBody, &in)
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
	res, err := b.command(r.Context(), s, server.WhoCalls(r, b.o.Machine), mayHop(r), in, obs.Current(r.Context()))
	var refused *CallError
	switch {
	case errors.As(err, &refused):
		server.WriteError(w, refused.Status, refused.Text)
	case errors.Is(err, context.DeadlineExceeded):
		server.WriteError(w, http.StatusGatewayTimeout, s.timeoutText("The daemon", in.Args))
	case err != nil:
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

// mayHop is false for the call of a paired CLI and of a member: it does not go on to home.
func mayHop(r *http.Request) bool {
	c, _ := server.CallerFrom(r.Context())
	return !c.IsCLI() && server.ForwardedVia(r) == ""
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var shellQuoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")

// timeoutText is the text of a call with no answer in time. who is the subject of the sentence. A change can be made
// after the timeout, so the text tells the caller to check first.
func (s Spec) timeoutText(who string, args json.RawMessage) string {
	if s.Kind == Read {
		return who + " did not answer in time. Try again."
	}
	if s.ID == "item.batch" {
		return who + " did not answer in time. Send the same batch again: it makes no change two times."
	}
	return who + " did not answer in time. The change can be made already. " +
		"Check it before you try again, for example with: " + s.checkHint(args) + "."
}

// checkHint is a command that shows if the change of the call is there.
func (s Spec) checkHint(raw json.RawMessage) string {
	var args struct {
		Project string `json:"project"`
		Title   string `json:"title"`
		Key     string `json:"key"`
	}
	_ = json.Unmarshal(raw, &args)
	project := ""
	if safeWord.MatchString(args.Project) {
		project = " --project " + args.Project
	}
	switch {
	case s.ID == "item.create":
		title := strings.Join(strings.Fields(args.Title), " ")
		if title == "" {
			return "oversire item list" + project
		}
		return "oversire item list" + project + ` --text "` + shellQuoter.Replace(title) + `"`
	case s.ID == "vendor.run":
		return "a read command of the vendor CLI, with oversire vendor run"
	case s.ID == "vendor.install" || s.ID == "vendor.remove":
		return "oversire vendor ls"
	case s.ID == "vendorAccount.add" || s.ID == "vendorAccount.remove":
		return "oversire vendor account ls"
	case s.ID == "epic.create":
		return "oversire epic list" + project
	case safeWord.MatchString(args.Key):
		return "oversire item show " + args.Key
	}
	return "oversire item list"
}

// serveList answers also while the daemon does not own: the table has no secret and no data of the user.
func (b *Book) serveList(w http.ResponseWriter, _ *http.Request) {
	page := wire.ActionsPage{Actions: []wire.ActionInfo{}}
	for _, s := range b.Specs() {
		page.Actions = append(page.Actions, s.info())
	}
	server.WriteJSON(w, http.StatusOK, page)
}
