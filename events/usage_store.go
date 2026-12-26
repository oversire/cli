package events

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/wire"
)

// UsageStore reads and writes the usage rows and the spans.
// A transaction of telemetry can read core. A transaction of core never touches telemetry.
type UsageStore struct {
	core, telemetry *store.DB
	log             *event.Log
	clock           func() time.Time

	mu    sync.Mutex
	queue func() bool

	subMu    sync.Mutex
	usageSub map[int]func([]wire.TokenUsage)
	spanSub  map[int]func([]wire.AgentSpan)
	nextSub  int

	usageGen   atomic.Uint64 // see usageChanged
	usageCache usageCache
}

func newUsageStore(core, telemetry *store.DB, log *event.Log, clock func() time.Time) *UsageStore {
	s := &UsageStore{core: core, telemetry: telemetry, log: log, clock: clock,
		usageSub: map[int]func([]wire.TokenUsage){}, spanSub: map[int]func([]wire.AgentSpan){}}
	// A module can write an epic row with no Append.
	log.OnRows(func(rows []event.Row) {
		if slices.ContainsFunc(rows, func(r event.Row) bool { return strings.HasPrefix(r.Kind, "epic.") }) {
			s.usageChanged()
		}
	})
	return s
}

// QueueWhen sets the rule that sends new rows to the outbox (Outbox.Member).
func (s *UsageStore) QueueWhen(fn func() bool) {
	s.mu.Lock()
	s.queue = fn
	s.mu.Unlock()
}

func (s *UsageStore) queued() bool {
	s.mu.Lock()
	fn := s.queue
	s.mu.Unlock()
	return fn != nil && fn()
}
