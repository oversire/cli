package server

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

const (
	maxHandoff      = 64 << 10
	keepHandoff     = 10 * time.Minute
	maxKeptHandoffs = 20
)

// Handoffs passes a text from one screen to another one time (OVERSIRE-1323): for example from the shim to the page
// that it opens. The text stays in memory. No log, event or error holds it.
type Handoffs struct {
	now  func() time.Time
	mu   sync.Mutex
	list []handoff // the oldest first
}

type handoff struct {
	id, text string
	at       time.Time
}

// handoffText is the Handoff of notice.json.
type handoffText struct {
	Text string `json:"text"`
}

func NewHandoffs(now func() time.Time) *Handoffs { return &Handoffs{now: now} }

// Routes gives POST /v1/handoff and GET /v1/handoff/{id}. The text is for this daemon only.
func (h *Handoffs) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/handoff", Access: Member, Handle: h.post},
		{Pattern: "GET /v1/handoff/{id}", Access: Member, Handle: h.get},
	}
}

func (h *Handoffs) post(w http.ResponseWriter, r *http.Request) {
	var body handoffText
	// The JSON of a text has more bytes than the text.
	if err := ReadJSON(r, 8*maxHandoff, &body); err != nil || body.Text == "" || len(body.Text) > maxHandoff {
		WriteError(w, http.StatusBadRequest, "The body needs a text of 64 KB or less.")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"id": h.put(body.Text)})
}

func (h *Handoffs) get(w http.ResponseWriter, r *http.Request) {
	text, ok := h.take(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "This text is gone.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, handoffText{text})
}

// drop removes the texts that are too old. The caller holds the lock.
func (h *Handoffs) drop() {
	h.list = slices.DeleteFunc(h.list, func(t handoff) bool { return h.now().Sub(t.at) >= keepHandoff })
}

// put keeps a text and gives its id. A new text over the limit removes the oldest one.
func (h *Handoffs) put(text string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop()
	b := make([]byte, 16)
	_, _ = rand.Read(b) // Read does not fail
	id := "h-" + hex.EncodeToString(b)
	h.list = append(h.list, handoff{id, text, h.now()})
	h.list = h.list[max(0, len(h.list)-maxKeptHandoffs):]
	return id
}

// take gives a text and removes it.
func (h *Handoffs) take(id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop()
	i := slices.IndexFunc(h.list, func(t handoff) bool { return t.id == id })
	if i < 0 {
		return "", false
	}
	text := h.list[i].text
	h.list = slices.Delete(h.list, i, i+1)
	return text, true
}

// The limit of the body of a route of /v1/web.
const webBodyLimit = 1 << 10

// Routes gives the routes of /v1/web.
func (s *WebSessions) Routes(https *HTTPS) []Route {
	person := func(h http.HandlerFunc) http.HandlerFunc {
		return HumanOnly("Only a person pairs a browser.", h)
	}
	return []Route{
		{Pattern: "GET /v1/web/session", Access: Public, Handle: s.getSession(https)},
		{Pattern: "DELETE /v1/web/session", Access: Public, Handle: s.deleteSession},
		{Pattern: "POST /v1/web/pair", Access: Public, Handle: Limited(s.roster.Allow, s.postPair(https))},
		{Pattern: "POST /v1/web/codes", Access: HostOnly, Handle: person(s.postCode(https))},
		{Pattern: "GET /v1/web/devices", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, fleet.WebDevicesPage{Devices: s.Devices()})
		}},
		{Pattern: "PUT /v1/web/devices/{id}", Access: HostOnly, Handle: person(s.putDevice)},
		{Pattern: "GET /v1/web/https", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, https.State())
		}},
		{Pattern: "PUT /v1/web/https", Access: HostOnly, Handle: HumanOnly("Only a person changes the HTTPS address.", s.putHTTPS(https))},
	}
}

