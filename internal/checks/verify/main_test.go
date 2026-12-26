package verify_test

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/server"
)

// setup-go sets GOTOOLCHAIN=local in CI. The tests of the Go pins need it unset, as on a Mac.
func TestMain(m *testing.M) {
	os.Unsetenv("GOTOOLCHAIN")
	verify.Mount, verify.AsCaller = mount, asCaller
	os.Exit(m.Run())
}

func asCaller(ctx context.Context, c verify.TestCaller) context.Context {
	return server.WithCaller(ctx, server.Caller{Loopback: c.Loopback, Kind: c.Kind, Name: c.Name, Machine: c.Machine, DeviceID: c.DeviceID})
}

// mount adds the routes of internal/server for the parts of a test.
func mount(mux *http.ServeMux, parts ...any) {
	var routes []server.Route
	for _, part := range parts {
		switch p := part.(type) {
		case *verify.Broker:
			routes = append(routes, server.NewVerifyRoutes(p).Routes()...)
		case verify.TestTarget:
			routes = append(routes, server.NewVerifyTargetRoutes(p.Target, p.Broker).Routes()...)
		case verify.TestLedger:
			fwd := server.NewForward(p.Group, http.DefaultClient)
			routes = append(routes, server.NewVerifyLedgerRoutes(p.Ledger, fwd, p.Self, p.Clock).Routes()...)
		case verify.TestRepo:
			fwd := server.NewForward(p.Group, http.DefaultClient)
			routes = append(routes, server.NewVerifyRepoRoutes(p.Ledger, p.Settings, fwd, p.Self).Routes()...)
		case func(*http.ServeMux):
			p(mux)
		default:
			panic("verify test: unknown part")
		}
	}
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
}
