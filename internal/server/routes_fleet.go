package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

// Joins runs the join flows of the group (fleet.Joins).
type Joins interface {
	Invite() (fleet.GroupInvite, error)
	Offer() (fleet.GroupInvite, error)
	Request(r fleet.JoinRequest) (fleet.JoinPending, error)
	Pending() []fleet.Pending
	Poll(id, nonce string) (fleet.JoinResult, string, error)
	DecideAs(ctx context.Context, id string, approve bool, who event.Actor) error
	Join(ctx context.Context, r fleet.JoinRequest) (fleet.JoinResult, error)
	TakeOffer(ctx context.Context, inv fleet.GroupInvite) (fleet.Group, error)
	Enter(ctx context.Context, host, code string) (fleet.Group, error)
	Ask(ctx context.Context, host string) (fleet.JoinPending, error)
	Admit(ctx context.Context, host, code string) error
	Allow(addr string) bool
}

// JoinRoutes gives the join routes. self gives this machine.
func JoinRoutes(j Joins, self func() fleet.GroupMember) []Route {
	r := joinRoutes{j, self}
	return slices.Concat(r.codes(), r.requests(), r.members())
}

type joinRoutes struct {
	joins Joins
	self  func() fleet.GroupMember
}

func (rt joinRoutes) codes() []Route {
	j := rt.joins
	return []Route{
		{Pattern: "POST /v1/group/invites", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			inv, err := j.Invite()
			groupReply(w, inv, err)
		}},
		{Pattern: "POST /v1/group/offers", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			inv, err := j.Offer()
			groupReply(w, inv, err)
		}},
	}
}

func (rt joinRoutes) requests() []Route {
	j := rt.joins
	decide := func(approve bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			// A person approves a device, also through the CLI of an agent.
			who := event.Actor{Type: event.ActorHuman, Via: WhoCalls(r, rt.self().Machine).Via}
			groupReply(w, map[string]bool{"ok": true}, j.DecideAs(r.Context(), r.PathValue("id"), approve, who))
		}
	}
	return []Route{
		{Pattern: "POST /v1/group/requests", Access: Public, Handle: Limited(j.Allow, func(w http.ResponseWriter, r *http.Request) {
			var req fleet.JoinRequest
			if err := readGroupBody(r, &req); err != nil {
				groupError(w, err)
				return
			}
			if req.Code != "" {
				groupError(w, fleet.ErrBadInput)
				return
			}
			p, err := j.Request(req)
			groupReply(w, p, err)
		})},
		{Pattern: "GET /v1/group/requests", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			WriteJSON(w, http.StatusOK, j.Pending())
		}},
		{Pattern: "GET /v1/group/requests/{id}", Access: Public, Handle: rt.poll},
		{Pattern: "POST /v1/group/requests/{id}/approve", Access: HostOnly, Handle: decide(true)},
		{Pattern: "POST /v1/group/requests/{id}/deny", Access: HostOnly, Handle: decide(false)},
	}
}

func (rt joinRoutes) poll(w http.ResponseWriter, r *http.Request) {
	res, status, err := rt.joins.Poll(r.PathValue("id"), r.URL.Query().Get("nonce"))
	switch {
	case err != nil:
		groupError(w, err)
	case status == fleet.StatusApproved:
		WriteJSON(w, http.StatusOK, res)
	case status == fleet.StatusDenied:
		WriteJSON(w, http.StatusForbidden, groupErrorBody{Status: status, Error: fleet.ErrDenied.Error()})
	case status == fleet.StatusExpired:
		WriteJSON(w, http.StatusGone, groupErrorBody{Status: status, Error: fleet.ErrExpired.Error()})
	default:
		WriteJSON(w, http.StatusAccepted, groupErrorBody{Status: status})
	}
}

func (rt joinRoutes) members() []Route {
	j := rt.joins
	return []Route{
		{Pattern: "POST /v1/group/join", Access: Public, Handle: Limited(j.Allow, func(w http.ResponseWriter, r *http.Request) {
			var req fleet.JoinRequest
			if err := readGroupBody(r, &req); err != nil {
				groupError(w, err)
				return
			}
			res, err := j.Join(r.Context(), req)
			groupReply(w, res, err)
		})},
		{Pattern: "POST /v1/group/offer", Access: Public, Handle: Limited(j.Allow, func(w http.ResponseWriter, r *http.Request) {
			var inv fleet.GroupInvite
			if err := readGroupBody(r, &inv); err != nil {
				groupError(w, err)
				return
			}
			g, err := j.TakeOffer(r.Context(), inv)
			groupReply(w, g, err)
		})},
		{Pattern: "POST /v1/group/enter", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host, Code string }
			if err := readGroupBody(r, &in); err != nil {
				groupError(w, err)
				return
			}
			g, err := j.Enter(r.Context(), in.Host, in.Code)
			groupReply(w, g, err)
		}},
		{Pattern: "POST /v1/group/ask", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host string }
			if err := readGroupBody(r, &in); err != nil {
				groupError(w, err)
				return
			}
			p, err := j.Ask(r.Context(), in.Host)
			groupReply(w, p, err)
		}},
		{Pattern: "POST /v1/group/admit", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host, Code string }
			if err := readGroupBody(r, &in); err != nil {
				groupError(w, err)
				return
			}
			groupReply(w, map[string]bool{"ok": true}, j.Admit(r.Context(), in.Host, in.Code))
		}},
	}
}

