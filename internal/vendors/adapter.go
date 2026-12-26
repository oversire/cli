package vendors

import (
	"context"
	"time"
)

// Adapter is one login at one vendor. Each vendor gives it.
type Adapter interface {
	ID() string // "plane"; equals Account().Provider
	Account() AccountID
	Flags() []Capability // only capabilities that have no interface
	PollPolicy() PollPolicy
	Probe(ctx context.Context) (Identity, error)
	// Poll: an empty cursor sets a baseline. Two polls never give the same event id.
	Poll(ctx context.Context, since Cursor) (EventPage, error)
}

// Cursor is opaque. Only the adapter reads it.
type Cursor string

type Identity struct {
	Person PersonRef
	Scopes []string
}

type PollPolicy struct {
	MinInterval     time.Duration
	RequestsPerHour int
}

type EventPage struct {
	Events     []ProviderEvent
	Cursor     Cursor
	RetryAfter time.Duration // 0: none
	Budget     *Budget       // the quota from the answers of the poll
	Busy       bool          // a subject is in progress: poll at the active interval
	Baseline   bool          // new start: a caller that had a cursor reads all data again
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

// Capability is an optional part of a provider. The strings are those of the app.
type Capability string

type LiveKind string

const (
	LiveAlive   LiveKind = "alive"
	LiveChanged LiveKind = "changed" // poll from the cursor
	LiveResync  LiveKind = "resync"  // drop the cursor and read all
)

type LiveSignal struct {
	Kind LiveKind
	ID   string // for Last-Event-ID
}

type LiveFeeder interface {
	LiveFeedTimeout() time.Duration // the longest silence of a stream that is up
	// LiveFeed blocks until the stream ends. A stream that ends gives an error.
	LiveFeed(ctx context.Context, lastID string, got func(LiveSignal)) error
}

type WebhookManager interface {
	Webhooks(ctx context.Context) ([]Webhook, error)
	RegisterWebhook(ctx context.Context, url string) (Webhook, error)
	UnregisterWebhook(ctx context.Context, id string) error
}

type Webhook struct {
	ID, URL string
	Secret  string // only in the answer of RegisterWebhook; never in a log
	Active  bool
}

// RepoWebhook is a webhook of a repo.
type RepoWebhook struct {
	ID, URL    string
	Active     bool
	LastStatus int // the HTTP status of the last delivery, 0 for none
}

type RepoWebhookSpec struct {
	URL, Secret string
	Events      []string
}

type RepoWebhookManager interface {
	RepoWebhooks(ctx context.Context, repo string) ([]RepoWebhook, error)
	SaveRepoWebhook(ctx context.Context, repo, id string, h RepoWebhookSpec) (RepoWebhook, error) // id "" makes one
	DeleteRepoWebhook(ctx context.Context, repo, id string) error                                 // no error when it is gone
}
