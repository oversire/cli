package poll

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// The words of Decision.Reader.
const (
	readerDaemon = "daemon"
	readerApp    = "app"
	readerNone   = "none"
)

const (
	// restartWait lets an old app renew its lease after a restart of the daemon.
	restartWait  = time.Minute
	currentEvery = 10 * time.Second
	handoverTick = 30 * time.Second // the wall clock can jump
	probeGood    = 10 * time.Minute
	probeFirst   = time.Minute
	probeAgain   = 10 * time.Minute
	probeLimit   = 30 * time.Second
)

// Decision tells who reads the vendors, and what stops the daemon from a take-over.
type Decision struct {
	Poll, Ready bool
	Reader      string
	Missing     []string
}

// HandoverConfig is what a Handover needs. All are necessary.
type HandoverConfig struct {
	Lease    func() (wire.Lease, bool) // (*lease.Book).Last; Until tells if it still holds
	IsHome   func() bool
	HasDocs  func() bool             // settings and catalog
	Current  func() bool             // (*vendors.Accounts).Current
	Accounts func() []vendors.Record // (*vendors.Accounts).List
	Plan     func() Plan
	Desk     Desk
	Run      func(ctx context.Context) error // the poller and the CI keepers
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
}

// check is the probe of one login.
type check struct {
	adapter provider.Provider
	running bool
	ok      bool
	fails   int
	next    time.Time // the next probe; a good one counts until then
	problem string
}

// Handover starts and stops the poller of the home daemon (OVERSIRE-1176).
type Handover struct {
	c    HandoverConfig
	wake chan struct{}

	mu      sync.Mutex
	polling bool
	ready   bool
	missing []string
	checks  map[string]*check

	// Only Run uses these.
	stop      func()
	holdUntil time.Time
	probes    sync.WaitGroup
}

func NewHandover(c HandoverConfig) *Handover {
	return &Handover{c: c, wake: make(chan struct{}, 1), checks: map[string]*check{}}
}

// Wake makes Run look again. It does not block, so a caller can hold a lock.
func (h *Handover) Wake() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// AppReads is true while the last lease holds and its holder reads the vendors itself.
func (h *Handover) AppReads() bool {
	l, ok := h.c.Lease()
	return ok && l.Reads != wire.ReadsDaemon && h.c.Now().Before(l.Until)
}

func (h *Handover) State() Decision {
	app := h.AppReads()
	h.mu.Lock()
	defer h.mu.Unlock()
	d := Decision{Poll: h.polling, Ready: h.polling || h.ready, Reader: readerNone, Missing: append([]string{}, h.missing...)}
	switch {
	case h.polling:
		d.Reader = readerDaemon
	case app:
		d.Reader = readerApp
	}
	return d
}

// Run starts and stops c.Run until ctx ends.
func (h *Handover) Run(ctx context.Context) error {
	h.holdUntil = h.c.Now().Add(restartWait)
	defer func() {
		h.stopPoll()
		h.probes.Wait()
	}()
	for ctx.Err() == nil {
		h.sleep(ctx, h.step(ctx))
	}
	return ctx.Err()
}

// sleep waits for d, a Wake or the end of ctx.
func (h *Handover) sleep(ctx context.Context, d time.Duration) {
	sleep, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-h.wake:
			cancel()
		case <-sleep.Done():
		}
	}()
	_ = h.c.Sleep(sleep, d) // an error is a wake or the end of ctx
	cancel()
	<-done
}

