package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

const checkTimeout = 10 * time.Second

// Local lists the sessions of this machine (sessions.Book).
type Local interface {
	All() []wire.DaemonSession
}

// Members gives the endpoints of the other machines of the group (group.Store).
type Members interface {
	MemberEndpoint(machine string) (base, token string, ok bool)
	Self() wire.GroupMember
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
	http    events.Doer
	now     func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

func NewChecker(local Local, members Members, client events.Doer, now func() time.Time) *Checker {
	if client == nil {
		client = &http.Client{Timeout: checkTimeout}
	}
	return &Checker{local: local, members: members, http: client, now: now, last: map[string]time.Time{}}
}

// Check lists the sessions of each machine. A session is alive when its Key or its ID is in the list.
func (c *Checker) Check(ctx context.Context, machines []string) map[string]MachineCheck {
	self := c.members.Self().Machine
	out := map[string]MachineCheck{}
	for _, m := range machines {
		var list []wire.DaemonSession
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

func (c *Checker) remote(ctx context.Context, machine string) ([]wire.DaemonSession, error) {
	base, token, ok := c.members.MemberEndpoint(machine)
	if !ok {
		return nil, fmt.Errorf("alerts: no endpoint for %s", machine)
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/sessions", nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("alerts: %s answered %d", machine, resp.StatusCode)
	}
	var page wire.DaemonSessionsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, err
	}
	return page.Sessions, nil
}