func (s *WebSessions) getSession(https *HTTPS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		switch {
		case c.Loopback:
		case !s.home():
			s.moved(w)
			return
		case c.IsWeb():
			s.srv.SetWebCookie(w, r, s.srv.SessionToken(r)) // the cookie lives 90 days from each call
		default:
			WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		session := s.session(c, https)
		// The app reads this before it loads a page, so its cursor is older than each load.
		if stream := s.stream; stream != nil {
			head, err := stream.Head(r.Context())
			if err == nil {
				session.Stream, err = json.Marshal(head)
			}
			if err != nil {
				s.log.WarnContext(r.Context(), "web session: no head of the stream", "err", err)
			}
		}
		WriteJSON(w, http.StatusOK, session)
	}
}

func (s *WebSessions) deleteSession(w http.ResponseWriter, r *http.Request) {
	c, _ := CallerFrom(r.Context())
	switch {
	case c.Loopback:
		WriteError(w, http.StatusConflict, "This browser is on the machine and has no session.")
		return
	case !c.IsWeb():
		s.srv.ClearWebCookie(w, r)
		WriteError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := s.roster.LeaveDevice(r.Context(), c.DeviceID, WhoCalls(r, s.roster.Self().Machine)); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.srv.Drop(c.DeviceID)
	s.srv.ClearWebCookie(w, r)
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *WebSessions) postPair(https *HTTPS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		switch {
		case c.Loopback:
			WriteError(w, http.StatusConflict, "This browser is on the machine and needs no code.")
			return
		case !s.home():
			s.moved(w)
			return
		}
		var in fleet.WebPair
		if !Decode(w, r, webBodyLimit, "web pair: ", &in) {
			return
		}
		token, d, err := s.Pair(r.Context(), in.Code, in.Access, r.UserAgent())
		if err != nil {
			s.fail(w, err)
			return
		}
		s.srv.SetWebCookie(w, r, token)
		WriteJSON(w, http.StatusOK, s.session(Caller{DeviceID: d.DeviceID, Name: d.Name, Access: d.Access}, https))
	}
}

func (s *WebSessions) postCode(https *HTTPS) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		page := cmp.Or(https.State().URL, s.srv.PageURL()) // the secure page when there is one
		if s.home() && page == "" {
			WriteError(w, http.StatusConflict, "Tailscale does not run on this machine. A browser pairs over Tailscale.")
			return
		}
		code, err := s.Code()
		if err != nil {
			s.fail(w, err)
			return
		}
		code.URL = page + "pair"
		WriteJSON(w, http.StatusOK, code)
	}
}

func (s *WebSessions) putDevice(w http.ResponseWriter, r *http.Request) {
	var in fleet.WebDeviceAccess
	if !Decode(w, r, webBodyLimit, "web access: ", &in) {
		return
	}
	if err := s.SetAccess(r.Context(), r.PathValue("id"), in.Access, WhoCalls(r, s.roster.Self().Machine)); err != nil {
		s.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *WebSessions) putHTTPS(https *HTTPS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in fleet.WebHTTPSSet
		if !Decode(w, r, webBodyLimit, "web https: ", &in) {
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
		WriteJSON(w, http.StatusOK, https.State())
	}
}

// session says what the browser of c is.
func (s *WebSessions) session(c Caller, https *HTTPS) fleet.WebSession {
	me := s.roster.Self().Machine
	_, home := s.roster.Info()
	out := fleet.WebSession{Machine: me, Home: cmp.Or(home, me), Local: c.Loopback, Access: fleet.WebFull}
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
func (s *WebSessions) homeURL(home string) string {
	base, _, found := s.roster.MemberEndpoint(home)
	if !found {
		return ""
	}
	return base + "/ui/"
}

// moved answers a browser call on a machine that is not the home.
func (s *WebSessions) moved(w http.ResponseWriter) {
	_, home := s.roster.Info()
	WriteJSON(w, http.StatusConflict, map[string]string{
		"error": "OverSire moved to " + home + ".", "home": home, "homeUrl": s.homeURL(home),
	})
}

func (s *WebSessions) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBadCode):
		WriteError(w, http.StatusForbidden, "The code is wrong or old.")
	case errors.Is(err, errAccess):
		WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errPortUsed), errors.Is(err, errNoName):
		WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNotFound):
		WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errNotHome):
		_, home := s.roster.Info()
		WriteError(w, http.StatusConflict, "Run this on "+home+".")
	default:
		WriteError(w, http.StatusInternalServerError, err.Error())
	}
}