// Limited applies the rate limit allow of the public join routes, for each peer address.
func Limited(allow func(addr string) bool, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allow(r.RemoteAddr) {
			groupError(w, fleet.ErrRate)
			return
		}
		h(w, r)
	}
}

// Roster is the group of this machine (fleet.Roster).
type Roster interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
	Device(id string) (fleet.GroupDevice, bool)
	TakeRekey(from, token, secret string) error
	Credential(deviceID string) (fleet.DeviceCredential, error)
	Issue(d fleet.GroupDevice) (fleet.DeviceCredential, error)
	Remove(machineOrDevice string) error
	Rotate() error
}

// Syncer changes the group on the calls of the roster routes (fleet.Syncer).
type Syncer interface {
	LeaveDevice(ctx context.Context, id string, who event.Actor) error
	RemovedDevice(ctx context.Context, d fleet.GroupDevice, who event.Actor)
	Poke(machine string, addr netip.Addr)
	MoveHome(ctx context.Context, machine string, who event.Actor) (fleet.HomeMove, error)
	Windows() bool
	RecoverHome(ctx context.Context, from string, force bool, who event.Actor) (fleet.HomeRecovery, error)
	CopyStores(ctx context.Context) (fleet.HomeMove, error)
	Peers(ctx context.Context) ([]fleet.Peer, error)
}

// GroupRoutes gives the roster routes. discover gives the daemons that answer on the peers.
func GroupRoutes(r Roster, s Syncer, discover func(context.Context, []fleet.Peer) any) []Route {
	g := groupRoutes{r, s, discover}
	return slices.Concat(g.roster(), g.devices(), g.home())
}

type groupRoutes struct {
	group    Roster
	syncer   Syncer
	discover func(context.Context, []fleet.Peer) any
}

func (rt groupRoutes) who(r *http.Request) event.Actor { return WhoCalls(r, rt.group.Self().Machine) }

// daemonCaller gives the caller when it is a daemon of the group on Tailscale.
func daemonCaller(r *http.Request) (Caller, bool) {
	c, ok := CallerFrom(r.Context())
	return c, ok && !c.Loopback && c.IsDaemon() && c.Machine != ""
}

// errDaemonOnly is the 403 of a route between daemons.
const errDaemonOnly = "group: only a daemon of the group can call this route"

func (rt groupRoutes) roster() []Route {
	ok := map[string]bool{"ok": true}
	return []Route{
		{Pattern: "GET /v1/group", Access: Member, Handle: rt.snapshot},
		{Pattern: "POST /v1/group/poke", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, isDaemon := daemonCaller(r)
			if !isDaemon {
				WriteError(w, http.StatusForbidden, errDaemonOnly)
				return
			}
			rt.syncer.Poke(c.Machine, c.Addr)
			WriteJSON(w, http.StatusOK, ok)
		}},
		{Pattern: "POST /v1/group/rekey", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, isDaemon := daemonCaller(r)
			if !isDaemon {
				WriteError(w, http.StatusForbidden, errDaemonOnly)
				return
			}
			var in fleet.RekeyBody
			if err := readGroupBody(r, &in); err != nil {
				groupError(w, err)
				return
			}
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			groupReply(w, ok, rt.group.TakeRekey(c.Machine, token, in.Secret))
		}},
		{Pattern: "POST /v1/group/rotate", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			groupReply(w, ok, rt.group.Rotate())
		}},
		{Pattern: "GET /v1/group/peers", Access: HostOnly, Handle: rt.peers},
	}
}

