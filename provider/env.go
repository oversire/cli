package provider

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// HTTP is *http.Client.
type HTTP interface {
	Do(*http.Request) (*http.Response, error)
}

// Runner is proc.Local. Not proc.Logged: gh exits with 1 for a 304, and Logged writes a warning for it.
// An exit that is not 0 gives an error with ExitCode() int.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Env is the I/O of an adapter.
type Env struct {
	// HTTP follows no redirects and has no total timeout. Go keeps a header such as X-Api-Key
	// on a redirect to a different host.
	HTTP     HTTP
	Runner   Runner
	Gates    *Gates
	CacheDir string // folder for the caches of the adapters; "": the adapter keeps no answers
	Now      func() time.Time
	Log      *slog.Logger
}
