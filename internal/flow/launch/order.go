package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

const (
	callWait  = 15 * time.Second
	listWait  = 5 * time.Second   // one machine of a list
	sendWait  = 45 * time.Second  // less than the limit of an action
	startWait = 330 * time.Second // the whole wait of a start
)

// The methods and the status codes of HTTP that the calls use. Only the edges import net/http.
const (
	methodGet  = "GET"
	methodPost = "POST"

	statusForbidden      = 403
	statusNotImplemented = 501
)

var errNoDaemon = errors.New("No OverSire daemon runs on the sessions machine. See Settings › Machines.") //nolint:staticcheck // a person reads the text

// Order gives p to the daemon of machine as a work order, and waits at most wait for its end. The order of a session
// goes to its runtime, else to the first runtime of the machine that can do it.
func (d *Desk) Order(ctx context.Context, machine string, p session.Payload, wait time.Duration) (*session.WorkOrderResult, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var page session.DaemonRuntimesPage
	if err := d.Call(ctx, machine, methodGet, "/v1/runtimes", nil, &page); err != nil {
		return nil, err
	}
	rt := pick(page.Runtimes, p)
	if rt == "" {
		return nil, fmt.Errorf("%s has no agent runtime that runs.", machine) //nolint:staticcheck // a person reads the text
	}
	id, now := "wo-"+app.RandomHex(8), d.o.Now().UTC()
	o := orders.WorkOrder{ID: id, Runner: machine, Runtime: rt, Suggestion: id, CreatedAt: now, ExpiresAt: now.Add(wait),
		State: orders.StateQueued, Payload: p}
	var st orders.OrderState
	if err := d.Call(ctx, machine, methodPost, "/v1/orders", o, &st); err != nil {
		return nil, err
	}
	ended := []orders.State{orders.StateDone, orders.StateFailed, orders.StateExpired}
	for pause := 100 * time.Millisecond; !slices.Contains(ended, st.State); pause = min(2*pause, 2*time.Second) {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s did not end the order in time.", machine) //nolint:staticcheck // a person reads the text
		case <-time.After(pause):
		}
		if err := d.Call(ctx, machine, methodGet, "/v1/orders/"+id, nil, &st); err != nil {
			return nil, err
		}
	}
	res := st.Result
	if res == nil {
		res = &session.WorkOrderResult{}
	}
	if st.State != orders.StateDone {
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		return nil, fmt.Errorf("The order %s on %s.", st.State, machine) //nolint:staticcheck // a person reads the text
	}
	return res, nil
}

// reach calls the /v1 API of machine within limit. The error of a machine that does not answer has group.ErrOffline.
func (d *Desk) reach(ctx context.Context, machine string, limit time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return d.o.Group.Call(ctx, machine, method, path, body, out)
}

// Call calls the /v1 API of machine, and gives the error as a text for the user.
func (d *Desk) Call(ctx context.Context, machine, method, path string, body, out any) error {
	err := d.reach(ctx, machine, callWait, method, path, body, out)
	remote, answered := errors.AsType[*fleet.RemoteError](err)
	switch {
	case err == nil:
		return nil
	case !answered:
		return errNoDaemon
	case remote.Code == statusForbidden:
		return fmt.Errorf("The OverSire daemon on %s is too old for this. Run oversire update there.", machine) //nolint:staticcheck // a person reads the text
	}
	return remote
}

// pick gives the runtime of the session of p. A payload with no session takes a runtime of the list with the rule of
// runtime.Registry.Pick. A launch of a runtime agent wants the runtime that has agent kinds.
func pick(list []session.DaemonRuntime, p session.Payload) string {
	want := runtime.CapWorkspaces
	switch p := p.(type) {
	case session.LaunchRequest:
		if p.RuntimeAgent != "" {
			want = runtime.CapAgentKinds
		}
	case session.SendPayload:
		return p.Session.Workspace.Account.Provider
	case session.ReadPayload:
		return p.Session.Workspace.Account.Provider
	case session.HistoryPayload:
		return p.Session.Workspace.Account.Provider
	case session.StopPayload:
		return p.Session.Workspace.Account.Provider
	}
	first := ""
	for _, r := range list {
		switch {
		case !r.Reachable:
		case slices.Contains(r.Capabilities, want):
			return r.ID
		case first == "":
			first = r.ID
		}
	}
	return first
}
