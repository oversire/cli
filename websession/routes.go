package websession

import (
	"cmp"
	"errors"
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const bodyLimit = 1 << 10

var ok = map[string]bool{"ok": true}

// Routes gives the routes of /v1/web. srv writes the session cookie and knows the address of the web app.
func (s *Sessions) Routes(srv *server.Server) []server.Route {
	person := func(h http.HandlerFunc) http.HandlerFunc {
		return server.HumanOnly("Only a person pairs a browser.", h)
	}
	return []server.Route{
		{Pattern: "GET /v1/web/session", Access: server.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, _ := server.CallerFrom(r.Context())
			switch {
			case c.Loopback:
			case !s.home():
				s.moved(w)
				return
			case c.IsWeb():
				srv.SetWebCookie(w, r, srv.SessionToken(r)) // the cookie lives 90 days from each call
			default:
				server.WriteError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			server.WriteJSON(w, http.StatusOK, s.session(c))
		}},
		{Pattern: "DELETE /v1/web/session", Access: server.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, _ := server.CallerFrom(r.Context())
			switch {
			case c.Loopback:
				server.WriteError(w, http.StatusConflict, "This browser is on the machine and has no session.")
				return
			case !c.IsWeb():
				srv.ClearWebCookie(w, r)
				server.WriteError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			if err := s.roster.LeaveDevice(c.DeviceID, server.WhoCalls(r, s.roster.Self().Machine)); err != nil {
				server.WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.drop(c.DeviceID)
			srv.ClearWebCookie(w, r)
			server.WriteJSON(w, http.StatusOK, ok)
		}},
		{Pattern: "POST /v1/web/pair", Access: server.Public, Handle: s.roster.Limited(func(w http.ResponseWriter, r *http.Request) {
			c, _ := server.CallerFrom(r.Context())
			switch {
			case c.Loopback:
				server.WriteError(w, http.StatusConflict, "This browser is on the machine and needs no code.")
				return
			case !s.home():
				s.moved(w)
				return
			}
			var in wire.WebPair
			if !server.Decode(w, r, bodyLimit, "web pair: ", &in) {
				return
			}
			token, d, err := s.Pair(in.Code, in.Access, r.UserAgent())
			if err != nil {
				s.fail(w, err)
				return
			}
			srv.SetWebCookie(w, r, token)
			server.WriteJSON(w, http.StatusOK, s.session(server.Caller{DeviceID: d.DeviceID, Name: d.Name, Access: d.Access}))
		})},
		{Pattern: "POST /v1/web/codes", Access: server.HostOnly, Handle: person(func(w http.ResponseWriter, _ *http.Request) {
			page := srv.PageURL()
			if s.home() && page == "" {
				server.WriteError(w, http.StatusConflict, "Tailscale does not run on this machine. A browser pairs over Tailscale.")
				return
			}
			code, err := s.Code()
			if err != nil {
				s.fail(w, err)
				return
			}
			code.URL = page + "pair"
			server.WriteJSON(w, http.StatusOK, code)
		})},
		{Pattern: "GET /v1/web/devices", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, wire.WebDevicesPage{Devices: s.Devices()})
		}},
		{Pattern: "PUT /v1/web/devices/{id}", Access: server.HostOnly, Handle: person(func(w http.ResponseWriter, r *http.Request) {
			var in wire.WebDeviceAccess
			if !server.Decode(w, r, bodyLimit, "web access: ", &in) {
				return
			}
			if err := s.SetAccess(r.PathValue("id"), in.Access, server.WhoCalls(r, s.roster.Self().Machine)); err != nil {
				s.fail(w, err)
				return
			}
			server.WriteJSON(w, http.StatusOK, ok)
		})},
	}
}

// session says what the browser of c is.
func (s *Sessions) session(c server.Caller) wire.WebSession {
	me := s.roster.Self().Machine
	_, home := s.roster.Info()
	out := wire.WebSession{Machine: me, Home: cmp.Or(home, me), Local: c.Loopback, Access: wire.WebFull}
	if !c.Loopback {
		out.Access, out.DeviceID, out.Name = c.Access, c.DeviceID, c.Name
	}
	if out.Home != me {
		out.HomeURL = s.homeURL(out.Home)
	}
	return out
}

// homeURL gives the address of the web app on the home, or "". It comes from the roster, never from a request.
func (s *Sessions) homeURL(home string) string {
	base, _, found := s.roster.MemberEndpoint(home)
	if !found {
		return ""
	}
	return base + "/ui/"
}

// moved answers a browser call on a machine that is not the home.
func (s *Sessions) moved(w http.ResponseWriter) {
	_, home := s.roster.Info()
	server.WriteJSON(w, http.StatusConflict, map[string]string{
		"error": "OverSire moved to " + home + ".", "home": home, "homeUrl": s.homeURL(home),
	})
}

func (s *Sessions) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBadCode):
		server.WriteError(w, http.StatusForbidden, "The code is wrong or old.")
	case errors.Is(err, errAccess):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errNotHome):
		_, home := s.roster.Info()
		server.WriteError(w, http.StatusConflict, "Run this on "+home+".")
	default:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}
