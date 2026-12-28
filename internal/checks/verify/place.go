package verify

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/fleet"
)

// Members is the group (fleet.Roster).
type Members interface {
	Members() []fleet.GroupMember
	MemberEndpoint(machine string) (base, token string, ok bool)
	Self() fleet.GroupMember
}

const (
	heavyMedian   = 60 * time.Second
	fullMedian    = 30 * time.Second // the tool median that makes a full suite heavy
	commandPasses = 3                // the passes of a command that give its own median
	heavySample   = 10
	seenWithin    = 5 * time.Minute
	loadTimeout   = time.Second
)

// handBackWait is how long a member that gave a run back gets no run of the same repo.
const handBackWait = 10 * time.Minute

// Placer picks the machine that runs a run.
type Placer struct {
	g       Members
	l       *Ledger
	peers   Peers
	clock   func() time.Time
	Timeout time.Duration // for each load call; 0 is one second

	mu    sync.Mutex
	backs map[string]handBack // by machine and repo
}

// handBack is the last time that a member gave a run of a repo back.
type handBack struct {
	at    time.Time
	fault string
}

// NoteHandBack records that a member gave a run of a repo back. Pick sends no run of that repo to it for 10 min.
func (p *Placer) NoteHandBack(machine, repo, fault string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.backs == nil {
		p.backs = map[string]handBack{}
	}
	p.backs[machine+"\x00"+repo] = handBack{at: p.clock(), fault: fault}
}

// gaveBack tells why a member gets no run of the repo: it gave one back in the last 10 min.
func (p *Placer) gaveBack(machine, repo string, now time.Time) (note string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, found := p.backs[machine+"\x00"+repo]
	if !found || now.Sub(h.at) >= handBackWait {
		return "", false
	}
	return fmt.Sprintf("gave back a run of %s %d min ago (%s)", repo, int(now.Sub(h.at).Minutes()), h.fault), true
}

func NewPlacer(g Members, l *Ledger, peers Peers, clock func() time.Time) *Placer {
	if clock == nil {
		clock = time.Now
	}
	return &Placer{g: g, l: l, peers: peers, clock: clock}
}

// Heavy is true for a run that was asked with --full. Else it is true when the median of the last 10 passes of the same command is 60 s or more.
// A command with fewer than 3 passes uses the median of the repo and tool. A full suite (see fullSuite) is heavy from 30 s.
func (p *Placer) Heavy(ctx context.Context, in Input, full bool) bool {
	if full {
		return true
	}
	if d, err := p.l.PassDurationsFor(ctx, in.Repo, joinArgv(in.Argv), heavySample); err == nil && len(d) >= commandPasses {
		return time.Duration(median(d))*time.Millisecond >= heavyMedian
	}
	tool, _ := shellcmd.Describe(in.Argv)
	d, err := p.l.PassDurations(ctx, in.Repo, tool, heavySample)
	if err != nil {
		return false
	}
	m := time.Duration(median(d)) * time.Millisecond
	return m >= heavyMedian || m >= fullMedian && fullSuite(in.Argv)
}

// fullSuite tells if a command runs all tests. Go has a `...` package. Swift has no --filter or --skip.
// Other known test commands have no argument after the tool words. A flag value counts as an argument, so the answer is false then.
func fullSuite(argv []string) bool {
	tool, _ := shellcmd.Describe(argv)
	if len(argv) == 0 || leavesProduct(argv) {
		return false
	}
	args := argv[1:]
	switch tool {
	case "go test", "go vet", "go build":
		return slices.ContainsFunc(args, func(a string) bool { return strings.HasSuffix(a, "...") })
	case "swift test":
		return !slices.ContainsFunc(args, func(a string) bool {
			return a == "--filter" || a == "--skip" || strings.HasPrefix(a, "--filter=") || strings.HasPrefix(a, "--skip=")
		})
	}
	if _, ok := shellcmd.Action(path.Base(argv[0]), args); !ok {
		return false
	}
	// Describe gives "<program> <action>" or the program alone.
	skip := len(strings.Fields(tool)) - 1
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-"):
		case skip > 0:
			skip--
		default:
			return false
		}
	}
	return true
}

type candidate struct {
	machine string
	load    checks.VerifyLoad
	install []checks.VerifyToolchain
}

// Choice is the result of Pick. An empty Machine means the run stays here.
// Here is true when this machine is the pick by the order. Why tells, for each member, why it did not fit.
type Choice struct {
	Machine string
	Here    bool
	Why     string
	Install []checks.VerifyToolchain // the pins that the machine installs before the run
}

const maxWhy = 400

// loads holds the answers to the load calls of one pass, by machine.
type loads map[string]loadAnswer

type loadAnswer struct {
	load *checks.VerifyLoad // nil: the call failed
	note string
}

