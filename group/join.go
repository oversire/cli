package group

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Limits of the join flows.
const (
	InviteTTL    = 10 * time.Minute
	RequestTTL   = 5 * time.Minute
	MaxOpen      = 3 // open join requests
	RateLimit    = 5 // calls of the public join routes per peer address and RateWindow
	RateWindow   = time.Minute
	codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base 32
	codeLen      = 8
)

// Status values of a join request.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
)

// Pending is an open join request, for `oversire group requests` and the app.
type Pending struct {
	Request   string          `json:"request"`
	Machine   string          `json:"machine"`
	Host      string          `json:"host"`
	Kind      wire.DeviceKind `json:"kind"`
	Confirm   string          `json:"confirm"`
	ExpiresAt time.Time       `json:"expiresAt"`
}

type request struct {
	wire.JoinRequest
	id, confirm string
	expires     time.Time
	state       string
	result      wire.JoinResult
}

// Rows writes the rows of the daemon (capture.Writer).
type Rows interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

// Joins runs the join flows: codes (invite, offer) and requests that wait for approval.
type Joins struct {
	Rows Rows // device.paired; nil writes no rows

	store     *Store
	notify    func(any) // a frame to the loopback WebSocket clients
	clock     func() time.Time
	peers     peerClient
	pollEvery time.Duration

	mu       sync.Mutex
	invites  map[string]time.Time // codes that admit a machine to this group
	offers   map[string]time.Time // codes that let a member pull this machine into its group
	requests map[string]*request
	hits     map[string][]time.Time
}

func NewJoins(store *Store, notify func(any), clock func() time.Time) *Joins {
	if clock == nil {
		clock = time.Now
	}
	if notify == nil {
		notify = func(any) {}
	}
	return &Joins{store: store, notify: notify, clock: clock, peers: peerClient{&http.Client{Timeout: 15 * time.Second}},
		pollEvery: time.Second, invites: map[string]time.Time{}, offers: map[string]time.Time{},
		requests: map[string]*request{}, hits: map[string][]time.Time{}}
}

// Invite makes a one-use code for a new machine.
func (j *Joins) Invite() (wire.GroupInvite, error) {
	if _, ok := j.store.Snapshot(); !ok {
		return wire.GroupInvite{}, ErrNoGroup
	}
	return j.code(j.invites)
}

// Offer makes a one-use code that a member uses to add this machine (`oversire group request-code`).
func (j *Joins) Offer() (wire.GroupInvite, error) {
	if !j.store.Alone() {
		return wire.GroupInvite{}, ErrInGroup
	}
	return j.code(j.offers)
}

func (j *Joins) code(into map[string]time.Time) (wire.GroupInvite, error) {
	c := newCode()
	exp := j.clock().Add(InviteTTL).UTC()
	j.mu.Lock()
	into[c] = exp
	j.mu.Unlock()
	self := j.store.Self()
	return wire.GroupInvite{Code: FormatCode(c), Via: via(self.Host, self.Port), ExpiresAt: exp}, nil
}

// Join admits the machine or app of r when its code is a valid invite. The code is then used.
func (j *Joins) Join(ctx context.Context, r wire.JoinRequest) (wire.JoinResult, error) {
	if !j.take(j.invites, r.Code) {
		return wire.JoinResult{}, ErrBadCode
	}
	res, err := j.store.Admit(r)
	if err == nil {
		j.paired(ctx, res, "code", server.Who{Type: wire.ActorSystem, Via: "daemon"})
	}
	return res, err
}

// paired writes the device.paired row of a join result. by is code or approval.
func (j *Joins) paired(ctx context.Context, res wire.JoinResult, by string, who server.Who) {
	if j.Rows == nil {
		return
	}
	id := res.Credential.DeviceID
	i := slices.IndexFunc(res.Group.Devices, func(d wire.GroupDevice) bool { return d.DeviceID == id })
	if i < 0 {
		return
	}
	j.Rows.AddFor(ctx, wire.DaemonSession{}, deviceRow(res.Group.Devices[i], wire.KindDevicePaired, "paired",
		"Paired "+res.Group.Devices[i].Name, map[string]string{"by": by}, who, j.clock()))
}

