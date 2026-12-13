package alerts

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Linker pairs the home daemon with the hub as a reporter.
type Linker interface {
	Link(ctx context.Context, l wire.AlertsLink) (wire.DaemonAlerts, error)
}

// Credentials keeps the hub credential of the daemon (the config and the secret store).
type Credentials interface {
	// Load gives the stored credential. ok is false when the daemon is not paired.
	Load(ctx context.Context) (hub, device, token string, ok bool)
	// Save stores a new credential. It does not change the roles of the daemon.
	Save(ctx context.Context, hub string, r wire.PairResult) error
}

// PairFunc posts a code to POST <hub>/pair (hub.Pair).
type PairFunc func(ctx context.Context, hub, code, name string) (wire.PairResult, error)

// Pairing is the Linker of the daemon.
type Pairing struct {
	reporter *Reporter
	creds    Credentials
	pair     PairFunc
}

func NewPairing(r *Reporter, creds Credentials, pair PairFunc) *Pairing {
	return &Pairing{reporter: r, creds: creds, pair: pair}
}

// Link uses the stored credential when the daemon has one that the hub did not refuse. Else it pairs with the code.
func (p *Pairing) Link(ctx context.Context, l wire.AlertsLink) (wire.DaemonAlerts, error) {
	if home, name := p.reporter.Home(); !home {
		return wire.DaemonAlerts{}, server.Refuse(server.Conflict, "not home: %s", name)
	}
	// A refused credential gives way to the code, unless another process stored a new one (oversire hub pair).
	if hub, device, token, ok := p.creds.Load(ctx); ok {
		if st := p.reporter.Status(); st.State != wire.AlertsRefused || st.Device != device {
			p.reporter.SetHub(&HTTPHub{Base: hub, Token: token}, device)
			return p.reporter.Status(), nil
		}
	}
	base := strings.TrimRight(l.Hub, "/")
	res, err := p.pair(ctx, base, strings.ToLower(strings.TrimSpace(l.Code)), l.Name)
	if err != nil {
		return wire.DaemonAlerts{}, &pairError{err}
	}
	if res.Token == "" || res.DeviceID == "" {
		return wire.DaemonAlerts{}, &pairError{errors.New("The hub gave no token or device id.")}
	}
	if res.Role == wire.DeviceRoleClient {
		return wire.DaemonAlerts{}, &pairError{errors.New("This code is for a client. Make a reporter code.")}
	}
	if err := p.creds.Save(ctx, base, res); err != nil {
		return wire.DaemonAlerts{}, err
	}
	p.reporter.SetHub(&HTTPHub{Base: base, Token: res.Token}, res.DeviceID)
	return p.reporter.Status(), nil
}

// pairError is a refusal of the hub: the route answers 502.
type pairError struct{ err error }

func (e *pairError) Error() string { return e.err.Error() }
func (e *pairError) Unwrap() error { return e.err }

// Routes serves POST /v1/alerts/link.
type Routes struct {
	link Linker
}

func NewRoutes(link Linker) *Routes { return &Routes{link: link} }

func (r *Routes) Routes() []server.Route {
	return []server.Route{{Pattern: "POST /v1/alerts/link", Access: server.Member, Handle: r.linkRoute}}
}

func (r *Routes) linkRoute(w http.ResponseWriter, req *http.Request) {
	var l wire.AlertsLink
	if !server.Decode(w, req, 4096, "bad link: ", &l) {
		return
	}
	if l.Hub == "" || l.Code == "" || l.Name == "" {
		server.WriteError(w, http.StatusBadRequest, "bad link: hub, code and name are required")
		return
	}
	st, err := r.link.Link(req.Context(), l)
	var pe *pairError
	switch {
	case errors.As(err, &pe):
		server.WriteError(w, http.StatusBadGateway, pe.Error())
	case err != nil:
		server.Fail(w, err)
	default:
		server.WriteJSON(w, http.StatusOK, st)
	}
}
