// Package provider holds the seams of a tracker, a code host and a CI, and the registry of the vendors.
// Each adapter is a package below this one.
package provider

import (
	"context"
	"time"

	"github.com/oversire/cli/wire"
)

// Provider is one login at one vendor.
type Provider interface {
	ID() string // "plane"; equals Account().Provider
	Account() wire.AccountID
	Flags() []Capability // only capabilities that have no interface
	PollPolicy() PollPolicy
	Probe(ctx context.Context) (Identity, error)
	// Poll: an empty cursor sets a baseline. Two polls never give the same event id.
	Poll(ctx context.Context, since Cursor) (EventPage, error)
}

// Cursor is opaque. Only the adapter reads it.
type Cursor string

type Identity struct {
	Person wire.PersonRef
	Scopes []string
}

type PollPolicy struct {
	MinInterval     time.Duration
	RequestsPerHour int
}

type EventPage struct {
	Events     []wire.ProviderEvent
	Cursor     Cursor
	RetryAfter time.Duration  // 0: none
	Budget     *wire.CIBudget // the quota from the answers of the poll
	Busy       bool           // a subject is in progress: poll at the active interval
	Baseline   bool           // new start: a caller that had a cursor reads all data again
}

type userKey struct{}

// WithUser marks the calls below ctx as calls that a person waits for. The gate serves them first.
func WithUser(ctx context.Context) context.Context {
	return context.WithValue(ctx, userKey{}, true)
}

func IsUser(ctx context.Context) bool {
	user, _ := ctx.Value(userKey{}).(bool)
	return user
}
