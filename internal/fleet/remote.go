package fleet

import (
	"context"

	"github.com/oversire/cli/internal/core/app"
)

// Remote is one HTTP call to a different daemon or to the cloud. An answer that is not 2xx gives *RemoteError. No
// answer gives an error that is ErrDown. A 2xx answer that is cut, or that out cannot hold, gives an error that is
// ErrBadAnswer. Only status 204 can have no body when out is not nil. A request that did not go out is none of these.
type Remote interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
}

// RemoteError is an answer that is not 2xx.
type RemoteError = app.RemoteError

// ErrDown is in the error of a call that got no answer.
var ErrDown = app.ErrDown

// ErrBadAnswer is in the error of a 2xx answer that is not valid.
var ErrBadAnswer = app.ErrBadAnswer
