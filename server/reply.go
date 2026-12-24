package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/oversire/cli/wire"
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

// ReadJSON reads a body of at most limit bytes and decodes it with wire.Decode.
func ReadJSON(r *http.Request, limit int64, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return ErrTooLarge
	}
	return wire.Decode(body, v)
}

// Decode is ReadJSON. On an error it writes a 400 reply with prefix before the error text and gives false.
func Decode(w http.ResponseWriter, r *http.Request, limit int64, prefix string, v any) bool {
	if err := ReadJSON(r, limit, v); err != nil {
		WriteError(w, http.StatusBadRequest, prefix+err.Error())
		return false
	}
	return true
}

// RefusalKind sets the HTTP status of a Refusal.
type RefusalKind int

const (
	NotFound RefusalKind = iota + 1
	Conflict
	Invalid
	// Unavailable says that the daemon cannot do the call now: a part is missing on the
	// machine, or it is busy. The status is 503.
	Unavailable
)

func (k RefusalKind) String() string {
	switch k {
	case NotFound:
		return "notFound"
	case Conflict:
		return "conflict"
	case Invalid:
		return "invalid"
	case Unavailable:
		return "unavailable"
	}
	return fmt.Sprintf("RefusalKind(%d)", int(k))
}

// Of tells if err is a Refusal of kind k.
func (k RefusalKind) Of(err error) bool {
	var r *Refusal
	return errors.As(err, &r) && r.Kind == k
}

// Refusal is an engine error that the caller can fix. Fail maps it to a status.
type Refusal struct {
	Kind RefusalKind
	Text string
}

func (e *Refusal) Error() string { return e.Text }

// Status gives the HTTP status of the kind.
func (e *Refusal) Status() int {
	switch e.Kind {
	case NotFound:
		return http.StatusNotFound
	case Conflict:
		return http.StatusConflict
	case Invalid:
		return http.StatusBadRequest
	case Unavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// Refuse makes a Refusal with a formatted text.
func Refuse(k RefusalKind, format string, a ...any) *Refusal {
	return &Refusal{Kind: k, Text: fmt.Sprintf(format, a...)}
}

// Fail writes err as a reply: a Refusal gets its status, any other error gets 500.
func Fail(w http.ResponseWriter, err error) {
	var e *Refusal
	if errors.As(err, &e) {
		WriteError(w, e.Status(), e.Text)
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
	ForwardedHeader = "X-OverSire-Forwarded"
)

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

// maxAgentName is the longest agent name that Who keeps.
const maxAgentName = 200

// Who is the caller of a write, for an event row.
type Who struct {
	Type    wire.ActorType
	Name    string // the name of an agent; empty for a person: the writer of the rows names the user
	Via     string // cli, cli@<machine>, app@<machine>, web or web@<browser>
	Machine string // the machine of the caller
}

// WhoCalls tells who made the request. self is the machine of this daemon.
// A request with the agent header is an agent. This is a declaration of the caller, not a proof.
func WhoCalls(r *http.Request, self string) Who {
	c, _ := CallerFrom(r.Context())
	w := Who{Type: wire.ActorHuman, Machine: c.Machine}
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
		w.Type, w.Name = wire.ActorAgent, wire.ClipWithEllipsis(v, maxAgentName)
	}
	return w
}