func (rt groupRoutes) snapshot(w http.ResponseWriter, r *http.Request) {
	g, found := rt.group.Snapshot()
	if !found {
		groupError(w, fleet.ErrNoGroup)
		return
	}
	// An old app cannot decode a later kind: it gets the cli and web devices only when it asks.
	if c, _ := CallerFrom(r.Context()); !c.IsDaemon() && r.URL.Query().Get("devices") != "all" {
		g.Devices = slices.DeleteFunc(g.Devices, func(d fleet.GroupDevice) bool { return d.Kind == fleet.DeviceCLI || d.Kind == fleet.DeviceWeb })
	}
	WriteJSON(w, http.StatusOK, g)
}

func (rt groupRoutes) peers(w http.ResponseWriter, r *http.Request) {
	peers, err := rt.syncer.Peers(r.Context())
	if errors.Is(err, fleet.ErrTailscaleDown) {
		WriteError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "tailscale: "+err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, rt.discover(r.Context(), peers))
}

func (rt groupRoutes) devices() []Route {
	ok := map[string]bool{"ok": true}
	return []Route{
		{Pattern: "POST /v1/group/leave", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, found := CallerFrom(r.Context())
			if !found || c.Loopback {
				groupError(w, fleet.ErrNotFound)
				return
			}
			groupReply(w, ok, rt.syncer.LeaveDevice(r.Context(), c.DeviceID, rt.who(r)))
		}},
		{Pattern: "POST /v1/group/renew", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, found := CallerFrom(r.Context())
			if !found || c.Loopback {
				groupError(w, fleet.ErrNotFound)
				return
			}
			cred, err := rt.group.Credential(c.DeviceID)
			groupReply(w, cred, err)
		}},
		{Pattern: "POST /v1/group/devices", Access: HostOnly, Handle: rt.addDevice},
		{Pattern: "DELETE /v1/group/members/{machine}", Access: HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			groupReply(w, ok, rt.group.Remove(r.PathValue("machine")))
		}},
		{Pattern: "DELETE /v1/group/devices/{id}", Access: HostOnly, Handle: rt.removeDevice},
	}
}

func (rt groupRoutes) addDevice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string           `json:"name"`
		Kind fleet.DeviceKind `json:"kind"`
	}
	if err := readGroupBody(r, &in); err != nil {
		groupError(w, err)
		return
	}
	if in.Kind != "" && in.Kind != fleet.DeviceApp {
		groupError(w, fleet.ErrBadInput)
		return
	}
	cred, err := rt.group.Issue(fleet.GroupDevice{Name: in.Name, Kind: fleet.DeviceApp})
	groupReply(w, cred, err)
}

func (rt groupRoutes) removeDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, known := rt.group.Device(id)
	// Remove takes a machine name too, so a paired browser names a browser.
	if c, _ := CallerFrom(r.Context()); c.IsWeb() && !c.Loopback && (!known || d.Kind != fleet.DeviceWeb) {
		WriteError(w, http.StatusForbidden, "A paired browser removes only a browser.")
		return
	}
	err := rt.group.Remove(id)
	if err == nil && known {
		rt.syncer.RemovedDevice(r.Context(), d, rt.who(r))
	}
	groupReply(w, map[string]bool{"ok": true}, err)
}

func (rt groupRoutes) home() []Route {
	return []Route{
		{Pattern: "POST /v1/group/home", Access: HostOnly, Handle: rt.moveHome},
		{Pattern: "POST /v1/group/take-home", Access: Member, Handle: rt.takeHome},
		{Pattern: "POST /v1/group/recover-home", Access: HostOnly, Handle: rt.recoverHome},
	}
}

func (rt groupRoutes) moveHome(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Machine string `json:"machine"`
	}
	if err := readGroupBody(r, &in); err != nil {
		groupError(w, err)
		return
	}
	out, err := rt.syncer.MoveHome(r.Context(), in.Machine, rt.who(r))
	homeReply(w, out, err)
}

// takeHome is the order of the home daemon to copy its stores to this machine.
func (rt groupRoutes) takeHome(w http.ResponseWriter, r *http.Request) {
	c, isDaemon := daemonCaller(r)
	g, _ := rt.group.Snapshot()
	if !isDaemon || c.Machine != g.Home {
		WriteError(w, http.StatusForbidden, "group: only the home daemon can order a copy of its stores")
		return
	}
	out, err := rt.syncer.CopyStores(r.Context())
	switch {
	case app.Conflict.Of(err):
		Fail(w, err)
	case err != nil:
		WriteError(w, http.StatusBadGateway, err.Error())
	default:
		WriteJSON(w, http.StatusOK, out)
	}
}

func (rt groupRoutes) recoverHome(w http.ResponseWriter, r *http.Request) {
	// A Windows machine refuses before it reads the body.
	if rt.syncer.Windows() {
		WriteError(w, http.StatusConflict, fleet.NoWindowsHome)
		return
	}
	var in struct {
		From  string `json:"from"`
		Force bool   `json:"force"`
	}
	if err := readGroupBody(r, &in); err != nil {
		groupError(w, err)
		return
	}
	out, err := rt.syncer.RecoverHome(r.Context(), in.From, in.Force, rt.who(r))
	homeReply(w, out, err)
}

