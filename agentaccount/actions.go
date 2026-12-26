package agentaccount

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/agent"

	"github.com/oversire/cli/action"
)

const accountHelp = "The account id, for example claude:btd."

var accountArg = action.Arg{Name: "id", Type: action.String, Help: accountHelp}

// NewDef gives a new account of the id, with the provider of its harness and a subscription login.
func NewDef(id string) agent.AgentAccountDef {
	harness, _, _ := strings.Cut(id, ":")
	provider := map[string]agent.AgentProvider{"claude": agent.ProviderAnthropic, "codex": agent.ProviderOpenAI}[harness]
	return agent.AgentAccountDef{ID: id, Harness: harness, Provider: cmp.Or(provider, agent.ProviderCustom), Login: agent.AccountLoginSubscription}
}

// refused makes a check of an account a refusal of the action. Each other error stays a failure.
func refused(err error) error {
	return action.Refuse(err, ErrInvalid, ErrNotFound, ErrInUse, ErrStale, ErrNoAccount, ErrNoWindow, ErrBadLevels)
}

// Actions gives the actions of the defined accounts.
func (d *Defs) Actions() []action.Spec {
	return []action.Spec{
		{ID: "account.list", Title: "Agent accounts", Help: "Lists the defined accounts: harness, provider, login, base URL, the agents that use them and the secret keys on home.",
			Kind: action.Read, Command: "agent account ls", Run: d.listAction},
		{ID: "account.get", Title: "Agent account", Help: "Reads one account with its env preview. A secret shows only as a key.",
			Kind: action.Read, Command: "agent account show", Args: []action.Arg{accountArg}, Run: d.getAction},
		{ID: "account.save", Title: "Save agent account", Help: "Makes or changes an account. Only the fields that you give change. An empty text clears a field. The secret value is not an argument: a person sets it.",
			Kind: action.Settings, Command: "agent account set", Run: d.saveAction, Args: []action.Arg{accountArg,
				{Name: "label", Type: action.String, Help: "A display name."},
				{Name: "provider", Type: action.String, Help: "anthropic, bedrock, vertex, openrouter, zai, openai or custom."},
				{Name: "login", Type: action.String, Help: "subscription, oauth or api_key."},
				{Name: "secretKey", Type: action.String, Help: "The env key of the secret, for example CLAUDE_CODE_OAUTH_TOKEN."},
				{Name: "baseUrl", Type: action.String, Help: "The base URL of the calls."},
				{Name: "region", Type: action.String, Help: "The region of bedrock and vertex."},
				{Name: "models", Type: action.Object, Help: "The model map, alias to model id. Aliases: default, opus, sonnet, haiku, small."},
				{Name: "env", Type: action.Object, Help: "Plain env rows, key to value. It replaces the plain rows. Secret rows stay."},
				{Name: "machines", Type: action.Strings, Help: "The machines that can use the account. Empty: all."},
			}},
		{ID: "account.remove", Title: "Remove agent account", Help: "Removes an account and its secrets on home. An agent that uses the account blocks it.",
			Kind: action.Settings, Command: "agent account rm", Args: []action.Arg{accountArg}, HumanOnly: true, Run: d.removeAction},
		{ID: "account.check", Title: "Check agent account", Help: "Reads the limits of an account with its env and secrets on a machine, and tells if the login works.",
			Kind: action.Read, Command: "agent account check", Run: d.checkAction, Args: []action.Arg{accountArg,
				{Name: "machine", Type: action.String, Help: "The machine to run on. Empty: the home machine."},
			}},
	}
}

