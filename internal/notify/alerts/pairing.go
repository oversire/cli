package alerts

import (
	"context"
	"errors"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/vendors"
)

// Credentials keeps the hub credential of the daemon (the config and the secret store).
type Credentials interface {
	// Load gives the stored credential. ok is false when the daemon is not paired.
	Load(ctx context.Context) (hub, device, token string, ok bool)
	// Save stores a new credential. It does not change the roles of the daemon.
	Save(ctx context.Context, hub string, r vendors.PairResult) error
}

// PairFunc posts a code to POST <hub>/pair (hub.Pair).
type PairFunc func(ctx context.Context, hub, code, name string) (vendors.PairResult, error)

// Pairing links the home daemon with the hub as a reporter.
type Pairing struct {
	reporter *Reporter
	creds    Credentials
	pair     PairFunc
	dial     func(hub, token string) Hub
}

// NewPairing makes the link. dial gives the hub of a credential (hub.NewReports).
func NewPairing(r *Reporter, creds Credentials, pair PairFunc, dial func(hub, token string) Hub) *Pairing {
	return &Pairing{reporter: r, creds: creds, pair: pair, dial: dial}
}

// Link uses the stored credential when the daemon has one that the hub did not refuse. Else it pairs with the code.
func (p *Pairing) Link(ctx context.Context, l AlertsLink) (DaemonAlerts, error) {
	if home, name := p.reporter.Home(); !home {
		return DaemonAlerts{}, app.Refuse(app.Conflict, "not home: %s", name)
	}
	// A refused credential gives way to the code, unless another process stored a new one (oversire hub pair).
	if hub, device, token, ok := p.creds.Load(ctx); ok {
		if st := p.reporter.Status(); st.State != AlertsRefused || st.Device != device {
			p.reporter.SetHub(p.dial(hub, token), device)
			return p.reporter.Status(), nil
		}
	}
	base := strings.TrimRight(l.Hub, "/")
	res, err := p.pair(ctx, base, strings.ToLower(strings.TrimSpace(l.Code)), l.Name)
	if err != nil {
		return DaemonAlerts{}, &PairError{err}
	}
	if res.Token == "" || res.DeviceID == "" {
		return DaemonAlerts{}, &PairError{errors.New("The hub gave no token or device id.")} //nolint:staticcheck // a person reads the text
	}
	if res.Role == vendors.DeviceRoleClient {
		return DaemonAlerts{}, &PairError{errors.New("This code is for a client. Make a reporter code.")} //nolint:staticcheck // a person reads the text
	}
	if err := p.creds.Save(ctx, base, res); err != nil {
		return DaemonAlerts{}, err
	}
	p.reporter.SetHub(p.dial(base, res.Token), res.DeviceID)
	return p.reporter.Status(), nil
}

// PairError is a refusal of the hub: the route answers 502.
type PairError struct{ err error }

func (e *PairError) Error() string { return e.err.Error() }
func (e *PairError) Unwrap() error { return e.err }
