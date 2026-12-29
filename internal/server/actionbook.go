package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/tracker/source"
)

var (
	errUnknownAction = errors.New("no such action")
	errActionNotHome = errors.New("This machine is not home.") //nolint:staticcheck // ST1005: a person reads the text
)

// Owner tells who has the state of the automatic work (fleet.Keeper).
type Owner interface {
	Owns() bool
	// Hint tells why the daemon does not own, and what to do.
	Hint() string
}

type ActionOptions struct {
	Keeper Owner          // nil: the daemon always owns
	Home   *ActionForward // nil: this machine is home
	// NoHome is why this machine runs no action as home (Windows). Empty: it can.
	NoHome  string
	Machine string
	Version string // the version of the daemon, for MCP
	Log     *slog.Logger
	// Human names a person on the rows of the ticket store.
	Human string
}

// ActionBook is the table of actions of the daemon. One entry is one operation. Commands, clicks on each Mac and old
// versions all come to this table (OVERSIRE-1252).
type ActionBook struct {
	o     ActionOptions
	specs map[string]Action
}

func NewActionBook(o ActionOptions) *ActionBook {
	o.Log = cmp.Or(o.Log, slog.Default())
	return &ActionBook{o: o, specs: map[string]Action{}}
}

// Add puts entries in the table. A bad entry is a panic, so the daemon does not start with it.
func (b *ActionBook) Add(specs ...Action) {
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

func checkArgs(s Action, args []ActionArg) {
	names := map[string]bool{}
	for _, a := range args {
		switch {
		case a.Help == "" || names[a.Name]:
			panic("action: " + s.ID + ": the arg " + a.Name + " needs a help and one name")
		case a.Fields != nil && a.Type != ArgObject && a.Type != ArgObjects:
			panic("action: " + s.ID + ": the arg " + a.Name + " has fields and is no object")
		case a.Secret && !s.HumanOnly:
			panic("action: " + s.ID + ": the secret arg " + a.Name + " needs HumanOnly")
		}
		names[a.Name] = true
		checkArgs(s, a.Fields)
	}
}

// Tools counts the MCP tools.
func (b *ActionBook) Tools() int { return len((&mcp{book: b}).families()) }

// Specs gives the entries sorted by id.
func (b *ActionBook) Specs() []Action {
	out := make([]Action, 0, len(b.specs))
	for _, id := range slices.Sorted(maps.Keys(b.specs)) {
		out = append(out, b.specs[id])
	}
	return out
}

// Run runs one action for a Go caller, with no access check. It has a log line of its own.
func (b *ActionBook) Run(ctx context.Context, id string, c Call) (a Answer, err error) {
	s, ok := b.specs[id]
	if !ok {
		return Answer{}, errUnknownAction
	}
	ctx, line := obs.Unit(obs.WithLogger(ctx, b.o.Log), "op", s.ID)
	line.Add(slog.String("actor", string(c.Who.Type)), slog.String("via", c.Who.Via))
	if s.Kind == ActionRead {
		line.Read()
	}
	defer func() { line.End(err) }()
	return s.Run(source.WithCaller(ctx, c.Who, b.o.Human), c)
}

// Invoke runs the action id for who from Go code, with args as its arguments, and reads its data into out.
func (b *ActionBook) Invoke(ctx context.Context, who event.Actor, id string, args map[string]any, out any) error {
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
func (b *ActionBook) Command(ctx context.Context, who event.Actor, id string, in app.ActionRequest) (app.AppCallResult, error) {
	s, ok := b.specs[id]
	if !ok {
		return app.AppCallResult{}, errUnknownAction
	}
	return b.command(ctx, s, who, true, in, nil)
}

// command runs the call of a command: here on home, else on home by the forward. hop is false for a call that came
// from another machine. line is the log line of the request that is the call; nil: the call has a line of its own. An
// error is a CallError or the end of the context.
func (b *ActionBook) command(ctx context.Context, s Action, who event.Actor, hop bool, in app.ActionRequest, line *obs.Work) (app.AppCallResult, error) {
	var none app.AppCallResult
	id := "a-" + app.RandomHex(8)
	away := b.away()
	switch {
	case away == "" && b.o.NoHome != "":
		return result(id, Answer{}, NotAllowed("%s", b.o.NoHome)), nil
	case away == "":
	// The args can hold a secret, so they do not leave this machine.
	case s.HostOnly:
		return none, &CallError{http.StatusConflict, hostOnly(s, away).Error()}
	case !hop:
		return none, &CallError{http.StatusConflict, errActionNotHome.Error()}
	default:
		res, err := b.o.Home.Do(ctx, s.ID, in)
		if errors.Is(err, errNoAnswer) {
			err = &CallError{http.StatusGatewayTimeout, timeoutText(s, away+" (home)", in.Args)}
		}
		return res, err
	}
	if err := b.owned(); err != nil {
		return none, err
	}
	if in.Agent != "" {
		who.Type, who.Name = event.ActorAgent, in.Agent
	}
	return b.answer(ctx, id, s, Call{Who: who, Args: in.Args}, line)
}

// away gives the home machine when it is not this machine, else "".
func (b *ActionBook) away() string {
	if b.o.Home == nil {
		return ""
	}
	if _, name, isHome, _ := b.o.Home.Home(); !isHome {
		return name
	}
	return ""
}

// owned gives nil when the daemon has the state of the automatic work. It runs no action without it.
func (b *ActionBook) owned() error {
	if k := b.o.Keeper; k != nil && !k.Owns() {
		return &CallError{http.StatusServiceUnavailable, k.Hint()}
	}
	return nil
}

func hostOnly(s Action, home string) error {
	return NotAllowed("%s runs only from a CLI on %s.", s.ID, home)
}

// answer checks the access and runs the method, at most Wait. The end of the context is an error of the
// call, not an answer. The log never holds the args.
func (b *ActionBook) answer(ctx context.Context, id string, s Action, c Call, line *obs.Work) (app.AppCallResult, error) {
	own := line == nil
	if own {
		ctx, line = obs.Unit(obs.WithLogger(ctx, b.o.Log), "op", s.ID)
	} else {
		line.Rename("op", s.ID)
	}
	line.Add(slog.String("actor", string(c.Who.Type)), slog.String("via", c.Who.Via))
	ctx, cancel := context.WithTimeout(ctx, actionWait)
	defer cancel()
	var a Answer
	var err error
	switch {
	case s.AppOnly != "":
		err = NotAllowed("%s does not run from the CLI (%s).", s.ID, s.AppOnly)
	case s.HumanOnly && c.Who.Type == event.ActorAgent:
		err = NotAllowed("An agent cannot run %s. Ask the user to run it.", s.ID)
	case s.HostOnly && c.Who.Machine != b.o.Machine:
		err = hostOnly(s, b.o.Machine)
	default:
		a, err = s.Run(source.WithCaller(ctx, c.Who, b.o.Human), c)
	}
	if err != nil && ctx.Err() != nil {
		line.Level(slog.LevelWarn)
		line.Add(slog.String("status", "noResult"))
		if own {
			line.End(ctx.Err())
		}
		return app.AppCallResult{}, ctx.Err()
	}
	res := result(id, a, err)
	line.Add(slog.String("status", string(res.Status)))
	if s.Kind == ActionRead && res.Status == app.AppCallOK {
		obs.Current(ctx).Read()
	}
	if own {
		line.End(err)
	}
	return res, nil
}

func result(id string, a Answer, err error) app.AppCallResult {
	res := app.AppCallResult{ID: id, Status: app.AppCallOK, Summary: a.Summary}
	if a.Data != nil {
		var bad error
		res.Data, bad = json.Marshal(a.Data)
		err = cmp.Or(err, bad)
	}
	if err != nil {
		res.Status, res.Summary = app.AppCallFailed, err.Error()
		if Refused(err) {
			res.Status = app.AppCallNotAllowed
		}
	}
	return res
}

// info is the entry as the list, the help and MCP show it.
func info(s Action) app.ActionInfo {
	return app.ActionInfo{ID: s.ID, Title: s.Title, Help: s.Help, Kind: s.Kind, Command: s.Command,
		Args: append([]ActionArg{}, s.Args...), HumanOnly: s.HumanOnly, HomeOnly: s.HostOnly, AppOnly: s.AppOnly}
}

// Routes gives the route of one action, the list of the table, MCP, and the answers to an older oversire and app.
func (b *ActionBook) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/actions/{id}", Access: Member, Handle: LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions/{id}", Access: Member, Handle: LocalOrForwarded(b.serveRun)},
		{Pattern: "GET /v1/actions", Access: Member, Handle: b.serveList},
		{Pattern: "POST /v1/mcp", Access: Member, Keys: true, Handle: (&mcp{book: b}).route()},
		{Pattern: "POST /v1/member-calls", Access: Member, Handle: serveOldApp},
		{Pattern: "POST /v1/app-calls", Access: Member, Handle: serveOld},
		{Pattern: "PUT /v1/app/settings", Access: LoopbackOnly, Handle: serveOld},
	}
}

