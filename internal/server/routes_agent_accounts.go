package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

const (
	maxAccountBody    = 4 << 10
	maxAccountDefBody = 64 << 10
	maxReportBody     = 1 << 20
)

type accountRoutes struct {
	desk   *agentaccount.Desk
	ledger *agentaccount.Ledger
	defs   *agentaccount.Defs
	group  HomeGroup
}

// AgentAccountRoutes gives the routes of the agent accounts. Home answers the routes of the app and the CLI. A member
// forwards them with fwd. With no fwd, a member answers 409 with the home name for the list, and each daemon answers
// for one defined account. Only a person removes an account. The calls between daemons have their own checks.
func AgentAccountRoutes(desk *agentaccount.Desk, ledger *agentaccount.Ledger, defs *agentaccount.Defs, g HomeGroup, fwd *Forward) []Route {
	r := accountRoutes{desk, ledger, defs, g}
	list, one := r.home, func(h http.HandlerFunc) http.HandlerFunc { return h }
	if fwd != nil {
		list, one = fwd.Wrap, fwd.Wrap
	}
	const noDaemon = "only an app or the CLI changes the accounts"
	write := RefuseDaemonUnlessForwarded
	return []Route{
		{Pattern: "GET /v1/agent-accounts", Access: Member, Handle: list(r.list)},
		{Pattern: "POST /v1/agent-accounts/ack", Access: Member, Handle: write("only an app or the CLI acknowledges", list(r.ack))},
		{Pattern: "PUT /v1/agent-accounts/levels", Access: Member, Handle: write("only an app or the CLI changes the levels", list(r.levels))},
		{Pattern: "POST /v1/agent-accounts/report", Access: Member, Handle: r.home(r.report)},
		{Pattern: "POST /v1/agent-accounts/read", Access: Member, Handle: r.read},
		{Pattern: "GET /v1/agent-accounts/{id}", Access: Member, Handle: one(r.get)},
		{Pattern: "PUT /v1/agent-accounts/{id}", Access: Member, Handle: write(noDaemon, one(r.put))},
		{Pattern: "DELETE /v1/agent-accounts/{id}", Access: Member,
			Handle: write(noDaemon, HumanOnly("only a person removes an account", one(r.remove)))},
		{Pattern: "POST /v1/agent-accounts/{id}/check", Access: Member, Handle: write(noDaemon, one(r.check))},
	}
}

// home answers 409 on a member of a group with a daemon home. Without a group or with a cloud home, each daemon
// answers from its own ledger.
func (rt accountRoutes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if g, ok := rt.group.Snapshot(); ok && g.Cloud == nil && g.Home != "" && g.Home != rt.group.Self().Machine {
			WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
			return
		}
		next(w, r)
	}
}

// list answers the page. With ?refresh=1 it reads each machine of the group first.
func (rt accountRoutes) list(w http.ResponseWriter, req *http.Request) {
	if q := req.URL.Query().Get("refresh"); q == "1" || q == "true" {
		if err := rt.desk.Refresh(req.Context()); err != nil {
			rt.desk.Log.WarnContext(req.Context(), "agentaccount: refresh", "err", err)
		}
	}
	WriteJSON(w, http.StatusOK, rt.ledger.Page())
}

func (rt accountRoutes) ack(w http.ResponseWriter, req *http.Request) {
	var in agent.AgentAccountAckRequest
	if !Decode(w, req, maxAccountBody, "bad json: ", &in) {
		return
	}
	if err := agentaccount.CheckAck(in); err != nil {
		Fail(w, err)
		return
	}
	res, err := rt.ledger.Ack(req.Context(), in, rt.actor(req, in.Via, in.Agent))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

func (rt accountRoutes) levels(w http.ResponseWriter, req *http.Request) {
	var in agent.AgentLimitLevels
	if !Decode(w, req, maxAccountBody, "bad json: ", &in) {
		return
	}
	if len(in.Via) > agentaccount.MaxActorLen {
		WriteError(w, http.StatusBadRequest, "The via text has at most 200 characters.")
		return
	}
	out, err := rt.ledger.SetLevels(req.Context(), in, rt.actor(req, in.Via, WhoCalls(req, "").Name))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// actor is who calls. With name (harness/session) the type is agent. Else the type is human, with the name of
// the user (no email), else the machine name. Via is the body via, else cli for loopback, else cli@<machine> for a
// paired CLI, else app@<machine>.
// Machine is the caller machine; a loopback caller is this machine.
func (rt accountRoutes) actor(req *http.Request, via, name string) agentaccount.Actor {
	c, _ := CallerFrom(req.Context())
	machine := cmp.Or(c.Machine, c.Name)
	if c.Loopback || machine == "" {
		machine = rt.group.Self().Machine
	}
	if via == "" {
		via = ForwardedVia(req)
	}
	if via == "" {
		via = cmp.Or(c.Via(), "app@"+machine)
		if c.Loopback {
			via = cmp.Or(c.Via(), "cli")
		}
	}
	a := agentaccount.Actor{Type: event.ActorHuman, Via: via, Machine: machine}
	if name != "" {
		a.Type, a.Name = event.ActorAgent, name
	}
	return rt.desk.Named(a)
}

func (rt accountRoutes) report(w http.ResponseWriter, req *http.Request) {
	c, ok := CallerFrom(req.Context())
	if !ok || c.Loopback || !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "only a daemon of the group reports agent accounts")
		return
	}
	var rep agent.AgentAccountReport
	if err := ReadJSON(req, maxReportBody, &rep); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, ErrTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		WriteError(w, code, "bad json: "+err.Error())
		return
	}
	if rep.Machine != c.Machine {
		WriteError(w, http.StatusForbidden, "a daemon reports only the agent accounts of its own machine")
		return
	}
	if err := agentaccount.CheckReport(rep); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := rt.ledger.Merge(req.Context(), rep)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// read reads the accounts of this machine now, for a refresh of home.