// ShouldPlace tells if a run goes through Pick. The place none keeps all runs here. The place all sends each run through Pick.
// The place heavy (the default) sends only a heavy run.
func (p *Placer) ShouldPlace(ctx context.Context, place checks.VerifyPlace, in Input, full bool) bool {
	switch place {
	case checks.VerifyPlaceNone:
		return false
	case checks.VerifyPlaceAll:
		return true
	}
	return p.Heavy(ctx, in, full)
}

// Pick gives the machine for a run. The order of the group sets the rank: this machine is a candidate at its own place, when it is in the order.
// A member that is not in the order ranks after the listed machines, by warm, free slots and name.
// A member must run the same oversire version as this machine.
// A member must take runs, have a free slot and have the toolchains of the key.
// A run with linked repos stays here when slotLayout refuses the links. Then Why is its text.
// When no member fits, Machine is empty and the run stays here.
// seen gives the answers of earlier calls and gets each new one. nil: no memory.
func (p *Placer) Pick(ctx context.Context, in Input, order []string, self checks.VerifyLoad, seen loads) Choice {
	id := p.g.Self()
	me := id.Machine
	var others []fleet.GroupMember
	for _, m := range p.g.Members() {
		if m.Machine != me {
			others = append(others, m)
		}
	}
	if len(others) == 0 {
		return Choice{}
	}
	if len(in.Linked) > 0 {
		if _, err := slotLayout(in.Root, in.Linked); err != nil {
			return Choice{Why: err.Error()}
		}
	}
	listed := listedMachines(order, me, others)
	meAt := slices.Index(listed, me)
	meFree := self.Slots-self.Running-self.Queued > 0
	// A member that ranks after a free machine never gets the run, so it gets no load call.
	ask := func(m string) bool {
		return meAt < 0 || !meFree || slices.Index(listed, m) >= 0 && slices.Index(listed, m) < meAt
	}
	got, notes := p.askLoads(ctx, others, ask, id.Version, in.Repo, seen)
	cands := map[string]candidate{}
	note := map[string]string{}
	for i, l := range got {
		name := others[i].Machine
		if l != nil {
			why, install := misfit(*l, in.Toolchains)
			if notes[i] = why; why == "" {
				cands[name] = candidate{name, *l, install}
			}
		}
		note[name] = notes[i]
	}
	return choose(me, meFree, in.Repo, listed, others, cands, note)
}

// listedMachines gives the machines of the order that are in the group, each one time.
func listedMachines(order []string, me string, others []fleet.GroupMember) []string {
	var listed []string
	for _, n := range order {
		inGroup := n == me || slices.ContainsFunc(others, func(m fleet.GroupMember) bool { return m.Machine == n })
		if inGroup && !slices.Contains(listed, n) {
			listed = append(listed, n)
		}
	}
	return listed
}

// askLoads asks each member that ask names for its load, at the same time. For a member with no load, the note tells why.
func (p *Placer) askLoads(ctx context.Context, others []fleet.GroupMember, ask func(string) bool, mine, repo string, seen loads) ([]*checks.VerifyLoad, []string) {
	now := p.clock()
	got := make([]*checks.VerifyLoad, len(others))
	notes := make([]string, len(others))
	var asked []int
	var wg sync.WaitGroup
	for i, m := range others {
		switch {
		case !ask(m.Machine):
			continue
		case m.Version != mine:
			notes[i] = versionNote(m.Version, mine)
			continue
		case m.LastSeen == nil || now.Sub(*m.LastSeen) > seenWithin:
			notes[i] = "not seen for 5 min"
			continue
		}
		if note, back := p.gaveBack(m.Machine, repo, now); back {
			notes[i] = note
			continue
		}
		if a, ok := seen[m.Machine]; ok {
			got[i], notes[i] = a.load, a.note
			continue
		}
		asked = append(asked, i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], notes[i] = p.load(ctx, m.Machine)
		}()
	}
	wg.Wait()
	if seen != nil {
		for _, i := range asked {
			seen[others[i].Machine] = loadAnswer{got[i], notes[i]}
		}
	}
	return got, notes
}

// misfit tells why a member with the load l cannot take a run with the toolchains want. "" means that it can; then
// install gives the pins that it installs first.
func misfit(l checks.VerifyLoad, want []checks.VerifyToolchain) (why string, install []checks.VerifyToolchain) {
	missing, install := missingToolchains(l.Toolchains, want, l.Installs)
	switch {
	case !l.TakeRemote:
		return "does not take runs", nil
	case l.Refuses != "":
		return l.Refuses, nil
	case l.Slots-l.Running-l.Queued <= 0:
		return "no free slot", nil
	case len(missing) > 0:
		return "the toolchain differs: " + toolchainList(missing), nil
	}
	return "", install
}

