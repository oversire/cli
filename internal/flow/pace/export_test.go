package pace

import (
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
)

// The rigs for routes_test and starts_test, which are in package pace_test.
var (
	Acct       = acct
	GLM        = glm
	Limits     = limits
	NewGateRig = newGateRig
	NewRig     = newRig
	NewWakeRig = newWakeRig
	T0         = t0
	Win        = win
)

type HeldPayload = heldPayload

func (r *rig) Book() *Book             { return r.book }
func (r *rig) Settings() *Store        { return r.settings }
func (r *rig) Events() Events          { return r.ev }
func (r *rig) TakeRows() []event.Draft { return r.ev.take() }

func (r *rig) SetAccounts(accounts ...agent.AgentAccount) { r.acc.page.Accounts = accounts }

func (r *gateRig) Keeper() *Keeper               { return r.keep }
func (r *gateRig) SetUse(used float64) PaceState { return r.model.set(used) }

func (r *gateRig) Session(id, hs, harness, runtime, key, account string) {
	r.session(id, hs, harness, runtime, key, account)
}

func (r *wakeRig) Waker() *Waker { return r.waker }