func (rt accountRoutes) read(w http.ResponseWriter, req *http.Request) {
	c, _ := CallerFrom(req.Context())
	g, ok := rt.group.Snapshot()
	if !ok || c.Loopback || !c.IsDaemon() || c.Machine != g.Home {
		WriteError(w, http.StatusForbidden, "only the home daemon asks for a read of the agent accounts")
		return
	}
	WriteJSON(w, http.StatusOK, rt.desk.ReadHere(req.Context()))
}

// accountID gives {id}, or writes 400 for a text that is not an account id.
func accountID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !agent.ValidAccountID(id) {
		WriteError(w, http.StatusBadRequest, "The account id is <harness>:<name>, for example claude:btd.")
		return "", false
	}
	return id, true
}

func (rt accountRoutes) get(w http.ResponseWriter, r *http.Request) {
	id, ok := accountID(w, r)
	if !ok {
		return
	}
	v, err := rt.defs.Get(id)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt accountRoutes) put(w http.ResponseWriter, r *http.Request) {
	id, ok := accountID(w, r)
	if !ok {
		return
	}
	var def agent.AgentAccountDef
	if !Decode(w, r, maxAccountDefBody, "bad json: ", &def) {
		return
	}
	if def.ID == "" {
		def.ID = id
	}
	if def.ID != id {
		WriteError(w, http.StatusBadRequest, "The id in the body must be the id in the path.")
		return
	}
	v, err := rt.defs.Put(r.Context(), def, WhoCalls(r, rt.group.Self().Machine))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt accountRoutes) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := accountID(w, r)
	if !ok {
		return
	}
	if err := rt.defs.Remove(r.Context(), id, WhoCalls(r, rt.group.Self().Machine)); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt accountRoutes) check(w http.ResponseWriter, r *http.Request) {
	id, ok := accountID(w, r)
	if !ok {
		return
	}
	var in agent.AgentAccountCheckRequest
	if body, err := io.ReadAll(io.LimitReader(r.Body, maxAccountBody)); err != nil || (len(body) > 0 && app.Decode(body, &in) != nil) {
		WriteError(w, http.StatusBadRequest, "The body must be {machine} or empty.")
		return
	}
	res, err := rt.defs.Check(r.Context(), id, in.Machine)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

type accountActions struct {
	defs   *agentaccount.Defs
	desk   *agentaccount.Desk
	ledger *agentaccount.Ledger
}

// AgentAccountActions gives the entries of the action table for the defined accounts and the plan limits.
func AgentAccountActions(defs *agentaccount.Defs, desk *agentaccount.Desk, ledger *agentaccount.Ledger) []Action {
	a := accountActions{defs, desk, ledger}
	account := ActionArg{Name: "id", Type: ArgString, Help: "The account id, for example claude:btd."}
	return []Action{
		{ID: "account.list", Title: "Agent accounts", Help: "Lists the defined accounts: harness, provider, login, base URL, the agents that use them and the secret keys on home.",
			Kind: ActionRead, Command: "agent account ls", Run: a.listAction},
		{ID: "account.get", Title: "Agent account", Help: "Reads one account with its env preview. A secret shows only as a key.",
			Kind: ActionRead, Command: "agent account show", Args: []ActionArg{account}, Run: a.getAction},
		{ID: "account.save", Title: "Save agent account", Help: "Makes or changes an account. Only the fields that you give change. An empty text clears a field. The secret value is not an argument: a person sets it.",
			Kind: ActionSettings, Command: "agent account set", Run: a.saveAction, Args: []ActionArg{account,
				{Name: "label", Type: ArgString, Help: "A display name."},
				{Name: "provider", Type: ArgString, Help: "anthropic, bedrock, vertex, openrouter, zai, openai or custom."},
				{Name: "login", Type: ArgString, Help: "subscription, oauth or api_key."},
				{Name: "secretKey", Type: ArgString, Help: "The env key of the secret, for example CLAUDE_CODE_OAUTH_TOKEN."},
				{Name: "baseUrl", Type: ArgString, Help: "The base URL of the calls."},
				{Name: "region", Type: ArgString, Help: "The region of bedrock and vertex."},
				{Name: "models", Type: ArgObject, Help: "The model map, alias to model id. Aliases: default, opus, sonnet, haiku, small."},
				{Name: "env", Type: ArgObject, Help: "Plain env rows, key to value. It replaces the plain rows. Secret rows stay."},
				{Name: "machines", Type: ArgStrings, Help: "The machines that can use the account. Empty: all."},
			}},
		{ID: "account.remove", Title: "Remove agent account", Help: "Removes an account and its secrets on home. An agent that uses the account blocks it.",
			Kind: ActionSettings, Command: "agent account rm", Args: []ActionArg{account}, HumanOnly: true, Run: a.removeAction},
		{ID: "account.check", Title: "Check agent account", Help: "Reads the limits of an account with its env and secrets on a machine, and tells if the login works.",
			Kind: ActionRead, Command: "agent account check", Run: a.checkAction, Args: []ActionArg{account,
				{Name: "machine", Type: ArgString, Help: "The machine to run on. Empty: the home machine."},
			}},
		{ID: "limits.show", Title: "Agent limits", Help: "Reads the agent accounts of the group from the home daemon: the plan limit windows, the levels and the acknowledges.",
			Kind: ActionRead, Command: "agent account limits", Run: a.showAction,
			Args: []ActionArg{{Name: "refresh", Type: ArgBool, Help: "Ask home to read the limits again."}}},
		{ID: "limits.ack", Title: "Acknowledge agent limits", Help: "Acknowledges the open level of an account. No account acknowledges all accounts. `undo` takes the acknowledge of an account back.",
			Kind: ActionChange, Command: "agent account limits ack", Run: a.ackAction, Args: []ActionArg{
				{Name: "account", Type: ArgString, Help: "The account id. None: all accounts."},
				{Name: "undo", Type: ArgBool, Help: "Take the acknowledge back."},
			}},
		{ID: "limits.setLevels", Title: "Set the limit levels", Help: "Sets the Warn and High steps in percent on the home daemon. All Macs of the group use them.",
			Kind: ActionSettings, Command: "agent account limits levels", Run: a.levelsAction, Args: []ActionArg{
				{Name: "warnAt", Type: ArgInt, Help: "The Warn step in percent, for example 70."},
				{Name: "highAt", Type: ArgInt, Help: "The High step in percent, for example 90."},
			}},
	}
}

// resolve gives the id of the account of the id arg.
func (a accountActions) resolve(call Call) (string, error) {
	var in struct{ ID string }
	if err := call.Decode(&in); err != nil {
		return "", err
	}
	id, err := a.defs.Resolve(in.ID)
	return id, moduleError(err)
}

func (a accountActions) listAction(context.Context, Call) (Answer, error) {
	views, err := a.defs.List()
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("%d account%s.", len(views), plural(len(views))), Data: views}, nil
}

