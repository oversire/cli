package adaptertest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// fake is the base of the fake tracker and the fake code host. A test sets Err and Caps before it uses the fake.
type fake struct {
	Err  error                // Probe and Poll give it, for example vendors.ErrUnauthorized
	Caps []vendors.Capability // the flags

	account vendors.AccountID
	mu      sync.Mutex
	ticks   int
	events  []vendors.ProviderEvent // of the next Poll
	polls   int
}

func (f *fake) ID() string                  { return f.account.Provider }
func (f *fake) Account() vendors.AccountID  { return f.account }
func (f *fake) Flags() []vendors.Capability { return slices.Clone(f.Caps) }

func (f *fake) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: time.Second, RequestsPerHour: 3600}
}

func (f *fake) Probe(context.Context) (vendors.Identity, error) {
	if f.Err != nil {
		return vendors.Identity{}, f.Err
	}
	return vendors.Identity{Person: fakePerson}, nil
}

// Emit makes the next Poll give these events.
func (f *fake) Emit(events ...vendors.ProviderEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, events...)
}

// Poll gives the events of Emit, each one time.
func (f *fake) Poll(_ context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	if f.Err != nil {
		return vendors.EventPage{}, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	page := vendors.EventPage{Events: f.events, Cursor: vendors.Cursor(strconv.Itoa(f.polls)), Baseline: since == ""}
	f.events = nil
	return page, nil
}

// tick gives a time that is later than the one before. The caller holds mu.
func (f *fake) tick() time.Time {
	f.ticks++
	return time.Date(2026, 10, 1, 10, 0, f.ticks, 0, time.UTC)
}

var fakePerson = vendors.PersonRef{ID: "me", Name: "Me", Login: "me"} //nolint:gochecknoglobals // a fixed value that no code changes

func notFound() error { return &vendors.Error{Kind: vendors.ErrNotFound} }
