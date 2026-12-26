package websession

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const bodyLimit = 1 << 10

var ok = map[string]bool{"ok": true}

// Routes gives the routes of /v1/web. srv writes the session cookie and knows the address of the web app.
func (s *Sessions) Routes(srv *server.Server, https *HTTPS) []server.Route {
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
			session := s.session(c, https)
			// The app reads this before it loads a page, so its cursor is older than each load.
			if stream := s.srv.Stream; stream != nil {
				head, err := stream.Head(r.Context())
				if err == nil {
					session.Stream, err = json.Marshal(head)
				}
				if err != nil {
					srv.Log.Warn("web session: no head of the stream", "err", err)
				}
			}
			server.WriteJSON(w, http.StatusOK, session)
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
			if err := s.roster.LeaveDevice(r.Context(), c.DeviceID, server.WhoCalls(r, s.roster.Self().Machine)); err != nil {
				server.WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.srv.Drop(c.DeviceID)
			srv.ClearWebCookie(w, r)
			server.WriteJSON(w, http.StatusOK, ok)
		}},
		{Pattern: "POST /v1/web/pair", Access: server.Public, Handle: webserver.Limited(s.roster.Allow, func(w http.ResponseWriter, r *http.Request) {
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
			token, d, err := s.Pair(r.Context(), in.Code, in.Access, r.UserAgent())
			if err != nil {
				s.fail(w, err)
				return
			}
			srv.SetWebCookie(w, r, token)
			server.WriteJSON(w, http.StatusOK, s.session(server.Caller{DeviceID: d.DeviceID, Name: d.Name, Access: d.Access}, https))
		})},
		{Pattern: "POST /v1/web/codes", Access: server.HostOnly, Handle: person(func(w http.ResponseWriter, _ *http.Request) {
			page := cmp.Or(https.State().URL, srv.PageURL()) // the secure page when there is one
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
			if err := s.SetAccess(r.Context(), r.PathValue("id"), in.Access, server.WhoCalls(r, s.roster.Self().Machine)); err != nil {
				s.fail(w, err)
				return
			}
			server.WriteJSON(w, http.StatusOK, ok)
		})},
		{Pattern: "GET /v1/web/https", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, https.State())
		}},
		{Pattern: "PUT /v1/web/https", Access: server.HostOnly, Handle: server.HumanOnly("Only a person changes the HTTPS address.", func(w http.ResponseWriter, r *http.Request) {
			var in wire.WebHTTPSSet
			if !server.Decode(w, r, bodyLimit, "web https: ", &in) {
				return
			}
			// A machine that is not the home can turn it off, but not on.
			if in.On && !s.home() {
				s.fail(w, errNotHome)
				return
			}
			if err := https.Set(r.Context(), in.On); err != nil {
				s.fail(w, err)
				return
			}
			server.WriteJSON(w, http.StatusOK, https.State())
		})},
	}
}

// session says what the browser of c is.
func (s *Sessions) session(c server.Caller, https *HTTPS) wire.WebSession {
	me := s.roster.Self().Machine
	_, home := s.roster.Info()
	out := wire.WebSession{Machine: me, Home: cmp.Or(home, me), Local: c.Loopback, Access: wire.WebFull}
	if !c.Loopback {
		out.Access, out.DeviceID, out.Name = c.Access, c.DeviceID, c.Name
	}
	out.HTTPS = https.State().URL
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
	case errors.Is(err, errPortUsed), errors.Is(err, errNoName):
		server.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errNotHome):
		_, home := s.roster.Info()
		server.WriteError(w, http.StatusConflict, "Run this on "+home+".")
	default:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}
