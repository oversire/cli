package poll

import (
	"context"
	"errors"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// The words of VendorAccountRow.Live.
const (
	liveOff        = "off"
	liveConnecting = "connecting"
	liveUp         = "live"
	liveRetrying   = "retrying"
	liveStopped    = "stopped"
)

const (
	// signalWait lets the mark of the app arrive before the read.
	signalWait   = 3 * time.Second
	firstRetry   = time.Second
	maxRetry     = time.Minute
	offlineRetry = 5 * time.Second
)

// liveFeed is the stream of one tracker account. state "": the tracker has none, or it is not known yet.
type liveFeed struct {
	cancel context.CancelFunc
	state  string
	lastID string
}

// Live gives the state of the live feed of an account, or "".
func (p *Poller) Live(id wire.AccountID) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.liveState(id)
}

func (p *Poller) liveState(id wire.AccountID) string {
	if f := p.live[id]; f != nil && p.ctx != nil {
		return f.state
	}
	return ""
}

// startLive follows the live feed of an account, when its tracker has one. The caller holds mu.
func (p *Poller) startLive(id wire.AccountID) {
	ctx, cancel := context.WithCancel(p.ctx)
	f := &liveFeed{cancel: cancel}
	p.live[id] = f
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.stream(ctx, id, f)
	}()
}

func (p *Poller) setLive(f *liveFeed, state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f.state = state
}

// stream connects again and again, until ctx ends or the vendor refuses the feed.
func (p *Poller) stream(ctx context.Context, id wire.AccountID, f *liveFeed) {
	retry := firstRetry
	known := false // the tracker has a live feed
	for ctx.Err() == nil {
		if !p.c.Online() {
			if known {
				p.setLive(f, liveOff)
			}
			_ = p.c.Sleep(ctx, offlineRetry)
			continue
		}
		adapter, err := p.c.Desk.Provider(ctx, id)
		if err == nil {
			feeder, ok := adapter.(provider.LiveFeeder)
			if !ok {
				return
			}
			if !known {
				known = true
				p.addPoll(id, adapter)
			}
			var up bool
			up, err = p.connect(ctx, id, f, feeder)
			if up {
				retry = firstRetry
				p.down(id)
			}
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, provider.ErrForbidden) || errors.Is(err, provider.ErrNotFound) ||
			errors.Is(err, provider.ErrUnsupported) || errors.Is(err, provider.ErrUnauthorized) {
			if known {
				p.setLive(f, liveStopped)
			}
			if errors.Is(err, provider.ErrUnauthorized) {
				p.mu.Lock()
				a := p.account(id)
				a.stopped, a.err = true, err.Error()
				p.mu.Unlock()
			}
			return
		}
		if known {
			p.setLive(f, liveRetrying)
		}
		_ = p.c.Sleep(ctx, retry)
		retry = min(2*retry, maxRetry)
	}
}

// connect follows one connection. It cuts a stream that is silent for too long. up: the stream gave a signal.
func (p *Poller) connect(ctx context.Context, id wire.AccountID, f *liveFeed, feeder provider.LiveFeeder) (up bool, err error) {
	p.mu.Lock()
	f.state = liveConnecting
	lastID := f.lastID
	p.mu.Unlock()
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	silence := feeder.LiveFeedTimeout()
	watchdog := time.AfterFunc(silence, cancel) // the connect counts too
	defer watchdog.Stop()
	err = feeder.LiveFeed(cut, lastID, func(s provider.LiveSignal) {
		watchdog.Reset(silence)
		p.mu.Lock()
		defer p.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if s.ID != "" {
			f.lastID = s.ID
		}
		first := !up
		up, f.state = true, liveUp
		j := p.jobs[jobKeyPoll(id)]
		if j == nil {
			return
		}
		if first && !j.due.IsZero() {
			j.due = time.Time{} // the poll of the down stream
		}
		if s.Kind == provider.LiveResync {
			j.resync = true
		}
		if first || s.Kind != provider.LiveAlive {
			j.request(p.now().Add(signalWait))
			p.wake()
		}
	})
	return up, err
}

// addPoll adds the poll job of an account with a live feed. Its projects are read at once: the gap has no events.
func (p *Poller) addPoll(id wire.AccountID, adapter provider.Provider) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := jobKeyPoll(id)
	if p.jobs[key] != nil {
		return
	}
	j := &job{kind: pollJob, account: id, pace: newSchedule(adapter.PollPolicy(), p.now)}
	p.jobs[key] = j
	j.request(p.now().Add(time.Minute)) // the first signal asks sooner
	for _, pr := range p.jobs {
		if pr.kind == projectJob && pr.account == id && !pr.running && pr.due.Sub(p.now()) > startSpread {
			pr.due = p.now()
		}
	}
	p.wake()
}

// down polls again while the stream is down, and reads the projects at the tracker pace.
func (p *Poller) down(id wire.AccountID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range p.jobs {
		switch {
		case j.account != id:
		case j.kind == pollJob:
			j.request(p.now().Add(time.Minute))
		case j.kind == projectJob:
			j.request(p.now().Add(p.plan.TrackerEvery))
		}
	}
	p.wake()
}
