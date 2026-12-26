package app

import (
	"errors"
	"time"
)

// ForwardedHeader marks a request that a member daemon sent to home.
const ForwardedHeader = "X-OverSire-Forwarded"

// CloseRevoked is the WebSocket close code for a revoked credential. CloudSource reads it as unauthorized.
const CloseRevoked = 4001

// What the client reads. A new one replaces the old one. A topic is item/<KEY> (the item or its parent),
// session/<id>, project/<KEY>, machine/<name>, kind/<kind>, kind/<domain>.* or kind/*. A bad topic closes the
// socket with 1008.
//
//contract:stream
type FeedSub struct {
	Sub []string `json:"sub" contract:"maxItems=200"`
	// Start after this row. Absent: start at the head.
	After *int64 `json:"after,omitempty" contract:"minimum=0"` // nil: the head
	// The epoch of after.
	Epoch string `json:"epoch,omitempty"`
	// The client wants state frames.
	State bool `json:"state,omitempty"`
}

// ErrDown is the error of a call to a different machine that got no answer. It wraps the cause.
var ErrDown = errors.New("does not answer")

// ErrBadAnswer is the error of a 2xx answer that is cut, empty or not the expected JSON. It wraps the cause.
var ErrBadAnswer = errors.New("is not valid")

// RemoteError is an answer of a different machine, or of the cloud, that is not 2xx.
type RemoteError struct {
	Code       int
	Status     string        // the status line, for example "403 Forbidden"
	Text       string        // the error text of the answer, or ""
	Body       []byte        // the whole answer, for a route that gives more than a text
	RetryAfter time.Duration // of the Retry-After header, or 0
}

func (e *RemoteError) Error() string {
	if e.Text != "" {
		return e.Text
	}
	return "the daemon answered " + e.Status
}
