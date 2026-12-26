package server

import (
	"context"
	"net/http"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	webserver "github.com/oversire/cli/internal/server"
)

// NewTestStream gives a stream on an empty event log.
func NewTestStream(t *testing.T) *webserver.Stream {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	log, err := event.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return webserver.NewStream(log, webserver.NewSignals(), "test")
}

// FakeTailnet is a Tailnet with the runner of a test as its `tailscale` CLI.
func FakeTailnet(run Runner) *Tailnet { return &Tailnet{run: run, exe: "tailscale"} }

// RevokeLoop runs the part of Run that closes the sockets of a revoked device.
func (s *Server) RevokeLoop(ctx context.Context) { s.revokeLoop(ctx) }

// Listeners gives the handlers of the loopback and tailnet listeners with no socket, for the tests of package
// server_test. addr is the tailnet address.
func (s *Server) Listeners(addr netip.Addr) (loopback, tailnet http.Handler) {
	s.mu.Lock()
	s.port = s.cfg.ListenPort()
	s.nets[addr] = nil
	port := s.port
	s.mu.Unlock()
	return s.listener("loopback", s.guard(port, s.loopMux)), s.listener("tailnet", s.netMux)
}