// deviceRow is the device row of d with the event kind kind. more is the payload that is special to the kind.
func deviceRow(d wire.GroupDevice, kind, suffix, summary string, more map[string]string, who server.Who, at time.Time) wire.EventDraft {
	m := map[string]string{"deviceId": d.DeviceID, "name": d.Name, "kind": string(d.Kind), "machine": d.Machine}
	maps.Copy(m, more)
	payload, _ := json.Marshal(m)
	return wire.EventDraft{ID: "device:" + d.DeviceID + ":" + suffix, At: at, Kind: kind, ActorType: who.Type, Actor: who.Name,
		Via: who.Via, Summary: summary, Payload: payload}
}

// AddBrowser adds the paired browser name with the access a, and writes its device.paired row.
func (j *Joins) AddBrowser(ctx context.Context, name string, a wire.WebAccess, who server.Who) (wire.GroupDevice, error) {
	d, err := j.store.AddWeb(name)
	if err == nil && j.Rows != nil {
		j.Rows.AddFor(ctx, wire.DaemonSession{}, deviceRow(d, wire.KindDevicePaired, "paired", "Paired "+d.Name,
			map[string]string{"by": "code", "access": string(a)}, who, j.clock()))
	}
	return d, err
}

// AccessChanged writes the device.access_changed row of the paired browser d.
func (j *Joins) AccessChanged(ctx context.Context, d wire.GroupDevice, a wire.WebAccess, who server.Who) {
	if j.Rows == nil {
		return
	}
	level := "full access"
	if a == wire.WebAnswer {
		level = "read and answer"
	}
	at := j.clock()
	j.Rows.AddFor(ctx, wire.DaemonSession{}, deviceRow(d, wire.KindDeviceAccessChanged, "access:"+strconv.FormatInt(at.UnixMilli(), 10),
		"Changed "+d.Name+" to "+level, map[string]string{"access": string(a)}, who, at))
}

// take uses a code. It gives false for an unknown or expired code.
func (j *Joins) take(from map[string]time.Time, code string) bool {
	c := NormalizeCode(code)
	j.mu.Lock()
	defer j.mu.Unlock()
	exp, ok := from[c]
	delete(from, c)
	return ok && j.clock().Before(exp)
}

// Request opens a join request that waits for approval on this machine. The loopback clients get a joinRequest frame.
func (j *Joins) Request(r wire.JoinRequest) (wire.JoinPending, error) {
	if r.Machine == "" || len(r.Nonce) < 8 {
		return wire.JoinPending{}, ErrBadInput
	}
	if _, ok := j.store.Snapshot(); !ok {
		return wire.JoinPending{}, ErrNoGroup
	}
	j.mu.Lock()
	j.pruneLocked()
	open := 0
	for _, q := range j.requests {
		if q.state == StatusPending && j.clock().Before(q.expires) {
			open++
		}
	}
	if open >= MaxOpen {
		j.mu.Unlock()
		return wire.JoinPending{}, ErrBusy
	}
	if r.Kind == "" {
		r.Kind = wire.DeviceDaemon
	}
	if !knownKind(r.Kind) {
		j.mu.Unlock()
		return wire.JoinPending{}, ErrBadInput
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(10000))
	q := &request{JoinRequest: r, id: "r-" + wire.RandomHex(4), confirm: fmt.Sprintf("%04d", n.Int64()),
		expires: j.clock().Add(RequestTTL).UTC(), state: StatusPending}
	j.requests[q.id] = q
	j.mu.Unlock()
	j.notify(map[string]any{"type": "joinRequest", "request": q.id, "machine": r.Machine, "host": r.Host,
		"kind": r.Kind, "confirm": q.confirm, "expiresAt": q.expires})
	return wire.JoinPending{Request: q.id, Confirm: q.confirm, ExpiresAt: q.expires}, nil
}

