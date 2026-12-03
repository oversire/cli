package verify

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

// Members is the group (group.Store).
type Members interface {
	Members() []wire.GroupMember
	MemberEndpoint(machine string) (base, token string, ok bool)
	Self() wire.GroupMember
}

const (
	heavyMedian  = 60 * time.Second
	heavySample  = 10
	seenWithin   = 5 * time.Minute
	loadTimeout  = time.Second
	loadMaxReply = 1 << 20
)

// Placer picks the machine that runs a heavy run.
type Placer struct {
	g       Members
	l       *Ledger
	client  *http.Client
	clock   func() time.Time
	Timeout time.Duration // for each load call; 0 is one second
}

func NewPlacer(g Members, l *Ledger, client *http.Client, clock func() time.Time) *Placer {
	if clock == nil {
		clock = time.Now
	}
	return &Placer{g: g, l: l, client: client, clock: clock}
}

// Heavy is true for a run that was asked with --full, or when the median of the last 10 passes of the repo and tool is 60 s or more.
func (p *Placer) Heavy(ctx context.Context, in Input, full bool) bool {
	if full {
		return true
	}
	tool, _ := Describe(in.Argv)
	d, err := p.l.PassDurations(ctx, in.Repo, tool, heavySample)
	return err == nil && time.Duration(median(d))*time.Millisecond >= heavyMedian
}

type candidate struct {
	machine string
	load    wire.VerifyLoad
}

// Pick gives the machine for a heavy run. ok is false when no member can take it; the run then stays here.
// A member must take runs, have a free slot and have the toolchains of the key. A run with linked repos stays here: the links are paths of this machine.
func (p *Placer) Pick(ctx context.Context, in Input) (machine string, ok bool) {
	if len(in.Links) > 0 {
		return "", false
	}
	self, now := p.g.Self().Machine, p.clock()
	var names []string
	for _, m := range p.g.Members() {
		if m.Machine != self && m.LastSeen != nil && now.Sub(*m.LastSeen) <= seenWithin {
			names = append(names, m.Machine)
		}
	}
	loads := make([]*wire.VerifyLoad, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			loads[i] = p.load(ctx, n)
		}()
	}
	wg.Wait()
	var cands []candidate
	for i, l := range loads {
		if l != nil && l.TakeRemote && l.Slots-l.Running-l.Queued > 0 && hasToolchains(l.Toolchains, in.Toolchains) {
			cands = append(cands, candidate{names[i], *l})
		}
	}
	if len(cands) == 0 {
		return "", false
	}
	warm := func(c candidate) bool { return slices.Contains(c.load.Warm, in.Repo) }
	free := func(c candidate) int { return c.load.Slots - c.load.Running - c.load.Queued }
	slices.SortFunc(cands, func(a, b candidate) int {
		switch {
		case warm(a) != warm(b):
			if warm(a) {
				return -1
			}
			return 1
		case free(a) != free(b):
			return free(b) - free(a)
		}
		return strings.Compare(a.machine, b.machine)
	})
	return cands[0].machine, true
}

// load asks one member for its load. A member that does not answer in time, or has no route, gives nil.
func (p *Placer) load(ctx context.Context, machine string) *wire.VerifyLoad {
	base, token, ok := p.g.MemberEndpoint(machine)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, cmpDuration(p.Timeout, loadTimeout))
	defer cancel()
	var l wire.VerifyLoad
	if _, err := doJSON(ctx, p.client, http.MethodGet, base+"/v1/verify/load", nil, token, false, nil, &l); err != nil {
		return nil
	}
	return &l
}

// hasToolchains is true when each toolchain of the key is on the machine. The package manager is not a machine toolchain.
func hasToolchains(have, want []wire.VerifyToolchain) bool {
	for _, w := range want {
		if w.Name != "packageManager" && !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// Endpoint gives the base URL and the token of a member.
func (p *Placer) Endpoint(machine string) (base, token string, ok bool) {
	return p.g.MemberEndpoint(machine)
}
