package providertest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// fake is the base of the three fakes. A test sets Err and Caps before it uses the fake.
type fake struct {
	Err  error                 // Probe and Poll give it, for example provider.ErrUnauthorized
	Caps []provider.Capability // the flags

	account wire.AccountID
	mu      sync.Mutex
	ticks   int
	events  []wire.ProviderEvent // of the next Poll
	polls   int
}

func (f *fake) ID() string                   { return f.account.Provider }
func (f *fake) Account() wire.AccountID      { return f.account }
func (f *fake) Flags() []provider.Capability { return slices.Clone(f.Caps) }

func (f *fake) PollPolicy() provider.PollPolicy {
	return provider.PollPolicy{MinInterval: time.Second, RequestsPerHour: 3600}
}

func (f *fake) Probe(context.Context) (provider.Identity, error) {
	if f.Err != nil {
		return provider.Identity{}, f.Err
	}
	return provider.Identity{Person: fakePerson}, nil
}

// Emit makes the next Poll give these events.
func (f *fake) Emit(events ...wire.ProviderEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, events...)
}

// Poll gives the events of Emit, each one time.
func (f *fake) Poll(_ context.Context, since provider.Cursor) (provider.EventPage, error) {
	if f.Err != nil {
		return provider.EventPage{}, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	page := provider.EventPage{Events: f.events, Cursor: provider.Cursor(strconv.Itoa(f.polls)), Baseline: since == ""}
	f.events = nil
	return page, nil
}

// tick gives a time that is later than the one before. The caller holds mu.
func (f *fake) tick() time.Time {
	f.ticks++
	return time.Date(2026, 10, 1, 10, 0, f.ticks, 0, time.UTC)
}

var fakePerson = wire.PersonRef{ID: "me", Name: "Me", Login: "me"}

func notFound() error { return &provider.Error{Kind: provider.ErrNotFound} }
