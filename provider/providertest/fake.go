package providertest

import (
	"context"
	"slices"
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

// Poll gives no events: the fakes have only the state.
func (f *fake) Poll(_ context.Context, since provider.Cursor) (provider.EventPage, error) {
	if f.Err != nil {
		return provider.EventPage{}, f.Err
	}
	return provider.EventPage{Cursor: "1", Baseline: since == ""}, nil
}

// tick gives a time that is later than the one before. The caller holds mu.
func (f *fake) tick() time.Time {
	f.ticks++
	return time.Date(2026, 10, 1, 10, 0, f.ticks, 0, time.UTC)
}

var fakePerson = wire.PersonRef{ID: "me", Name: "Me", Login: "me"}

func notFound() error { return &provider.Error{Kind: provider.ErrNotFound} }