func (d *Defs) listAction(context.Context, action.Call) (action.Answer, error) {
	views, err := d.List()
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%d account%s.", len(views), plural(len(views))), Data: views}, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// resolve gives the id of the account of the id arg: an id, or the name that one account has.
func (d *Defs) resolve(call action.Call) (string, error) {
	var in struct{ ID string }
	if err := call.Decode(&in); err != nil {
		return "", err
	}
	if _, ok, err := d.Account(in.ID); err != nil || ok {
		return in.ID, err
	}
	defs, err := d.accounts()
	if err != nil {
		return "", err
	}
	var ids []string
	for _, def := range defs {
		if _, name, _ := strings.Cut(def.ID, ":"); name == in.ID {
			ids = append(ids, def.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", action.NotAllowed("No account %s.", in.ID)
	case 1:
		return ids[0], nil
	}
	return "", action.NotAllowed("%s is not unique. Use one of %s.", in.ID, strings.Join(ids, ", "))
}

func (d *Defs) getAction(_ context.Context, call action.Call) (action.Answer, error) {
	id, err := d.resolve(call)
	if err != nil {
		return action.Answer{}, err
	}
	v, err := d.Get(id)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: "Account " + id + ".", Data: v}, nil
}

// saveAction changes only the given fields.
func (d *Defs) saveAction(ctx context.Context, call action.Call) (action.Answer, error) {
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
		return action.Answer{}, err
	}
	if !agent.ValidAccountID(in.ID) {
		return action.Answer{}, action.NotAllowed("The id is <harness>:<name>, for example claude:btd. The name has a–z, 0–9 and -.")
	}
	def, had, err := d.Account(in.ID)
	if err != nil {
		return action.Answer{}, err
	}
	if !had {
		def = NewDef(in.ID)
	}
	action.Set(&def.Label, in.Label)
	action.Set(&def.SecretKey, in.SecretKey)
	action.Set(&def.BaseURL, in.BaseURL)
	action.Set(&def.Region, in.Region)
	action.Set(&def.Machines, in.Machines)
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
	v, err := d.Put(ctx, def, call.Who)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	verb := "saved"
	if !had {
		verb = "created"
	}
	return action.Answer{Summary: "Account " + in.ID + " " + verb + ".", Data: v}, nil
}

func (d *Defs) removeAction(ctx context.Context, call action.Call) (action.Answer, error) {
	id, err := d.resolve(call)
	if err != nil {
		return action.Answer{}, err
	}
	if err := d.Remove(ctx, id, call.Who); err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: "Account " + id + " removed."}, nil
}

func (d *Defs) checkAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ ID, Machine string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	res, err := d.Check(ctx, in.ID, in.Machine)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	if !res.OK {
		var why agent.AgentAccountError
		if res.Error != nil {
			why = *res.Error
		}
		return action.Answer{}, fmt.Errorf("%s failed on %s: %s.", res.Account, res.Machine, strings.TrimSuffix(cmp.Or(why.Message, why.Code, "no answer"), "."))
	}
	return action.Answer{Summary: res.Account + " works on " + res.Machine + ".", Data: res}, nil
}

// Actions gives the actions of the plan limits.
func (r *Routes) Actions() []action.Spec {
	return []action.Spec{
		{ID: "limits.show", Title: "Agent limits", Help: "Reads the agent accounts of the group from the home daemon: the plan limit windows, the levels and the acknowledges.",
			Kind: action.Read, Command: "agent account limits", Run: r.showAction,
			Args: []action.Arg{{Name: "refresh", Type: action.Bool, Help: "Ask home to read the limits again."}}},
		{ID: "limits.ack", Title: "Acknowledge agent limits", Help: "Acknowledges the open level of an account. No account acknowledges all accounts. `undo` takes the acknowledge of an account back.",
			Kind: action.Change, Command: "agent account limits ack", Run: r.ackAction, Args: []action.Arg{
				{Name: "account", Type: action.String, Help: "The account id. None: all accounts."},
				{Name: "undo", Type: action.Bool, Help: "Take the acknowledge back."},
			}},
		{ID: "limits.setLevels", Title: "Set the limit levels", Help: "Sets the Warn and High steps in percent on the home daemon. All Macs of the group use them.",
			Kind: action.Settings, Command: "agent account limits levels", Run: r.levelsAction, Args: []action.Arg{
				{Name: "warnAt", Type: action.Int, Help: "The Warn step in percent, for example 70."},
				{Name: "highAt", Type: action.Int, Help: "The High step in percent, for example 90."},
			}},
	}
}

// limitsData is the page of limits.show.
type limitsData struct {
	agent.AgentAccountsPage
	WorstOpen agent.AgentLimitLevel `json:"worstOpen,omitempty"`
}

