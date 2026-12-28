package alerts

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
)

// Local lists the sessions of this machine (session.Book).
type Local interface {
	All() []session.DaemonSession
}

// Members gives the endpoints of the other machines of the group (fleet.Roster).
type Members interface {
	MemberEndpoint(machine string) (base, token string, ok bool)
	Self() fleet.GroupMember
}

// MachineCheck is the result for one machine. At is the time of the last good check.
// Alive is nil when the machine is not reachable.
type MachineCheck struct {
	Alive     map[string]bool
	At        time.Time
	Reachable bool
}

// Checker lists the sessions of the machines that have open waits.
type Checker struct {
	local   Local
	members Members
	list    func(ctx context.Context, base, token string) ([]session.DaemonSession, error)
	now     func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

// NewChecker makes the checker. list reads the live sessions of a member (server.MemberSessions).
func NewChecker(local Local, members Members, list func(ctx context.Context, base, token string) ([]session.DaemonSession, error),
	now func() time.Time) *Checker {
	return &Checker{local: local, members: members, list: list, now: now, last: map[string]time.Time{}}
}

// Check lists the sessions of each machine. A session is alive when its Key or its ID is in the list.
func (c *Checker) Check(ctx context.Context, machines []string) map[string]MachineCheck {
	self := c.members.Self().Machine
	out := map[string]MachineCheck{}
	for _, m := range machines {
		var list []session.DaemonSession
		var err error
		if m == self {
			list = c.local.All()
		} else {
			list, err = c.remote(ctx, m)
		}
		c.mu.Lock()
		if err != nil {
			out[m] = MachineCheck{At: c.last[m]}
			c.mu.Unlock()
			continue
		}
		now := c.now()
		c.last[m] = now
		c.mu.Unlock()
		alive := map[string]bool{}
		for _, s := range list {
			alive[s.ID] = true
			if s.Key != "" {
				alive[s.Key] = true
			}
		}
		out[m] = MachineCheck{Alive: alive, At: now, Reachable: true}
	}
	return out
}

func (c *Checker) remote(ctx context.Context, machine string) ([]session.DaemonSession, error) {
	base, token, ok := c.members.MemberEndpoint(machine)
	if !ok {
		return nil, fmt.Errorf("alerts: no endpoint for %s", machine)
	}
	return c.list(ctx, base, token)
}
