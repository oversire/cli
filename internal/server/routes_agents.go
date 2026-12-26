package server

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/core/app"
)

const maxAgentBody = 64 << 10

type agentRoutes struct {
	catalog *agents.Catalog
	self    func() string
}

// AgentRoutes gives the /v1/agents routes. They run on home; a member forwards them. With no fwd, each daemon answers.
// Only a person removes an agent. self gives the machine of this daemon.
func AgentRoutes(catalog *agents.Catalog, fwd *Forward, self func() string) []Route {
	rt := agentRoutes{catalog, self}
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	const noDaemon = "only an app or the CLI changes the agents"
	return []Route{
		{Pattern: "GET /v1/agents", Access: Member, Handle: home(rt.list)},
		{Pattern: "GET /v1/agents/{name}", Access: Member, Handle: home(rt.get)},
		{Pattern: "PUT /v1/agents/{name}", Access: Member, Handle: RefuseDaemonUnlessForwarded(noDaemon, home(rt.put))},
		{Pattern: "DELETE /v1/agents/{name}", Access: Member,
			Handle: RefuseDaemonUnlessForwarded(noDaemon, HumanOnly("only a person removes an agent", home(rt.remove)))},
		// The test runs on the machine of the caller, so it is not forwarded.
		{Pattern: "POST /v1/agents/{name}/test", Access: Member, Handle: RefuseDaemon(noDaemon, rt.test)},
	}
}

func (rt agentRoutes) list(w http.ResponseWriter, _ *http.Request) {
	l, err := rt.catalog.List()
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, agent.AgentList{Agents: l})
}