func (r *Routes) showAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ Refresh bool }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Refresh {
		if err := r.Refresh(ctx); err != nil {
			r.Log.Warn("agentaccount: refresh", "err", err)
		}
	}
	data := limitsData{AgentAccountsPage: r.ledger.Page()}
	var alerting, open int
	for _, a := range data.Accounts {
		if a.Error != nil && a.Error.Code == agent.AccountErrUnsupported {
			continue
		}
		if atWarn(a.Level) {
			alerting++
		}
		if level := OpenLevel(a, data.Acks); level != "" {
			open++
			if level.Rank() > data.WorstOpen.Rank() {
				data.WorstOpen = level
			}
		}
	}
	isAre := func(n int) string {
		if n == 1 {
			return "is"
		}
		return "are"
	}
	n := len(data.Accounts)
	return action.Answer{Data: data, Summary: fmt.Sprintf("%d account%s. %d %s at Warn or higher, %d %s not acknowledged.",
		n, plural(n), alerting, isAre(alerting), open, isAre(open))}, nil
}

// OpenLevel gives the worst level of a window at Warn or higher that no acknowledge holds, or "".
func OpenLevel(a agent.AgentAccount, acks []agent.AgentAccountAck) agent.AgentLimitLevel {
	var windows []agent.AgentLimitWindow
	if a.Limits != nil {
		windows = a.Limits.Windows
		if a.Limits.Rejected && atWarn(a.Level) && !slices.ContainsFunc(windows, func(w agent.AgentLimitWindow) bool { return atWarn(w.Level) }) {
			windows = append(slices.Clone(windows), agent.AgentLimitWindow{Key: rejectedRef, Level: a.Level})
		}
	}
	var worst agent.AgentLimitLevel
	for _, w := range windows {
		ref := w.Ref()
		acked := slices.ContainsFunc(acks, func(k agent.AgentAccountAck) bool {
			return k.Account == a.ID && k.Window == ref && k.Level.Rank() >= w.Level.Rank() && (ref == rejectedRef || sameReset(k.ResetsAt, w.ResetsAt))
		})
		if atWarn(w.Level) && !acked && (worst == "" || w.Level.Rank() > worst.Rank()) {
			worst = w.Level
		}
	}
	return worst
}

func (r *Routes) ackAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in agent.AgentAccountAckRequest
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	req := agent.AgentAccountAckRequest{Account: in.Account, Undo: in.Undo}
	if req.Undo && req.Account == "" {
		return action.Answer{}, action.NotAllowed("Give the account to undo.")
	}
	if msg := checkAck(req); msg != "" {
		return action.Answer{}, action.NotAllowed("%s", msg)
	}
	who := call.Who
	if _, err := r.ledger.Ack(ctx, req, r.named(Actor{Type: who.Type, Name: who.Name, Via: who.Via, Machine: who.Machine})); err != nil {
		return action.Answer{}, refused(err)
	}
	switch {
	case req.Undo:
		return action.Answer{Summary: "Removed the acknowledge of " + req.Account + "."}, nil
	case req.Account != "":
		return action.Answer{Summary: req.Account + " acknowledged."}, nil
	}
	return action.Answer{Summary: "All accounts acknowledged."}, nil
}

func (r *Routes) levelsAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ WarnAt, HighAt *int }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	switch {
	case in.WarnAt == nil || in.HighAt == nil:
		return action.Answer{}, action.NotAllowed("Give warnAt and highAt.")
	case *in.WarnAt >= *in.HighAt:
		return action.Answer{}, action.NotAllowed("Warn must be below High.")
	}
	who := call.Who
	by := r.named(Actor{Type: who.Type, Name: who.Name, Via: who.Via, Machine: who.Machine})
	if _, err := r.ledger.SetLevels(ctx, agent.AgentLimitLevels{WarnAt: *in.WarnAt, HighAt: *in.HighAt}, by); err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: fmt.Sprintf("Warn at %d%%, High at %d%%.", *in.WarnAt, *in.HighAt)}, nil
}
