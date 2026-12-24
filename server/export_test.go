package server

import (
	"net/http"
	"net/netip"
)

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