// step starts or stops the poller and gives the time until the next look.
func (h *Handover) step(ctx context.Context) time.Duration {
	now := h.c.Now()
	wait := handoverTick
	until := func(t time.Time) {
		if d := t.Sub(now); d > 0 {
			wait = min(wait, d)
		}
	}
	lease, leased := h.c.Lease()
	daemon := leased && lease.Reads == wire.ReadsDaemon
	app := h.AppReads()
	home := h.c.IsHome()
	if app || !home {
		h.stopPoll()
	}
	if app {
		until(lease.Until)
	}
	polling := h.stop != nil

	var missing []string
	ready := false
	docs := home && h.c.HasDocs()
	switch {
	case !home:
		missing = append(missing, "This machine is not home.")
	case !docs:
		missing = append(missing, "The settings and catalog docs are not there.")
	default:
		current := polling || h.c.Current()
		if !current {
			missing = append(missing, "The app did not send its accounts.")
			wait = min(wait, currentEvery)
		}
		problems := h.probe(ctx, polling, until)
		missing = append(missing, problems...)
		ready = current && len(problems) == 0
	}

	held := leased && !daemon && now.Before(h.holdUntil)
	if held {
		until(h.holdUntil)
	}
	h.mu.Lock()
	h.ready, h.missing = ready, missing
	h.mu.Unlock()
	// With reads=daemon the app reads nothing, so one bad account or no network must not stop all reads.
	if !polling && docs && !app && !held && (daemon || ready) {
		h.startPoll(ctx)
	}
	return wait
}

func (h *Handover) startPoll(ctx context.Context) {
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.c.Run(run) // it ends with the end of run
	}()
	h.stop = func() { cancel(); <-done }
	h.mu.Lock()
	defer h.mu.Unlock()
	h.polling = true
}

// stopPoll ends the poller and waits for its end.
func (h *Handover) stopPoll() {
	if h.stop == nil {
		return
	}
	h.stop()
	h.stop = nil
	h.mu.Lock()
	defer h.mu.Unlock()
	h.polling = false
}

// probe checks each login of the plan and gives a sentence for each one that is not good.
func (h *Handover) probe(ctx context.Context, polling bool, until func(time.Time)) (problems []string) {
	plan := h.c.Plan()
	logins := map[string]wire.AccountID{}
	for _, p := range plan.Projects {
		logins[p.Ref.Account.Provider+":"+p.Ref.Account.ID] = p.Ref.Account
	}
	// gh has one login for all GitHub accounts.
	if len(plan.Repos) > 0 {
		owner, _, _ := strings.Cut(plan.Repos[0].Path, "/")
		id := wire.AccountID{Provider: "github", ID: owner}
		records := h.c.Accounts()
		if i := slices.IndexFunc(records, func(r vendors.Record) bool { return repoFeed(r.Account.Provider) }); i >= 0 {
			id = records[i].Account
		}
		logins["github"] = id
	}
	for _, key := range slices.Sorted(maps.Keys(logins)) {
		id := logins[key]
		name := id.Provider + ":" + id.ID
		adapter, err := h.c.Desk.Provider(ctx, id)
		if errors.Is(err, vendors.ErrNoToken) {
			problems = append(problems, "No token for "+name+".")
			continue
		} else if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		now := h.c.Now()
		h.mu.Lock()
		c := h.checks[key]
		// Another adapter: the values or the token changed.
		if c == nil || c.adapter != adapter {
			c = &check{adapter: adapter}
			h.checks[key] = c
		}
		// While the daemon polls, a good login needs no more probes.
		good := c.ok && (polling || now.Before(c.next))
		if !c.running && !now.Before(c.next) && !(polling && c.ok) {
			c.running = true
			h.probes.Add(1)
			go h.runProbe(ctx, c, name)
		}
		switch {
		case good:
		case c.problem != "":
			problems = append(problems, c.problem)
		default:
			problems = append(problems, "The check of "+name+" did not end.")
		}
		until(c.next)
		h.mu.Unlock()
	}
	return problems
}

func (h *Handover) runProbe(ctx context.Context, c *check, name string) {
	defer h.probes.Done()
	limited, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	_, err := c.adapter.Probe(limited)

	h.mu.Lock()
	defer h.Wake()
	defer h.mu.Unlock()
	c.running, c.ok, c.problem = false, err == nil, ""
	wait := probeGood
	if err == nil {
		c.fails = 0
	} else {
		c.fails++
		wait = probeAgain
		if c.fails == 1 {
			wait = probeFirst
		}
		switch {
		case !errors.Is(err, provider.ErrUnauthorized):
			c.problem = fmt.Sprintf("The check of %s failed: %s.", name, strings.TrimSuffix(err.Error(), "."))
		case repoFeed(c.adapter.ID()):
			c.problem = "GitHub refused the login of gh."
		default:
			c.problem = name + " refused the token."
		}
	}
	c.next = h.c.Now().Add(wait)
}