// homeReply is groupReply for a change of the home, which can also refuse or fail to copy.
func homeReply(w http.ResponseWriter, v any, err error) {
	var refusal *fleet.HomeRefusal
	var failed *fleet.CopyError
	var conflict *app.Refusal
	switch {
	case errors.As(err, &refusal):
		WriteJSON(w, http.StatusConflict, refusal)
	case errors.As(err, &failed):
		WriteError(w, http.StatusBadGateway, failed.Error())
	case errors.As(err, &conflict):
		Fail(w, conflict)
	default:
		groupReply(w, v, err)
	}
}

// groupErrorBody is the body of an answer of a group route that is not 2xx.
type groupErrorBody struct {
	Error  string `json:"error,omitempty"`
	Status string `json:"status,omitempty"`
}

func groupStatus(err error) int {
	switch {
	case errors.Is(err, fleet.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, fleet.ErrBadCode), errors.Is(err, fleet.ErrDenied), errors.Is(err, fleet.ErrDaemonLeave):
		return http.StatusForbidden
	case errors.Is(err, fleet.ErrExpired):
		return http.StatusGone
	case errors.Is(err, fleet.ErrRate), errors.Is(err, fleet.ErrBusy):
		return http.StatusTooManyRequests
	case errors.Is(err, fleet.ErrInGroup), errors.Is(err, fleet.ErrDecided), errors.Is(err, fleet.ErrConflict),
		errors.Is(err, fleet.ErrNoGroup), errors.Is(err, fleet.ErrOtherGroup):
		return http.StatusConflict
	case errors.Is(err, fleet.ErrBadInput), errors.Is(err, fleet.ErrSelf):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func groupError(w http.ResponseWriter, err error) {
	WriteJSON(w, groupStatus(err), groupErrorBody{Error: err.Error()})
}

// groupReply writes v, or err. An error answer of a different machine is a 502 with the status of that answer.
func groupReply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		var re *fleet.RemoteError
		if errors.As(err, &re) {
			var b groupErrorBody
			_ = json.Unmarshal(re.Body, &b) // an answer with no JSON has no status
			WriteJSON(w, http.StatusBadGateway, groupErrorBody{Error: err.Error(), Status: b.Status})
			return
		}
		groupError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

// readGroupBody reads a body of the group routes. A newer daemon can send fields that this one does not know.
func readGroupBody(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil {
		return fmt.Errorf("%w: %v", fleet.ErrBadInput, err)
	}
	return nil
}

// LeaseBook is the leases of the home (fleet.LeaseBook).
type LeaseBook interface {
	Acquire(name string, r fleet.LeaseRequest) (fleet.Lease, error)
	Release(name, holder string) error
	Get(name string) (fleet.Lease, bool)
}

// HomeGroup is the group as the routes of the home read it (fleet.Roster).
type HomeGroup interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
}

// notHome is the 409 body when this daemon does not serve a route of the home. Home is the machine that does.
// Cloud is set when the cloud hub does.
type notHome struct {
	Error string            `json:"error"`
	Home  string            `json:"home,omitempty"`
	Cloud *fleet.GroupCloud `json:"cloud,omitempty"`
}

// onHome answers 409 when this machine is not the home of a group. With cloud true, a group with a cloud also
// gets 409.
func onHome(g HomeGroup, cloud bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, ok := g.Snapshot()
		switch {
		case !ok:
			WriteJSON(w, http.StatusConflict, notHome{Error: "this machine has no group"})
		case cloud && s.Cloud != nil:
			WriteJSON(w, http.StatusConflict, notHome{Error: "the cloud is home", Cloud: s.Cloud})
		case s.Home != g.Self().Machine:
			WriteJSON(w, http.StatusConflict, notHome{Error: s.Home + " is home", Home: s.Home})
		default:
			next(w, r)
		}
	}
}

// LeaseRoutes serves the leases on the home member of the group, also when the group has a cloud.
func LeaseRoutes(book LeaseBook, g HomeGroup) []Route {
	l := leaseRoutes{book, g}
	return []Route{
		{Pattern: "POST /v1/leases/{name}", Access: Member, Handle: onHome(g, false, l.acquire)},
		{Pattern: "DELETE /v1/leases/{name}", Access: Member, Handle: onHome(g, false, l.release)},
		{Pattern: "GET /v1/leases/{name}", Access: Member, Handle: onHome(g, false, l.get)},
	}
}

