package verify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const (
	outboxBatch = 50
	outboxIdle  = 30 * time.Second
	outboxMin   = 2 * time.Second
	outboxMax   = 5 * time.Minute
)

// Outbox sends the runs that home does not have yet. It is for runs made while home was offline.
type Outbox struct {
	l    *Ledger
	home *HomeClient
	log  *slog.Logger
	poke chan struct{}
	wait time.Duration // the next wait after a failure
}

func NewOutbox(l *Ledger, home *HomeClient, log *slog.Logger) *Outbox {
	if log == nil {
		log = slog.Default()
	}
	return &Outbox{l: l, home: home, log: log, poke: make(chan struct{}, 1), wait: outboxMin}
}

// Poke wakes Run.
func (o *Outbox) Poke() {
	select {
	case o.poke <- struct{}{}:
	default:
	}
}

// Flush puts each unsynced run to home, 50 at a time. On home it does nothing.
func (o *Outbox) Flush(ctx context.Context) (int, error) {
	if o.home.IsHome() {
		return 0, nil
	}
	sent := 0
	for {
		runs, err := o.l.Pending(ctx, outboxBatch)
		if err != nil || len(runs) == 0 {
			return sent, err
		}
		done := 0
		for _, r := range runs {
			err := o.home.Put(ctx, r)
			var he *checks.HomeError
			switch {
			case err == nil:
			case errors.As(err, &he) && he.Status >= 400 && he.Status < 500 && he.Status != statusNotFound && he.Status != statusRequestTimeout:
				// Home refuses this record for good: drop it from the outbox.
				o.log.WarnContext(ctx, "verify: home refused a run", "run", r.ID, "err", err)
			default:
				return sent, err
			}
			if err := o.l.MarkSynced(ctx, r); err != nil {
				return sent, err
			}
			done++
		}
		sent += done
	}
}

// step gives the wait before the next try: the idle time after a success, else the backoff, which doubles up to 5 min.
func (o *Outbox) step(err error) time.Duration {
	if err == nil {
		o.wait = outboxMin
		return outboxIdle
	}
	d := o.wait
	o.wait = min(o.wait*2, outboxMax)
	return d
}

// Run sends the outbox after each poke and every 30 s.
func (o *Outbox) Run(ctx context.Context) error {
	for {
		_, err := o.Flush(ctx)
		if err != nil {
			o.log.DebugContext(ctx, "verify: outbox", "err", err)
		}
		t := time.NewTimer(o.step(err))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-o.poke:
			t.Stop()
		case <-t.C:
		}
	}
}