// choose gives the machine by the order of the group, then the best member that is not in it.
func choose(me string, meFree bool, repo string, listed []string, others []fleet.GroupMember, cands map[string]candidate, note map[string]string) Choice {
	var why []string
	addNote := func(m string) {
		if note[m] != "" {
			why = append(why, m+": "+note[m])
		}
	}
	for _, n := range listed {
		switch c, fit := cands[n]; {
		case n == me && meFree:
			return Choice{Here: true, Why: clip(why)}
		case n == me:
			why = append(why, me+": no free slot")
		case fit:
			return Choice{Machine: n, Install: c.install}
		default:
			addNote(n)
		}
	}
	var rest []candidate
	for _, m := range others {
		if slices.Contains(listed, m.Machine) {
			continue
		}
		if c, ok := cands[m.Machine]; ok {
			rest = append(rest, c)
		}
		addNote(m.Machine)
	}
	if len(rest) == 0 {
		return Choice{Why: clip(why)}
	}
	warm := func(c candidate) bool { return slices.Contains(c.load.Warm, repo) }
	free := func(c candidate) int { return c.load.Slots - c.load.Running - c.load.Queued }
	slices.SortFunc(rest, func(a, b candidate) int {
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
	return Choice{Machine: rest[0].machine, Install: rest[0].install}
}

// versionNote tells why a member with another oversire version gets no run.
func versionNote(theirs, mine string) string {
	switch {
	case theirs == "":
		return "runs an oversire before 0.2.2"
	case app.Newer(mine, theirs):
		return "is updating (runs " + theirs + ", needs " + mine + ")"
	case app.Newer(theirs, mine):
		return "runs a newer oversire (" + theirs + ", this machine " + mine + ")"
	}
	return "runs oversire " + theirs + ", this machine " + mine
}

// clip joins the notes and cuts the text at maxWhy characters.
func clip(notes []string) string {
	w := strings.Join(notes, "; ")
	if r := []rune(w); len(r) > maxWhy {
		w = string(r[:maxWhy-3]) + "..."
	}
	return w
}

// load asks one member for its load. A member that has no route or does not answer in time gives nil and a note.
func (p *Placer) load(ctx context.Context, machine string) (*checks.VerifyLoad, string) {
	base, token, ok := p.g.MemberEndpoint(machine)
	if !ok {
		return nil, "no address"
	}
	ctx, cancel := context.WithTimeout(ctx, cmpDuration(p.Timeout, loadTimeout))
	defer cancel()
	var l checks.VerifyLoad
	if _, err := doJSON(ctx, p.peers, "GET", base+"/v1/verify/load", nil, token, nil, &l); err != nil {
		return nil, "no answer to the load call"
	}
	return &l, ""
}

// missingToolchains gives the toolchains of the key that the machine does not have. The package manager is not a machine toolchain.
// A mise pin or a settings pin needs the same installed version. A Go pin needs a go: GOTOOLCHAIN makes the go command download the pin in the run.
// Other toolchains need an equal name and version.
// A pin that is not there, and that a manager in installs can install, is in install and not in missing: mise installs a mise pin and a settings pin, go a Go pin.
// An Xcode pin is never installable.
func missingToolchains(have, want []checks.VerifyToolchain, installs []string) (missing, install []checks.VerifyToolchain) {
	for _, w := range want {
		switch {
		case w.Name == "packageManager" || covers(have, w):
		case isMisePin(w) && slices.Contains(installs, "mise"),
			w.Name == "go" && (w.Source == "go.mod" || w.Source == "go.work") && slices.Contains(installs, "go"):
			install = append(install, w)
		default:
			missing = append(missing, w)
		}
	}
	return missing, install
}

func covers(have []checks.VerifyToolchain, w checks.VerifyToolchain) bool {
	return slices.ContainsFunc(have, func(h checks.VerifyToolchain) bool {
		switch {
		case w.Name == "daemon" && !strings.Contains(w.Version, "/"): // a system list
			goos, _, _ := strings.Cut(h.Version, "/")
			return h.Name == w.Name && slices.Contains(strings.Split(w.Version, ","), checks.VerifyOSName(goos))
		case isMisePin(w):
			return h.Source == miseSource && h.Name == w.Name && h.Version == w.Version
		case w.Name == "go" && (w.Source == "go.mod" || w.Source == "go.work"):
			return h.Name == "go" && h.Version != "missing" && h.Version != "unknown"
		}
		return h.Name == w.Name && h.Version == w.Version
	})
}

// toolchainList names each toolchain as "<name> <version> (<source>)". A toolchain with no source has no suffix.
func toolchainList(ts []checks.VerifyToolchain) string {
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
