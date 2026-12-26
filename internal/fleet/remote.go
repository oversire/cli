package fleet

import (
	"context"

	"github.com/oversire/cli/internal/core/app"
)

// Remote is one HTTP call to a different daemon or to the cloud. An answer that is not 2xx gives *RemoteError. No
// answer gives an error that is ErrDown.
type Remote interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
}

// RemoteError is an answer that is not 2xx.
type RemoteError = app.RemoteError

// ErrDown is in the error of a call that got no answer.
var ErrDown = app.ErrDown