func (rt agentRoutes) get(w http.ResponseWriter, r *http.Request) {
	v, err := rt.catalog.Get(r.PathValue("name"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt agentRoutes) put(w http.ResponseWriter, r *http.Request) {
	var d agent.AgentDef
	if !Decode(w, r, maxAgentBody, "bad json: ", &d) {
		return
	}
	if d.Name == "" {
		d.Name = r.PathValue("name")
	}
	if d.Name != r.PathValue("name") {
		WriteError(w, http.StatusBadRequest, "The name in the body must be the name in the path.")
		return
	}
	v, err := rt.catalog.Put(r.Context(), d, WhoCalls(r, rt.self()))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

// test takes an empty body too.
func (rt agentRoutes) test(w http.ResponseWriter, r *http.Request) {
	var in agent.AgentTestRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAgentBody+1))
	switch {
	case err != nil || len(body) > maxAgentBody:
		WriteError(w, http.StatusBadRequest, "The body is not valid.")
		return
	case len(bytes.TrimSpace(body)) > 0:
		if err := app.Decode(body, &in); err != nil {
			WriteError(w, http.StatusBadRequest, "bad json: "+err.Error())
			return
		}
	}
	res, err := rt.catalog.Test(r.Context(), r.PathValue("name"), in, rt.self())
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

func (rt agentRoutes) remove(w http.ResponseWriter, r *http.Request) {
	if err := rt.catalog.Remove(r.Context(), r.PathValue("name"), WhoCalls(r, rt.self())); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type agentActions struct {
	catalog *agents.Catalog
	self    func() string
}

// AgentActions gives the actions of the shared agents. self gives the machine of this daemon.
func AgentActions(catalog *agents.Catalog, self func() string) []Action {
	a := agentActions{catalog, self}
	name := ActionArg{Name: "name", Type: ArgString, Help: "The agent name."}
	specs := []Action{
		{ID: "agent.list", Title: "Agents", Help: "Lists the agents: harness, account, model, effort, mode, flags, machines and the start command.",
			Kind: ActionRead, Command: "agent ls", Run: a.list},
		{ID: "agent.get", Title: "Agent", Help: "Reads one agent with its start command and its account.",
			Kind: ActionRead, Command: "agent show", Args: []ActionArg{name}, Run: a.get},
		{ID: "agent.save", Title: "Save agent", Help: "Makes or changes an agent. Only the fields that you give change. An empty text clears a field. No secret value goes here.",
			Kind: ActionSettings, Command: "agent set", Run: a.save, Args: []ActionArg{name,
				{Name: "cli", Type: ArgString, Help: "The harness: claude, codex and so on. Empty: terminal only."},
				{Name: "command", Type: ArgString, Help: "A start command. Empty: the command derived from the harness, the mode and the flags."},
				{Name: "account", Type: ArgString, Help: "The account id of the harness. Empty: the login of the Mac."},
				{Name: "model", Type: ArgString, Help: "The model. Empty: Auto."},
				{Name: "effort", Type: ArgString, Help: "The effort. Empty: Auto."},
				{Name: "mode", Type: ArgString, Help: "ask, plan, acceptEdits or skip. Empty: the default of the harness."},
				{Name: "flags", Type: ArgStrings, Help: "Extra flags of the derived command."},
				{Name: "runsOn", Type: ArgStrings, Help: "The machines. Empty: any machine."},
				{Name: "env", Type: ArgObject, Help: "Plain env rows, key to value. It replaces the plain rows. Secret rows stay."},
			}},
		{ID: "agent.remove", Title: "Remove agent", Help: "Removes an agent. The sessions that run now go on.",
			Kind: ActionSettings, Command: "agent rm", Args: []ActionArg{name}, HumanOnly: true, Run: a.remove},
		{ID: "agent.test", Title: "Test agent", Help: "Runs one short turn with the account of the agent on the home machine, and tells if it answers.",
			Kind: ActionChange, Command: "agent test", Run: a.test, Args: []ActionArg{name,
				{Name: "machine", Type: ArgString, Help: "The machine of the daemon that runs the test. Empty: the home machine."},
				{Name: "prompt", Type: ArgString, Help: "A short prompt. Empty: the default."},
			}},
	}
	for i := range specs {
		specs[i].Run = noLocalAgent(specs[i].Run)
	}
	return specs
}

// noLocalAgent refuses the scope of an old caller: an agent of one Mac.
func noLocalAgent(run func(context.Context, Call) (Answer, error)) func(context.Context, Call) (Answer, error) {
	return func(ctx context.Context, call Call) (Answer, error) {
		var in struct{ Scope string }
		if err := call.Decode(&in); err != nil {
			return Answer{}, err
		}
		if in.Scope == "local" {
			return Answer{}, NotAllowed("Each agent is on the home machine now.")
		}
		return run(ctx, call)
	}
}

func (a agentActions) list(context.Context, Call) (Answer, error) {
	l, err := a.catalog.List()
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("%d agent%s.", len(l), plural(len(l))), Data: l}, nil
}

type agentNameArgs struct{ Name string }

// namedAgent reads the name arg. The record of the env of all agents is not an agent.
func namedAgent(call Call) (string, error) {
	var in agentNameArgs
	if err := call.Decode(&in); err != nil {
		return "", err
	}
	if in.Name == agent.AllAgents {
		return "", NotAllowed("No agent %s.", in.Name)
	}
	return in.Name, nil
}

func (a agentActions) get(_ context.Context, call Call) (Answer, error) {
	name, err := namedAgent(call)
	if err != nil {
		return Answer{}, err
	}
	v, err := a.catalog.Get(name)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Agent " + name + ".", Data: v}, nil
}

// save changes only the given fields.
func (a agentActions) save(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		Name    string
		CLI     *string
		Command *string
		Account *string
		Model   *string
		Effort  *string
		Mode    *agent.AgentMode
		Flags   *[]string
		RunsOn  *[]string
		Env     map[string]string
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.Name == "" || in.Name == agent.AllAgents {
		return Answer{}, NotAllowed("Give the name of the agent.")
	}
	d, had, err := a.catalog.Def(in.Name)
	if err != nil {
		return Answer{}, err
	}
	d.Name = in.Name
	setIf(&d.CLI, in.CLI)
	setIf(&d.Command, in.Command)
	setIf(&d.Account, in.Account)
	setIf(&d.Model, in.Model)
	setIf(&d.Effort, in.Effort)
	setIf(&d.Mode, in.Mode)
	setIf(&d.Flags, in.Flags)
	setIf(&d.RunsOn, in.RunsOn)
	if in.Env != nil {
		d.Env = agent.WithPlainRows(d.Env, in.Env)
	}
	v, err := a.catalog.Put(ctx, d, call.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	verb := "saved"
	if !had {
		verb = "created"
	}
	return Answer{Summary: "Agent " + in.Name + " " + verb + ".", Data: v}, nil
}

func (a agentActions) remove(ctx context.Context, call Call) (Answer, error) {
	name, err := namedAgent(call)
	if err != nil {
		return Answer{}, err
	}
	if err := a.catalog.Remove(ctx, name, call.Who); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Agent " + name + " removed."}, nil
}

func (a agentActions) test(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		agentNameArgs
		agent.AgentTestRequest
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	res, err := a.catalog.Test(ctx, in.Name, in.AgentTestRequest, a.self())
	if err != nil {
		return Answer{}, moduleError(err)
	}
	if !res.OK {
		reason := strings.TrimSuffix(cmp.Or(res.Error, "no answer"), ".")
		return Answer{}, fmt.Errorf("Agent %s failed on %s: %s.", res.Agent, res.Machine, reason) //nolint:staticcheck // a person reads the text
	}
	return Answer{Summary: fmt.Sprintf("Agent %s answered on %s in %d ms.", res.Agent, res.Machine, res.MS), Data: res}, nil
}
