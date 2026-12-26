package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// WriteJSON writes v as the JSON body of a reply.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes the body {"error": msg}.
func WriteError(w http.ResponseWriter, code int, msg string) {
	WriteJSON(w, code, map[string]string{"error": msg})
}

// ErrTooLarge is the ReadJSON error for a body over the limit.
var ErrTooLarge = errors.New("the body is too large")

// ReadJSON reads a body of at most limit bytes and decodes it with app.Decode.
func ReadJSON(r *http.Request, limit int64, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return ErrTooLarge
	}
	return app.Decode(body, v)
}

// Decode is ReadJSON. On an error it writes a 400 reply with prefix before the error text and gives false.
func Decode(w http.ResponseWriter, r *http.Request, limit int64, prefix string, v any) bool {
	if err := ReadJSON(r, limit, v); err != nil {
		WriteError(w, http.StatusBadRequest, prefix+err.Error())
		return false
	}
	return true
}

// Status gives the HTTP status of a refusal of kind k.
func Status(k app.Kind) int {
	switch k {
	case app.NotFound:
		return http.StatusNotFound
	case app.Conflict:
		return http.StatusConflict
	case app.Invalid:
		return http.StatusBadRequest
	case app.Unavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// Fail writes err as a reply: a Refusal gets its status, any other error gets 500.
func Fail(w http.ResponseWriter, err error) {
	var e *app.Refusal
	if errors.As(err, &e) {
		WriteError(w, Status(e.Kind), e.Text)
		return
	}
	WriteError(w, http.StatusInternalServerError, err.Error())
}

// RefuseDaemon answers 403 with msg when the caller is a daemon. Else it calls next.
func RefuseDaemon(msg string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, _ := CallerFrom(r.Context()); c.IsDaemon() {
			WriteError(w, http.StatusForbidden, msg)
			return
		}
		next(w, r)
	}
}

// RefuseDaemonUnlessHome is RefuseDaemon, but the daemon of the home machine passes.
func RefuseDaemonUnlessHome(home func() string, msg string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, _ := CallerFrom(r.Context()); c.IsDaemon() && c.Machine != home() {
			WriteError(w, http.StatusForbidden, msg)
			return
		}
		next(w, r)
	}
}

// The headers that carry who calls across a forward from a member daemon to home.
const (
	// AgentHeader marks a call of an AI agent. The CLI sets it from the env of the agent session; the value names the agent.
	AgentHeader = "X-OverSire-Agent"
	// ViaHeader is cli@<machine> on a request that a member forwards for its own CLI.
	ViaHeader = "X-OverSire-Via"
	// ForwardedHeader marks a request that a member daemon sent to home.
	ForwardedHeader = app.ForwardedHeader
)

// RequestID is the header that the app sends on each request. The app log and the daemon log both show it.
const RequestID = "X-Request-Id"

// CSRFHeader is on each /v1 request of the web app. A page of another origin cannot set it, because the
// daemon answers no preflight.
const CSRFHeader = "X-OverSire-CSRF"

// HumanOnly answers 403 with msg when the request has the agent header. Else it calls next.
func HumanOnly(msg string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(AgentHeader) != "" {
			WriteError(w, http.StatusForbidden, msg)
			return
		}
		next(w, r)
	}
}

// ForwardedVia gives the cli@<machine> text of a request that a member forwarded for its CLI. Else it gives "".
// The machine must be the machine of the daemon credential.
func ForwardedVia(r *http.Request) string {
	c, _ := CallerFrom(r.Context())
	if !c.IsDaemon() || c.Machine == "" || r.Header.Get(ForwardedHeader) == "" {
		return ""
	}
	if v := r.Header.Get(ViaHeader); v == "cli@"+c.Machine {
		return v
	}
	return ""
}

// RefuseDaemonUnlessForwarded is RefuseDaemon, but a daemon passes when it forwards the call of its own CLI (ForwardedVia).
func RefuseDaemonUnlessForwarded(msg string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, _ := CallerFrom(r.Context()); c.IsDaemon() && ForwardedVia(r) == "" {
			WriteError(w, http.StatusForbidden, msg)
			return
		}
		next(w, r)
	}
}

// LocalOrForwarded lets in a caller with the rights of loopback (Caller.Local), a browser and a daemon that forwards
// the call of its own CLI (ForwardedVia). Each other caller gets 404, as on a LoopbackOnly route. A browser that
// reaches a handler passed the rights table.
func LocalOrForwarded(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		if !c.Local() && !c.IsWeb() && ForwardedVia(r) == "" {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

// maxAgentName is the longest agent name that an actor keeps, in runes.
const maxAgentName = 200

// WhoCalls tells who made the request. self is the machine of this daemon. The name is empty for a person: the
// writer of the rows names the user. A request with the agent header is an agent. This is a declaration of the
// caller, not a proof.
func WhoCalls(r *http.Request, self string) event.Actor {
	c, _ := CallerFrom(r.Context())
	w := event.Actor{Type: event.ActorHuman, Machine: c.Machine}
	if w.Machine == "" {
		w.Machine = c.Name
	}
	switch via := ForwardedVia(r); {
	case via != "":
		w.Via = via
	case c.Via() != "":
		w.Via = c.Via()
	case c.Loopback:
		w.Via = "cli"
	}
	if c.Loopback || w.Machine == "" {
		w.Machine = self
	}
	if w.Via == "" {
		w.Via = "app@" + w.Machine
	}
	if v := strings.TrimSpace(r.Header.Get(AgentHeader)); v != "" {
		if runes := []rune(v); len(runes) > maxAgentName {
			v = string(runes[:maxAgentName-1]) + "…"
		}
		w.Type, w.Name = event.ActorAgent, v
	}
	return w
}
