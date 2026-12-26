package vendors

import (
	"context"
	"errors"
	"time"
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
	// liveEvery is the least time between the reads of a feed while the live feed is up.
	liveEvery = 30 * time.Minute
	// downEvery is the least time between the reads of the change feed while the live feed is down.
	downEvery = time.Minute
)

// liveFeed is the stream of one account. state "": the vendor has none, or it is not known yet.
type liveFeed struct {
	cancel context.CancelFunc
	state  string
	lastID string
}

// Live gives the state of the live feed of an account, or "".
func (p *Poller) Live(id AccountID) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.liveState(id)
}

func (p *Poller) liveState(id AccountID) string {
	if f := p.live[id]; f != nil && p.base != nil {
		return f.state
	}
	return ""
}

// startLive follows the live feed of an account, when its vendor has one. The caller holds mu, and Run runs.
func (p *Poller) startLive(id AccountID) {
	ctx, cancel := context.WithCancel(p.base())
	f := &liveFeed{cancel: cancel}
	p.live[id] = f
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.stream(ctx, id, f)
	}()
}

// reconnect starts a stopped live feed again. The caller holds mu, and Run runs.
func (p *Poller) reconnect(id AccountID) {
	if f := p.live[id]; f != nil && f.state == liveStopped {
		delete(p.live, id)
		p.startLive(id)
	}
}

func (p *Poller) setLive(f *liveFeed, state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f.state = state
}

// stream connects again and again, until ctx ends or the vendor refuses the feed.
func (p *Poller) stream(ctx context.Context, id AccountID, f *liveFeed) {
	retry := firstRetry
	known := false // the vendor has a live feed
	for ctx.Err() == nil {
		if !p.o.Online() {
			if known {
				p.setLive(f, liveOff)
			}
			_ = p.o.Sleep(ctx, offlineRetry) // an error is the end of ctx
			continue
		}
		var up bool
		adapter, err := p.o.Desk.Provider(ctx, id)
		if err == nil {
			feeder, ok := adapter.(LiveFeeder)
			if !ok {
				return
			}
			if !known {
				known = true
				p.addPoll(id, adapter)
			}
			up, err = p.connect(ctx, id, f, feeder)
		}
		if up {
			retry = firstRetry
			p.down(id)
		}
		if ctx.Err() != nil {
			return
		}
		if refused(err) {
			p.refuse(id, f, known, err)
			return
		}
		if known {
			p.setLive(f, liveRetrying)
		}
		_ = p.o.Sleep(ctx, retry) // an error is the end of ctx
		retry = min(2*retry, maxRetry)
	}
}

// refused tells that a new connect gives the same answer.
func refused(err error) bool {
	return errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrUnsupported) || errors.Is(err, ErrUnauthorized)
}

// refuse stops the live feed. A refused token stops the reads of the account too.
func (p *Poller) refuse(id AccountID, f *liveFeed, known bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if known {
		f.state = liveStopped
	}
	if errors.Is(err, ErrUnauthorized) {
		a := p.account(id)
		a.stopped, a.err = true, err.Error()
	}
}

// connect follows one connection. It cuts a stream that is silent for too long. up: the stream gave a signal.
func (p *Poller) connect(ctx context.Context, id AccountID, f *liveFeed, feeder LiveFeeder) (up bool, err error) {
	p.mu.Lock()
	f.state = liveConnecting
	lastID := f.lastID
	p.mu.Unlock()
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	silence := feeder.LiveFeedTimeout()
	watchdog := time.AfterFunc(silence, cancel) // the connect counts too
	defer watchdog.Stop()
	err = feeder.LiveFeed(cut, lastID, func(s LiveSignal) {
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
		p.signal(id, s.Kind, first)
	})
	return up, err
}

// signal asks for a read of the change feed. The caller holds mu.
func (p *Poller) signal(id AccountID, kind LiveKind, first bool) {
	j := p.changeFeed(id)
	if j == nil {
		return
	}
	if first && !j.due.IsZero() {
		j.due = time.Time{} // the poll of the down stream
	}
	if kind == LiveResync {
		j.resync = true
	}
	if first || kind != LiveAlive {
		j.request(p.now().Add(signalWait))
		p.wake()
	}
}

// changeFeed gives the job of the change feed of an account, or nil. The caller holds mu.
func (p *Poller) changeFeed(id AccountID) *feedJob {
	if s := p.streams[id]; s != nil {
		return p.jobs[s.feed.Key]
	}
	return nil
}

// addPoll adds the job of the change feed of an account with a live feed. Its other feeds are read at once: the gap
// has no events.
func (p *Poller) addPoll(id AccountID, adapter Adapter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.streams[id]
	if s == nil || p.jobs[s.feed.Key] != nil {
		return
	}
	j := &feedJob{feed: s.feed, source: s.source, pace: newSchedule(adapter.PollPolicy(), p.now)}
	p.jobs[s.feed.Key] = j
	j.request(p.now().Add(downEvery)) // the first signal asks sooner
	for _, o := range p.jobs {
		if o.feed.Every > 0 && o.feed.Account == id && !o.running && o.due.Sub(p.now()) > startSpread {
			o.due = p.now()
		}
	}
	p.wake()
}

// down polls again while the stream is down, and reads the other feeds at their own pace.
func (p *Poller) down(id AccountID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range p.jobs {
		switch {
		case j.feed.Account != id:
		case j.feed.Stream:
			j.request(p.now().Add(downEvery))
		case j.feed.Every > 0:
			j.request(p.now().Add(j.feed.Every))
		}
	}
	p.wake()
}