type leaseRoutes struct {
	book  LeaseBook
	group HomeGroup
}

// mayHold tells if the caller can hold the automations: loopback, or an app of the home machine.
// ok is false when the request has no caller.
func mayHold(c Caller, ok bool, home string) bool {
	return c.Loopback || ok && c.Kind == string(fleet.DeviceApp) && c.Machine == home
}

func (rt leaseRoutes) acquire(w http.ResponseWriter, r *http.Request) {
	g, _ := rt.group.Snapshot()
	c, ok := CallerFrom(r.Context())
	if !mayHold(c, ok, g.Home) {
		WriteJSON(w, http.StatusForbidden, notHome{Error: "Only the app on " + g.Home + " runs the automations.", Home: g.Home})
		return
	}
	var lr fleet.LeaseRequest
	if !Decode(w, r, 1<<16, "bad json: ", &lr) {
		return
	}
	// The route sets take, so the home app replaces a holder from before this rule.
	lr.Take = true
	if r.URL.Query().Get("reads") == fleet.ReadsDaemon {
		lr.Reads = fleet.ReadsDaemon
	}
	l, err := rt.book.Acquire(r.PathValue("name"), lr)
	switch {
	case errors.Is(err, fleet.ErrBadLease):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, l)
	}
}

func (rt leaseRoutes) release(w http.ResponseWriter, r *http.Request) {
	err := rt.book.Release(r.PathValue("name"), r.URL.Query().Get("holder"))
	switch {
	case errors.Is(err, fleet.ErrNotHolder):
		WriteError(w, http.StatusForbidden, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (rt leaseRoutes) get(w http.ResponseWriter, r *http.Request) {
	l, ok := rt.book.Get(r.PathValue("name"))
	if !ok {
		WriteError(w, http.StatusNotFound, "nobody holds the lease")
		return
	}
	WriteJSON(w, http.StatusOK, l)
}

// StateKeeper keeps who has the state of the automatic work (fleet.Keeper).
type StateKeeper interface {
	State() fleet.StateOwner
	HandOver(who event.Actor) error
}

// StateOwnerRoutes gives the state-owner routes on the home. self is the machine of the keeper.
func StateOwnerRoutes(k StateKeeper, self string, g HomeGroup) []Route {
	return []Route{
		{Pattern: "GET /v1/state-owner", Access: Member, Handle: onHome(g, false, func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, k.State())
		})},
		// It lets in the caller that can hold the lease now, but no agent.
		{Pattern: "POST /v1/state-owner", Access: Member, Handle: onHome(g, false, func(w http.ResponseWriter, r *http.Request) {
			c, ok := CallerFrom(r.Context())
			who := WhoCalls(r, self)
			switch {
			case !mayHold(c, ok, self):
				WriteError(w, http.StatusForbidden, "Only the CLI on "+self+" gives the state to the daemon.")
			case who.Type == event.ActorAgent:
				WriteError(w, http.StatusForbidden, "An agent cannot run group take-state. Ask the user to run it.")
			default:
				if err := k.HandOver(who); err != nil {
					Fail(w, err)
					return
				}
				WriteJSON(w, http.StatusOK, k.State())
			}
		})},
	}
}

// StoreRecords is the op log of the home store (fleet.Records).
type StoreRecords interface {
	Pull(after, limit int) (fleet.StorePull, error)
	DecodeOps(body []byte) ([]fleet.StoreOp, error)
	Apply(ops []fleet.StoreOp) (fleet.StoreApplyResult, error)
}

// StoreRoutes serves the store API of the cloud hub on the home daemon. A member that is not home gets 409, and so
// does a group with a cloud.
func StoreRoutes(records StoreRecords, g HomeGroup) []Route {
	return []Route{
		{Pattern: "GET /v1/store/ops", Access: Member, Handle: onHome(g, true, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			after, _ := strconv.Atoi(q.Get("after"))
			limit := fleet.StorePageLimit
			if s := q.Get("limit"); s != "" {
				limit, _ = strconv.Atoi(s)
				limit = min(max(limit, 1), fleet.StorePageLimit)
			}
			p, err := records.Pull(max(after, 0), limit)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			WriteJSON(w, http.StatusOK, p)
		})},
		{Pattern: "POST /v1/store/ops", Access: Member, Handle: onHome(g, true, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
			if err != nil {
				WriteError(w, http.StatusBadRequest, "bad json")
				return
			}
			ops, err := records.DecodeOps(body)
			if err != nil {
				WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			res, err := records.Apply(ops)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			WriteJSON(w, http.StatusOK, res)
		})},
	}
}
