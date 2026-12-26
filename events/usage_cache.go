package events

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

const (
	usageCacheSize = 64
	// usageCacheAge bounds an answer that depends on the time: the provisional mark of a subscription period.
	usageCacheAge = 10 * time.Minute
)

// UsageVersioner is a coster or a links source that gives the version of its data. A new version makes the kept answers old.
// Usage keeps no answer when the coster or the links source of a query is not a UsageVersioner.
type UsageVersioner interface {
	UsageVersion() string
}

// usageCache keeps the last answers of Usage. Two equal reads at the same time run the query one time.
type usageCache struct {
	mu      sync.Mutex
	version string
	entries map[string]*usageEntry
}

type usageEntry struct {
	done chan struct{}
	at   time.Time
	page wire.TokenUsagePage
	err  error
}

// usageChanged makes the kept answers of Usage old. Each write that changes the usage rows, the item links or the epic rows
// calls it after the commit.
func (s *UsageStore) usageChanged() { s.usageGen.Add(1) }

// usageVersion gives the version of the data of q, or false when the answer must not be kept.
func (s *UsageStore) usageVersion(q wire.UsageQuery, links AccountLinks, cost UsageCoster) (string, bool) {
	v := strconv.FormatUint(s.usageGen.Load(), 10)
	for _, src := range []any{links, cost} {
		if src == nil || (src == cost && !q.Cost) {
			continue
		}
		u, ok := src.(UsageVersioner)
		if !ok {
			return "", false
		}
		v += "\x00" + u.UsageVersion()
	}
	return v, true
}

// cachedUsage gives the kept answer of q, or runs usage one time for all equal callers. The query does not stop when
// a caller goes away: the next read then gets the answer at once.
func (s *UsageStore) cachedUsage(ctx context.Context, q wire.UsageQuery, links AccountLinks, cost UsageCoster) (wire.TokenUsagePage, error) {
	version, ok := s.usageVersion(q, links, cost)
	if !ok {
		return s.usage(ctx, q, links, cost)
	}
	if q.Limit == 0 {
		q.Limit = defaultUsageLimit
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return s.usage(ctx, q, links, cost)
	}
	key, now := string(raw), s.clock()
	c := &s.usageCache
	c.mu.Lock()
	if c.version != version || c.entries == nil {
		c.version, c.entries = version, map[string]*usageEntry{}
	}
	e := c.entries[key]
	if e != nil && e.err == nil && isDone(e.done) && now.Sub(e.at) >= usageCacheAge {
		delete(c.entries, key)
		e = nil
	}
	if e == nil {
		if len(c.entries) >= usageCacheSize {
			c.dropOldest()
		}
		e = &usageEntry{done: make(chan struct{}), at: now}
		c.entries[key] = e
		go s.fillUsage(context.WithoutCancel(ctx), e, key, q, links, cost)
	}
	c.mu.Unlock()
	select {
	case <-e.done:
		return e.page, e.err
	case <-ctx.Done():
		return wire.TokenUsagePage{}, ctx.Err()
	}
}

func (s *UsageStore) fillUsage(ctx context.Context, e *usageEntry, key string, q wire.UsageQuery, links AccountLinks, cost UsageCoster) {
	e.page, e.err = s.usage(ctx, q, links, cost)
	c := &s.usageCache
	c.mu.Lock()
	if e.err != nil && c.entries[key] == e {
		delete(c.entries, key)
	}
	close(e.done)
	c.mu.Unlock()
}

// dropOldest removes the oldest answer that is done. Answers that still run stay.
func (c *usageCache) dropOldest() {
	var oldest string
	var at time.Time
	for k, e := range c.entries {
		if isDone(e.done) && (oldest == "" || e.at.Before(at)) {
			oldest, at = k, e.at
		}
	}
	if oldest != "" {
		delete(c.entries, oldest)
	}
}

func isDone(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
