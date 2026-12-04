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
	install []wire.VerifyToolchain
}

// Choice is the result of Pick. An empty Machine means the run stays here. Why tells, for each member, why it did not fit.
type Choice struct {
	Machine string
	Why     string
	Install []wire.VerifyToolchain // the pins that the machine installs before the run
}

const maxWhy = 400

// Pick gives the machine for a heavy run. When no member can take it, Machine is empty and the run stays here.
// A member must take runs, have a free slot and have the toolchains of the key. A run with linked repos stays here: the links are paths of this machine.
func (p *Placer) Pick(ctx context.Context, in Input) Choice {
	self, now := p.g.Self().Machine, p.clock()
	var others []wire.GroupMember
	for _, m := range p.g.Members() {
		if m.Machine != self {
			others = append(others, m)
		}
	}
	if len(others) == 0 {
		return Choice{}
	}
	if len(in.Links) > 0 {
		return Choice{Why: "The run has linked repos."}
	}
	loads := make([]*wire.VerifyLoad, len(others))
	notes := make([]string, len(others))
	var wg sync.WaitGroup
	for i, m := range others {
		if m.LastSeen == nil || now.Sub(*m.LastSeen) > seenWithin {
			notes[i] = "not seen for 5 min"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			loads[i], notes[i] = p.load(ctx, m.Machine)
		}()
	}
	wg.Wait()
	var cands []candidate
	var why []string
	for i, l := range loads {
		if l != nil {
			missing, install := missingToolchains(l.Toolchains, in.Toolchains, l.Installs)
			switch {
			case !l.TakeRemote:
				notes[i] = "does not take runs"
			case l.Slots-l.Running-l.Queued <= 0:
				notes[i] = "no free slot"
			case len(missing) > 0:
				notes[i] = "the toolchain differs: " + toolchainList(missing)
			default:
				cands = append(cands, candidate{others[i].Machine, *l, install})
			}
		}
		if notes[i] != "" {
			why = append(why, others[i].Machine+": "+notes[i])
		}
	}
	if len(cands) == 0 {
		w := strings.Join(why, "; ")
		if r := []rune(w); len(r) > maxWhy {
			w = string(r[:maxWhy-3]) + "..."
		}
		return Choice{Why: w}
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
	return Choice{Machine: cands[0].machine, Install: cands[0].install}
}

// load asks one member for its load. A member that has no route or does not answer in time gives nil and a note.
func (p *Placer) load(ctx context.Context, machine string) (*wire.VerifyLoad, string) {
	base, token, ok := p.g.MemberEndpoint(machine)
	if !ok {
		return nil, "no address"
	}
	ctx, cancel := context.WithTimeout(ctx, cmpDuration(p.Timeout, loadTimeout))
	defer cancel()
	var l wire.VerifyLoad
	if _, err := doJSON(ctx, p.client, http.MethodGet, base+"/v1/verify/load", nil, token, false, nil, &l); err != nil {
		return nil, "no answer to the load call"
	}
	return &l, ""
}

// missingToolchains gives the toolchains of the key that the machine does not have. The package manager is not a machine toolchain.
// A mise pin needs the same installed version. A Go pin needs a go: GOTOOLCHAIN makes the go command download the pin in the run.
// Other toolchains need an equal name and version.
// A pin that is not there, and that a manager in installs can install, is in install and not in missing: mise installs a mise pin, go a Go pin.
// An Xcode pin is never installable.
func missingToolchains(have, want []wire.VerifyToolchain, installs []string) (missing, install []wire.VerifyToolchain) {
	for _, w := range want {
		switch {
		case w.Name == "packageManager" || covers(have, w):
		case w.Source == miseSource && slices.Contains(installs, "mise"),
			w.Name == "go" && (w.Source == "go.mod" || w.Source == "go.work") && slices.Contains(installs, "go"):
			install = append(install, w)
		default:
			missing = append(missing, w)
		}
	}
	return missing, install
}

func covers(have []wire.VerifyToolchain, w wire.VerifyToolchain) bool {
	return slices.ContainsFunc(have, func(h wire.VerifyToolchain) bool {
		switch {
		case w.Source == miseSource:
			return h == w
		case w.Name == "go" && (w.Source == "go.mod" || w.Source == "go.work"):
			return h.Name == "go" && h.Version != "missing" && h.Version != "unknown"
		}
		return h.Name == w.Name && h.Version == w.Version
	})
}

// toolchainList names each toolchain as "<name> <version> (<source>)". A toolchain with no source has no suffix.
func toolchainList(ts []wire.VerifyToolchain) string {
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = t.Name + " " + t.Version
		if t.Source != "" {
			parts[i] += " (" + t.Source + ")"
		}
	}
	return strings.Join(parts, ", ")
}

// Endpoint gives the base URL and the token of a member.
func (p *Placer) Endpoint(machine string) (base, token string, ok bool) {
	return p.g.MemberEndpoint(machine)
}