// Pending lists the open join requests.
func (j *Joins) Pending() []Pending {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pruneLocked()
	out := []Pending{}
	for _, q := range j.requests {
		if q.state == StatusPending && j.clock().Before(q.expires) {
			out = append(out, Pending{Request: q.id, Machine: q.Machine, Host: q.Host, Kind: q.Kind, Confirm: q.confirm, ExpiresAt: q.expires})
		}
	}
	slices.SortFunc(out, func(a, b Pending) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	return out
}

// Decide approves or denies a join request.
func (j *Joins) Decide(id string, approve bool) error {
	return j.decide(context.Background(), id, approve, server.Who{Type: wire.ActorHuman, Via: "daemon"})
}

// decide is Decide. who is the caller for the device.paired row.
func (j *Joins) decide(ctx context.Context, id string, approve bool, who server.Who) error {
	j.mu.Lock()
	q, ok := j.requests[id]
	switch {
	case !ok:
		j.mu.Unlock()
		return ErrNotFound
	case !j.clock().Before(q.expires):
		j.mu.Unlock()
		return ErrExpired
	case q.state != StatusPending:
		j.mu.Unlock()
		return ErrDecided
	}
	if !approve {
		q.state = StatusDenied
		j.mu.Unlock()
		return nil
	}
	r := q.JoinRequest
	j.mu.Unlock()
	res, err := j.store.Admit(r)
	if err != nil {
		return err
	}
	j.mu.Lock()
	q.state, q.result = StatusApproved, res
	j.mu.Unlock()
	j.paired(ctx, res, "approval", who)
	return nil
}

// Poll gives the result of a join request to the machine that made it. status is pending, approved, denied or expired.
func (j *Joins) Poll(id, nonce string) (wire.JoinResult, string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	q, ok := j.requests[id]
	if !ok || subtle.ConstantTimeCompare([]byte(q.Nonce), []byte(nonce)) != 1 {
		return wire.JoinResult{}, "", ErrNotFound
	}
	if q.state == StatusApproved {
		return q.result, StatusApproved, nil
	}
	if !j.clock().Before(q.expires) {
		return wire.JoinResult{}, StatusExpired, nil
	}
	return wire.JoinResult{}, q.state, nil
}

// pruneLocked drops requests some time after they expire, so that a late poll still reads "expired".
func (j *Joins) pruneLocked() {
	now := j.clock()
	for id, q := range j.requests {
		if now.Sub(q.expires) > RequestTTL {
			delete(j.requests, id)
		}
	}
	for _, m := range []map[string]time.Time{j.invites, j.offers} {
		for c, exp := range m {
			if !now.Before(exp) {
				delete(m, c)
			}
		}
	}
}

// allow counts a call of a public join route from addr.
func (j *Joins) allow(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	now := j.clock()
	j.mu.Lock()
	defer j.mu.Unlock()
	hits := slices.DeleteFunc(j.hits[host], func(t time.Time) bool { return now.Sub(t) >= RateWindow })
	if len(hits) >= RateLimit {
		j.hits[host] = hits
		return false
	}
	j.hits[host] = append(hits, now)
	return true
}

// selfRequest is the join request of this daemon.
func (j *Joins) selfRequest(code string) wire.JoinRequest {
	m := j.store.Self()
	n := make([]byte, 8)
	rand.Read(n)
	return wire.JoinRequest{Code: code, Machine: m.Machine, Host: m.Host, Addrs: m.Addrs, Port: m.Port, Roles: m.Roles,
		Kind: wire.DeviceDaemon, Nonce: hex.EncodeToString(n)}
}

// Enter joins the group of the member at host with a code from that member (`oversire join`).
func (j *Joins) Enter(ctx context.Context, host, code string) (wire.Group, error) {
	if !j.store.Alone() {
		return wire.Group{}, ErrInGroup
	}
	var res wire.JoinResult
	base := Endpoint(host, j.store.Self().Port)
	if _, err := j.peers.do(ctx, http.MethodPost, base+"/v1/group/join", "", j.selfRequest(code), &res); err != nil {
		return wire.Group{}, fmt.Errorf("join %s: %w", host, err)
	}
	if err := j.store.Adopt(res); err != nil {
		return wire.Group{}, err
	}
	g, _ := j.store.Snapshot()
	return g, nil
}

// Ask sends a join request to the member at host, and polls for the decision in the background.
// The loopback clients get a joinResult frame with the status at the end.
func (j *Joins) Ask(ctx context.Context, host string) (wire.JoinPending, error) {
	if !j.store.Alone() {
		return wire.JoinPending{}, ErrInGroup
	}
	r := j.selfRequest("")
	base := Endpoint(host, j.store.Self().Port)
	var p wire.JoinPending
	if _, err := j.peers.do(ctx, http.MethodPost, base+"/v1/group/requests", "", r, &p); err != nil {
		return p, fmt.Errorf("ask %s: %w", host, err)
	}
	go j.await(base, host, p, r.Nonce)
	return p, nil
}

func (j *Joins) await(base, host string, p wire.JoinPending, nonce string) {
	ctx, cancel := context.WithTimeout(context.Background(), p.ExpiresAt.Sub(j.clock())+30*time.Second)
	defer cancel()
	status, err := j.poll(ctx, base, p.Request, nonce)
	msg := map[string]any{"type": "joinResult", "host": host, "request": p.Request, "status": status}
	if err != nil {
		msg["error"] = err.Error()
	}
	j.notify(msg)
}

// poll asks for the decision each pollEvery. With an approval, it adopts the group.
func (j *Joins) poll(ctx context.Context, base, id, nonce string) (string, error) {
	t := time.NewTicker(j.pollEvery)
	defer t.Stop()
	for {
		res, status, err := PollJoin(ctx, j.peers.http, base, id, nonce)
		switch {
		case err == nil && status == StatusApproved:
			return status, j.store.Adopt(res)
		case err == nil && status != StatusPending:
			return status, nil
		}
		select {
		case <-ctx.Done():
			return StatusExpired, ctx.Err()
		case <-t.C:
		}
	}
}

// TakeOffer runs on the machine without a group: a member sent the code of `group request-code` and its address.
// This machine then joins the group of that member by code.
func (j *Joins) TakeOffer(ctx context.Context, inv wire.GroupInvite) (wire.Group, error) {
	if !j.store.Alone() {
		return wire.Group{}, ErrInGroup
	}
	if inv.Via == "" || !j.take(j.offers, inv.Code) {
		return wire.Group{}, ErrBadCode
	}
	return j.Enter(ctx, inv.Via, inv.Code)
}

// Admit adds the machine at host that showed code (`oversire group admit`). The code becomes an invite of this
// group, and the machine joins with it.
func (j *Joins) Admit(ctx context.Context, host, code string) error {
	if _, ok := j.store.Snapshot(); !ok {
		return ErrNoGroup
	}
	c := NormalizeCode(code)
	if len(c) != codeLen {
		return ErrBadCode
	}
	exp := j.clock().Add(InviteTTL).UTC()
	j.mu.Lock()
	j.invites[c] = exp
	j.mu.Unlock()
	self := j.store.Self()
	inv := wire.GroupInvite{Code: FormatCode(c), Via: via(self.Host, self.Port), ExpiresAt: exp}
	if _, err := j.peers.do(ctx, http.MethodPost, Endpoint(host, self.Port)+"/v1/group/offer", "", inv, nil); err != nil {
		j.mu.Lock()
		delete(j.invites, c)
		j.mu.Unlock()
		return fmt.Errorf("admit %s: %w", host, err)
	}
	return nil
}

// Routes gives the join routes.
func (j *Joins) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/group/invites", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			inv, err := j.Invite()
			reply(w, inv, err)
		}},
		{Pattern: "POST /v1/group/offers", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			inv, err := j.Offer()
			reply(w, inv, err)
		}},
		{Pattern: "POST /v1/group/requests", Access: server.Public, Handle: j.Limited(func(w http.ResponseWriter, r *http.Request) {
			var req wire.JoinRequest
			if err := readJSON(r, &req); err != nil {
				writeErr(w, err)
				return
			}
			if req.Code != "" {
				writeErr(w, ErrBadInput)
				return
			}
			p, err := j.Request(req)
			reply(w, p, err)
		})},
		{Pattern: "GET /v1/group/requests", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			server.WriteJSON(w, http.StatusOK, j.Pending())
		}},
		{Pattern: "GET /v1/group/requests/{id}", Access: server.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
			res, status, err := j.Poll(r.PathValue("id"), r.URL.Query().Get("nonce"))
			switch {
			case err != nil:
				writeErr(w, err)
			case status == StatusApproved:
				server.WriteJSON(w, http.StatusOK, res)
			case status == StatusDenied:
				server.WriteJSON(w, http.StatusForbidden, errorBody{Status: status, Error: ErrDenied.Error()})
			case status == StatusExpired:
				server.WriteJSON(w, http.StatusGone, errorBody{Status: status, Error: ErrExpired.Error()})
			default:
				server.WriteJSON(w, http.StatusAccepted, errorBody{Status: status})
			}
		}},
		{Pattern: "POST /v1/group/requests/{id}/approve", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			reply(w, map[string]bool{"ok": true}, j.decide(r.Context(), r.PathValue("id"), true, approver(r, j.store.Self().Machine)))
		}},
		{Pattern: "POST /v1/group/requests/{id}/deny", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			reply(w, map[string]bool{"ok": true}, j.decide(r.Context(), r.PathValue("id"), false, approver(r, j.store.Self().Machine)))
		}},
		{Pattern: "POST /v1/group/join", Access: server.Public, Handle: j.Limited(func(w http.ResponseWriter, r *http.Request) {
			var req wire.JoinRequest
			if err := readJSON(r, &req); err != nil {
				writeErr(w, err)
				return
			}
			res, err := j.Join(r.Context(), req)
			reply(w, res, err)
		})},
		{Pattern: "POST /v1/group/offer", Access: server.Public, Handle: j.Limited(func(w http.ResponseWriter, r *http.Request) {
			var inv wire.GroupInvite
			if err := readJSON(r, &inv); err != nil {
				writeErr(w, err)
				return
			}
			g, err := j.TakeOffer(r.Context(), inv)
			reply(w, g, err)
		})},
		{Pattern: "POST /v1/group/enter", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host, Code string }
			if err := readJSON(r, &in); err != nil {
				writeErr(w, err)
				return
			}
			g, err := j.Enter(r.Context(), in.Host, in.Code)
			reply(w, g, err)
		}},
		{Pattern: "POST /v1/group/ask", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host string }
			if err := readJSON(r, &in); err != nil {
				writeErr(w, err)
				return
			}
			p, err := j.Ask(r.Context(), in.Host)
			reply(w, p, err)
		}},
		{Pattern: "POST /v1/group/admit", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Host, Code string }
			if err := readJSON(r, &in); err != nil {
				writeErr(w, err)
				return
			}
			reply(w, map[string]bool{"ok": true}, j.Admit(r.Context(), in.Host, in.Code))
		}},
	}
}

// approver is the caller of an approve. A person approves a device, also through the CLI of an agent.
func approver(r *http.Request, self string) server.Who {
	return server.Who{Type: wire.ActorHuman, Via: server.WhoCalls(r, self).Via}
}

// Limited applies the rate limit of the public join routes, for each peer address.
func (j *Joins) Limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !j.allow(r.RemoteAddr) {
			writeErr(w, ErrRate)
			return
		}
		h(w, r)
	}
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		var re *RemoteError
		if errors.As(err, &re) {
			server.WriteJSON(w, http.StatusBadGateway, errorBody{Error: err.Error(), Status: re.Status})
			return
		}
		writeErr(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func newCode() string {
	b := make([]byte, codeLen)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(codeAlphabet))))
		b[i] = codeAlphabet[n.Int64()]
	}
	return string(b)
}

// NormalizeCode removes dashes and spaces, uses upper case, and maps O to 0 and I and L to 1.
func NormalizeCode(c string) string {
	c = strings.ToUpper(c)
	c = strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(c)
	return c
}

// FormatCode shows a code as XXXX-XXXX.
func FormatCode(c string) string {
	if len(c) != codeLen {
		return c
	}
	return c[:4] + "-" + c[4:]
}
