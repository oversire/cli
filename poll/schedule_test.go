package poll

import (
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

func TestScheduleIntervals(t *testing.T) {
	now := time.Date(2026, 10, 29, 16, 0, 0, 0, time.UTC)
	budget := func(left int, reset time.Duration) *wire.CIBudget {
		return &wire.CIBudget{Limit: 5000, Remaining: left, ResetAt: now.Add(reset)}
	}
	down := errors.New("no network")
	for _, c := range []struct {
		name   string
		policy time.Duration
		page   provider.EventPage
		errs   []error
		off    bool
		mode   mode
		budget *wire.CIBudget
		want   time.Duration
	}{
		{name: "active", mode: active, want: 10 * time.Second},
		{name: "normal", mode: normal, want: 30 * time.Second},
		{name: "quiet", mode: quiet, want: 300 * time.Second},
		{name: "safety", mode: safety, want: 600 * time.Second},
		{name: "min interval", policy: time.Minute, mode: active, want: time.Minute},
		{name: "retry after", page: provider.EventPage{RetryAfter: 2 * time.Minute}, mode: active, want: 2 * time.Minute},
		{name: "an old budget", mode: active, budget: budget(0, -time.Second), want: 10 * time.Second},
		{name: "low budget stops active", mode: active, budget: budget(400, 100*time.Second), want: 100 * time.Second},
		{name: "low budget with a near reset", mode: active, budget: budget(400, 10*time.Second), want: 30 * time.Second},
		{name: "the reserve", mode: active, budget: budget(600, time.Hour), want: 36 * time.Second},
		{name: "one failure", errs: []error{down}, mode: active, want: 30 * time.Second},
		{name: "two failures", errs: []error{down, down}, mode: active, want: time.Minute},
		{name: "many failures", errs: []error{down, down, down, down, down, down, down}, mode: active, want: 10 * time.Minute},
		{name: "offline", errs: []error{down, down}, off: true, mode: active, want: 10 * time.Second},
		{name: "missing repo", errs: []error{&provider.Error{Kind: provider.ErrNotFound}}, mode: active, want: time.Hour},
	} {
		s := newSchedule(provider.PollPolicy{MinInterval: c.policy}, func() time.Time { return now })
		s.succeeded(c.page)
		for _, err := range c.errs {
			s.failed(err, !c.off)
		}
		if got := s.next(c.mode, c.budget); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	s := newSchedule(provider.PollPolicy{}, func() time.Time { return now })
	s.failed(provider.RateLimited(time.Minute), true)
	if got := s.next(active, nil); got < time.Minute || got >= time.Minute+limitJitter {
		t.Errorf("rate limit: %v", got)
	}
	low, high := budget(100, time.Hour), budget(4000, time.Hour)
	if lowest(high, low, now) != low || lowest(low, high, now) != low || lowest(budget(0, -time.Hour), high, now) != high {
		t.Error("the lowest bucket does not count")
	}
}

func TestSpread(t *testing.T) {
	if spread(0, 62) != 0 || spread(61, 62) >= startSpread || spread(31, 62) != startSpread/2 || spread(0, 0) != 0 {
		t.Errorf("spread: %v %v %v", spread(0, 62), spread(31, 62), spread(61, 62))
	}
}