func (a accountActions) getAction(_ context.Context, call Call) (Answer, error) {
	id, err := a.resolve(call)
	if err != nil {
		return Answer{}, err
	}
	v, err := a.defs.Get(id)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Account " + id + ".", Data: v}, nil
}

// saveAction changes only the given fields.
func (a accountActions) saveAction(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		ID        string
		Label     *string
		Provider  agent.AgentProvider
		Login     agent.AgentAccountLogin
		SecretKey *string
		BaseURL   *string
		Region    *string
		Models    map[string]string
		Env       map[string]string
		Machines  *[]string
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	if !agent.ValidAccountID(in.ID) {
		return Answer{}, NotAllowed("The id is <harness>:<name>, for example claude:btd. The name has a–z, 0–9 and -.")
	}
	def, had, err := a.defs.Account(in.ID)
	if err != nil {
		return Answer{}, err
	}
	if !had {
		def = agentaccount.NewDef(in.ID)
	}
	setIf(&def.Label, in.Label)
	setIf(&def.SecretKey, in.SecretKey)
	setIf(&def.BaseURL, in.BaseURL)
	setIf(&def.Region, in.Region)
	setIf(&def.Machines, in.Machines)
	def.Provider = cmp.Or(in.Provider, def.Provider)
	switch {
	case in.Login != "":
		def.Login = in.Login
	case !had && def.SecretKey != "":
		def.Login = agent.AccountLoginAPIKey
	}
	if in.Models != nil {
		def.Models = map[string]string{}
		for alias, model := range in.Models {
			if model != "" {
				def.Models[alias] = model
			}
		}
	}
	if in.Env != nil {
		def.Env = agent.WithPlainRows(def.Env, in.Env)
	}
	v, err := a.defs.Put(ctx, def, call.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	verb := "saved"
	if !had {
		verb = "created"
	}
	return Answer{Summary: "Account " + in.ID + " " + verb + ".", Data: v}, nil
}

func (a accountActions) removeAction(ctx context.Context, call Call) (Answer, error) {
	id, err := a.resolve(call)
	if err != nil {
		return Answer{}, err
	}
	if err := a.defs.Remove(ctx, id, call.Who); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Account " + id + " removed."}, nil
}

func (a accountActions) checkAction(ctx context.Context, call Call) (Answer, error) {
	var in struct{ ID, Machine string }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	res, err := a.defs.Check(ctx, in.ID, in.Machine)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	if !res.OK {
		var why agent.AgentAccountError
		if res.Error != nil {
			why = *res.Error
		}
		return Answer{}, fmt.Errorf("%s failed on %s: %s.", res.Account, res.Machine, strings.TrimSuffix(cmp.Or(why.Message, why.Code, "no answer"), ".")) //nolint:staticcheck // a person reads the text
	}
	return Answer{Summary: res.Account + " works on " + res.Machine + ".", Data: res}, nil
}

func (a accountActions) showAction(ctx context.Context, call Call) (Answer, error) {
	var in struct{ Refresh bool }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	data := a.desk.Limits(ctx, in.Refresh)
	isAre := func(n int) string {
		if n == 1 {
			return "is"
		}
		return "are"
	}
	n := len(data.Accounts)
	return Answer{Data: data, Summary: fmt.Sprintf("%d account%s. %d %s at Warn or higher, %d %s not acknowledged.",
		n, plural(n), data.Alerting, isAre(data.Alerting), data.Open, isAre(data.Open))}, nil
}

func (a accountActions) ackAction(ctx context.Context, call Call) (Answer, error) {
	var in agent.AgentAccountAckRequest
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	req := agent.AgentAccountAckRequest{Account: in.Account, Undo: in.Undo}
	if req.Undo && req.Account == "" {
		return Answer{}, NotAllowed("Give the account to undo.")
	}
	if err := agentaccount.CheckAck(req); err != nil {
		return Answer{}, moduleError(err)
	}
	who := call.Who
	if _, err := a.ledger.Ack(ctx, req, a.desk.Named(agentaccount.Actor{Type: who.Type, Name: who.Name, Via: who.Via, Machine: who.Machine})); err != nil {
		return Answer{}, moduleError(err)
	}
	switch {
	case req.Undo:
		return Answer{Summary: "Removed the acknowledge of " + req.Account + "."}, nil
	case req.Account != "":
		return Answer{Summary: req.Account + " acknowledged."}, nil
	}
	return Answer{Summary: "All accounts acknowledged."}, nil
}

func (a accountActions) levelsAction(ctx context.Context, call Call) (Answer, error) {
	var in struct{ WarnAt, HighAt *int }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	switch {
	case in.WarnAt == nil || in.HighAt == nil:
		return Answer{}, NotAllowed("Give warnAt and highAt.")
	case *in.WarnAt >= *in.HighAt:
		return Answer{}, NotAllowed("Warn must be below High.")
	}
	who := call.Who
	by := a.desk.Named(agentaccount.Actor{Type: who.Type, Name: who.Name, Via: who.Via, Machine: who.Machine})
	if _, err := a.ledger.SetLevels(ctx, agent.AgentLimitLevels{WarnAt: *in.WarnAt, HighAt: *in.HighAt}, by); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: fmt.Sprintf("Warn at %d%%, High at %d%%.", *in.WarnAt, *in.HighAt)}, nil
}

// setIf sets field to the value of given, if there is one.
func setIf[T any](field, given *T) {
	if given != nil {
		*field = *given
	}
}
