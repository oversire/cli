package problems

import (
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// memberSilent is the time with no answer after which a member daemon is a problem.
const memberSilent = 10 * time.Minute

// Vendors gives the accounts that failed their last check. state is vendors.Desk.State.
func Vendors(host string, accounts func() []vendors.AccountID, state func(vendors.AccountID) (state, user, problem string)) Source {
	return func() (out []Problem) {
		for _, a := range accounts() {
			if st, _, why := state(a); st == "failed" {
				name := a.Provider + ":" + a.ID
				out = append(out, Problem{ID: "vendor." + name, Area: "vendors", Host: host, Subject: name, Message: why, Route: "settings/vendors"})
			}
		}
		return out
	}
}

// Polls gives the accounts whose poll fails.
func Polls(host string, accounts func() []vendors.VendorAccountState) Source {
	return func() (out []Problem) {
		for _, a := range accounts() {
			if a.Error != "" {
				name := a.Account.Provider + ":" + a.Account.ID
				out = append(out, Problem{ID: "poll." + name, Area: "poll", Host: host, Subject: name, Message: a.Error, Route: "settings/vendors"})
			}
		}
		return out
	}
}

// Cloud gives the faults of the connection to the cloud hub and of the state sync. Each func gives "" for no fault.
func Cloud(host string, hub, stateSync func() string) Source {
	return func() (out []Problem) {
		for _, f := range []struct {
			id, subject string
			fault       func() string
		}{{"cloud.hub", "Cloud hub", hub}, {"cloud.sync", "State sync", stateSync}} {
			if why := f.fault(); why != "" {
				out = append(out, Problem{ID: f.id, Area: "cloud", Host: host, Subject: f.subject, Message: why, Route: "settings/vendors"})
			}
		}
		return out
	}
}

// Alerts gives the fault of the cloud alerts. fault gives "" for no fault.
func Alerts(host string, fault func() string) Source {
	return func() []Problem {
		why := fault()
		if why == "" {
			return nil
		}
		return []Problem{{ID: "cloud.alerts", Area: "alerts", Host: host, Subject: "Cloud alerts", Message: why, Route: "settings/alerts"}}
	}
}

// Update gives a failed update of the daemon. fault gives "" for no fault.
func Update(host string, fault func() string) Source {
	return func() []Problem {
		why := fault()
		if why == "" {
			return nil
		}
		return []Problem{{ID: "update", Area: "update", Host: host, Subject: "Daemon update", Message: why, Route: "settings/general"}}
	}
}

// Backup gives the fault of the backup of the tickets. fault gives "" for no fault.
func Backup(host string, fault func() string) Source {
	return func() []Problem {
		why := fault()
		if why == "" {
			return nil
		}
		return []Problem{{ID: "backup", Area: "backup", Host: host, Subject: "Backup", Message: why, Route: "settings/general"}}
	}
}

// Hooks gives the broken agent hooks. Hooks that the user removed are no problem.
func Hooks(host string, status func() []session.HarnessHooks) Source {
	return func() (out []Problem) {
		for _, h := range status() {
			why := ""
			switch h.Problem {
			case session.HookExeMissing:
				why = "The hooks of " + h.Name + " call a program that is not there: " + h.Exe
			case session.HookStale:
				why = "Sessions of " + h.Name + " ran, but no hook call came."
			default:
				continue
			}
			out = append(out, Problem{ID: "hooks." + h.Name, Area: "hooks", Host: host, Subject: h.Name, Message: why, Route: "settings/machines"})
		}
		return out
	}
}

// AI gives an engine that is not ready while a job is on. state gives why the engine is not ready, or "".
func AI(host string, state func() (why string)) Source {
	return func() []Problem {
		why := state()
		if why == "" {
			return nil
		}
		return []Problem{{ID: "ai", Area: "ai", Host: host, Subject: "AI engine", Message: why, Route: "settings/ai"}}
	}
}

// Members gives the member daemons that do not answer for 10 minutes. Only the home sees each member, so another
// machine gives no problem. self is this machine.
func Members(self string, home func() bool, members func() []fleet.GroupMember, now func() time.Time) Source {
	return func() (out []Problem) {
		if !home() {
			return nil
		}
		for _, m := range members() {
			if m.Machine != self && slices.Contains(m.Roles, config.RoleServe) && m.LastSeen != nil && now().Sub(*m.LastSeen) >= memberSilent {
				out = append(out, Problem{ID: "member." + m.Machine, Area: "machines", Host: m.Machine, Subject: m.Machine,
					Message: "The daemon on " + m.Machine + " does not answer.", Route: "settings/machines"})
			}
		}
		return out
	}
}