// serveOld answers the routes that an older oversire calls. It shows the text and stops.
func serveOld(w http.ResponseWriter, _ *http.Request) {
	WriteError(w, http.StatusServiceUnavailable, "This oversire is older than the daemon. Run: oversire update")
}

// serveOldApp answers the clicks of an older OverSire app.
func serveOldApp(w http.ResponseWriter, _ *http.Request) {
	WriteError(w, http.StatusServiceUnavailable, "Update OverSire on this Mac.")
}

// serveRun runs one action. A GET has the args in the query, and runs only a read: a browser with no full access
// reads with it.
func (b *ActionBook) serveRun(w http.ResponseWriter, r *http.Request) {
	s, ok := b.specs[r.PathValue("id")]
	if !ok {
		WriteError(w, http.StatusNotFound, errUnknownAction.Error())
		return
	}
	var in app.ActionRequest
	var err error
	switch {
	case r.Method == http.MethodPost:
		err = ReadJSON(r, app.MaxCallBody, &in)
	case s.Kind != ActionRead:
		w.Header().Set("Allow", http.MethodPost)
		WriteError(w, http.StatusMethodNotAllowed, "Only a read runs with GET.")
		return
	default:
		if args := r.URL.Query().Get("args"); args != "" {
			if in.Args = json.RawMessage(args); !json.Valid(in.Args) {
				WriteError(w, http.StatusBadRequest, "args: bad json")
				return
			}
		}
	}
	switch {
	case errors.Is(err, ErrTooLarge):
		WriteError(w, http.StatusRequestEntityTooLarge, "The call is too large.")
		return
	case err != nil:
		WriteError(w, http.StatusBadRequest, "bad json")
		return
	}
	res, err := b.command(r.Context(), s, WhoCalls(r, b.o.Machine), mayHop(r), in, obs.Current(r.Context()))
	var refused *CallError
	switch {
	case errors.As(err, &refused):
		WriteError(w, refused.Status, refused.Text)
	case errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, timeoutText(s, "The daemon", in.Args))
	case err != nil:
		WriteError(w, http.StatusServiceUnavailable, err.Error())
	default:
		WriteJSON(w, http.StatusOK, res)
	}
}

