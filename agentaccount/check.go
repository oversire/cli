package agentaccount

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/oversire/cli/wire"
)

// Check reads one defined account now. A secret login is read on home with the env of the account.
// A subscription login is read on machine, which defaults to home. The error text holds no secret.
func (d *Defs) Check(ctx context.Context, id, machine string) (wire.AgentAccountCheck, error) {
	def, ok, err := d.Account(id)
	if err != nil {
		return wire.AgentAccountCheck{}, err
	}
	if !ok {
		return wire.AgentAccountCheck{}, refusal{ErrNotFound, fmt.Sprintf("No account %s.", id)}
	}
	home := d.self()
	res := wire.AgentAccountCheck{Account: id, Machine: home, At: d.clock().UTC()}
	fail := func(code, msg string) (wire.AgentAccountCheck, error) {
		res.Error = &wire.AgentAccountError{Code: code, Message: msg}
		return res, nil
	}
	if def.Login != wire.AccountLoginSubscription {
		if d.prober == nil {
			return fail(wire.AccountErrFailed, home+" (home) cannot read this account.")
		}
		row, e := d.prober.Probe(ctx, def)
		res.OK = e == nil || e.Code != wire.AccountErrFailed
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
		return wire.AgentAccountCheck{}, invalid("The account %s does not run on %s.", id, machine)
	}
	if d.machines == nil {
		return fail(wire.AccountErrFailed, home+" (home) cannot read "+machine+".")
	}
	rep, err := d.machines.ReadMachine(ctx, machine)
	if err != nil {
		return fail(wire.AccountErrFailed, machine+" did not answer.")
	}
	i := slices.IndexFunc(rep.Accounts, func(a wire.AgentAccount) bool {
		return a.Harness == def.Harness && slices.ContainsFunc(a.Origins, func(o wire.AgentAccountOrigin) bool { return o.Kind == wire.OriginLogin })
	})
	if i < 0 {
		return fail(wire.AccountErrFailed, "No "+def.Harness+" login on "+machine+".")
	}
	row := rep.Accounts[i]
	if row.Error != nil && row.Error.Code == wire.AccountErrFailed {
		return fail(row.Error.Code, row.Error.Message)
	}
	res.OK, res.Observed = true, &row
	return res, nil
}
