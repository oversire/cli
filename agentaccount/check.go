package agentaccount

import (
	"cmp"
	"context"
	"slices"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
)

// Check reads one defined account now. A secret login is read on home with the env of the account.
// A subscription login is read on machine, which defaults to home. The error text holds no secret.
func (d *Defs) Check(ctx context.Context, id, machine string) (agent.AgentAccountCheck, error) {
	def, ok, err := d.Account(id)
	if err != nil {
		return agent.AgentAccountCheck{}, err
	}
	if !ok {
		return agent.AgentAccountCheck{}, app.Refuse(app.NotFound, "No account %s.", id)
	}
	home := d.self()
	res := agent.AgentAccountCheck{Account: id, Machine: home, At: d.clock().UTC()}
	fail := func(code, msg string) (agent.AgentAccountCheck, error) {
		res.Error = &agent.AgentAccountError{Code: code, Message: msg}
		return res, nil
	}
	if def.Login != agent.AccountLoginSubscription {
		if d.prober == nil {
			return fail(agent.AccountErrFailed, home+" (home) cannot read this account.")
		}
		row, e := d.prober.Probe(ctx, def)
		res.OK = e == nil || e.Code != agent.AccountErrFailed
		if res.OK {
			res.Observed = row
		} else {
			res.Error = e
		}
		return res, nil
	}
	machine = cmp.Or(machine, home)
	res.Machine = machine
	if !def.UsableOn(machine) {
		return agent.AgentAccountCheck{}, app.Refuse(app.Invalid, "The account %s does not run on %s.", id, machine)
	}
	if d.machines == nil {
		return fail(agent.AccountErrFailed, home+" (home) cannot read "+machine+".")
	}
	rep, err := d.machines.ReadMachine(ctx, machine)
	if err != nil {
		return fail(agent.AccountErrFailed, machine+" did not answer.")
	}
	i := slices.IndexFunc(rep.Accounts, func(a agent.AgentAccount) bool {
		return a.Harness == def.Harness && slices.ContainsFunc(a.Origins, func(o agent.AgentAccountOrigin) bool { return o.Kind == agent.OriginLogin })
	})
	if i < 0 {
		return fail(agent.AccountErrFailed, "No "+def.Harness+" login on "+machine+".")
	}
	row := rep.Accounts[i]
	if row.Error != nil && row.Error.Code == agent.AccountErrFailed {
		return fail(row.Error.Code, row.Error.Message)
	}
	res.OK, res.Observed = true, &row
	return res, nil
}