// mayHop is false for the call of a paired CLI, of a member and of an access key: it does not go on to home.
func mayHop(r *http.Request) bool {
	c, _ := CallerFrom(r.Context())
	return !c.IsCLI() && c.Kind != kindMCP && ForwardedVia(r) == ""
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var shellQuoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`") //nolint:gochecknoglobals // a constant table

// timeoutText is the text of a call with no answer in time. who is the subject of the sentence. A change can be made
// after the timeout, so the text tells the caller to check first.
func timeoutText(s Action, who string, args json.RawMessage) string {
	if s.Kind == ActionRead {
		return who + " did not answer in time. Try again."
	}
	if s.ID == "item.batch" {
		return who + " did not answer in time. Send the same batch again: it makes no change two times."
	}
	return who + " did not answer in time. The change can be made already. " +
		"Check it before you try again, for example with: " + checkHint(s, args) + "."
}

// checkHint is a command that shows if the change of the call is there.
func checkHint(s Action, raw json.RawMessage) string {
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
func (b *ActionBook) serveList(w http.ResponseWriter, _ *http.Request) {
	page := app.ActionsPage{Actions: []app.ActionInfo{}}
	for _, s := range b.Specs() {
		page.Actions = append(page.Actions, info(s))
	}
	WriteJSON(w, http.StatusOK, page)
}
