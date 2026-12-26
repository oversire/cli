package vendors

import (
	"errors"
	"math/rand/v2"
	"time"
)

// Mode tells how busy a feed is. It sets the base interval of its reads.
type Mode int

const (
	ModeActive Mode = iota // a run is in progress, or a session waits
	ModeNormal             // activity in the last 24 hours
	ModeQuiet
	ModeSafety // the cloud reports the changes
)

const (
	firstBackoff = 30 * time.Second
	maxBackoff   = 10 * time.Minute
	missingStop  = time.Hour
	limitJitter  = 15 * time.Second
	startSpread  = 20 * time.Second
)

// schedule is the pace of one feed.
type schedule struct {
	policy   PollPolicy
	now      func() time.Time
	failures int
	wait     time.Duration // of the last answer: the least time until the next call
}

func newSchedule(p PollPolicy, now func() time.Time) *schedule {
	return &schedule{policy: p, now: now}
}

func (s *schedule) succeeded(page EventPage) {
	s.failures, s.wait = 0, page.RetryAfter
}

// failed grows no wait while the machine is offline: the network is the fault, not the vendor.
func (s *schedule) failed(err error, online bool) {
	if !online {
		return
	}
	var e *Error
	switch {
	case errors.Is(err, ErrRateLimited) && errors.As(err, &e) && e.RetryAfter > 0:
		// The random part keeps the feeds apart.
		s.failures, s.wait = 0, e.RetryAfter+rand.N(limitJitter)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrForbidden):
		s.failures, s.wait = 0, missingStop
	default:
		s.failures, s.wait = s.failures+1, 0
	}
}

func (s *schedule) next(m Mode, budget *Budget) time.Duration {
	intervals := [...]time.Duration{ModeActive: 10 * time.Second, ModeNormal: 30 * time.Second, ModeQuiet: 5 * time.Minute, ModeSafety: 10 * time.Minute}
	now := s.now()
	if budget != nil && (budget.Limit <= 0 || !budget.ResetAt.After(now)) {
		budget = nil
	}
	if budget != nil && m == ModeActive && budget.Remaining < budget.Limit/10 {
		m = ModeNormal
	}
	d := max(intervals[m], s.policy.MinInterval, s.wait)
	if s.failures > 0 {
		d = max(d, min(maxBackoff, firstBackoff<<min(s.failures-1, 8)))
	}
	if budget != nil {
		untilReset, reserve := budget.ResetAt.Sub(now), budget.Limit/10
		if budget.Remaining > reserve {
			untilReset /= time.Duration(budget.Remaining - reserve)
		}
		d = max(d, untilReset)
	}
	return d
}

// lowest gives the budget with the lowest share. A budget with a reset time in the past does not count.
func lowest(a, b *Budget, now time.Time) *Budget {
	valid := func(x *Budget) bool { return x != nil && x.Limit > 0 && x.ResetAt.After(now) }
	switch {
	case !valid(b):
		return a
	case !valid(a) || float64(b.Remaining)/float64(b.Limit) < float64(a.Remaining)/float64(a.Limit):
		return b
	}
	return a
}

// spread is the start delay of feed i of n.
func spread(i, n int) time.Duration { return startSpread * time.Duration(i) / time.Duration(max(n, 1)) }
