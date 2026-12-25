package link

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Sockets are the WebSocket clients of the daemon (server.Server).
type Sockets interface {
	Screens() []server.Screen
	SendScreen(id uint64, msg any) bool
	DeliverTo(match func(server.Caller) bool, msg any) int
	HasCaller(match func(server.Caller) bool) bool
	IsOwnAddr(a netip.Addr) bool
}

// Group gives the roster of this machine (group.Store).
type Group interface {
	Snapshot() (wire.Group, bool)
	Self() wire.GroupMember
}

// Events writes the rows of the daemon (capture.Writer).
type Events interface {
	AddFor(s wire.DaemonSession, d wire.EventDraft)
}

var (
	ErrNoApp          = errors.New("No OverSire app, shim or page is open.")
	ErrUnknownMachine = errors.New("No machine of the group has this name.")
)

// NotRunningError is a Mac of the group whose app is not connected.
type NotRunningError struct{ Machine string }

func (e *NotRunningError) Error() string { return "OverSire on " + e.Machine + " is not running." }

// NeedsUpdateError is an app that is connected but sends no presence: it is too old to open links.
type NeedsUpdateError struct{ Machine string }

func (e *NeedsUpdateError) Error() string { return "Update OverSire on " + e.Machine + "." }

// The most rows of /go/ links in a minute: the route needs no credential.
const goRows = 30

// Opener sends a route to a client of the daemon, and sends a /go/ link to the web app.
type Opener struct {
	Log *slog.Logger
	// Home gives the address of the home daemon when this daemon is a member. Nil: this daemon is the home.
	Home func() (base string, self bool)

	sockets Sockets
	book    *Book
	group   Group
	events  Events
	now     func() time.Time

	mu   sync.Mutex
	rows []time.Time // the /go/ rows of the last minute
}

func NewOpener(s Sockets, b *Book, g Group, ev Events, now func() time.Time) *Opener {
	return &Opener{Log: slog.Default(), sockets: s, book: b, group: g, events: ev, now: now}
}

// receiver is a client that can open a page: a shim, an app or a page.
type receiver struct {
	machine string
	page    bool
	inputAt time.Time
	send    func(msg any) bool
}

// receivers gives the clients that can open a page, the best first: a shim or an app before a page, then the
// latest input.
func (o *Opener) receivers(self string) (out []receiver) {
	for _, s := range o.sockets.Screens() {
		if !s.Links {
			continue
		}
		machine := s.Caller.Machine
		if machine == "" && s.Caller.Loopback {
			machine = self
		}
		out = append(out, receiver{cmp.Or(machine, s.Caller.Name), s.Caller.IsWeb(), s.InputAt,
			func(msg any) bool { return o.sockets.SendScreen(s.ID, msg) }})
	}
	for _, p := range o.book.All() {
		if o.sockets.HasCaller(p.Match) {
			out = append(out, receiver{p.Machine, false, p.InputAt, func(msg any) bool { return o.sockets.DeliverTo(p.Match, msg) > 0 }})
		}
	}
	page := map[bool]int{true: 1}
	slices.SortStableFunc(out, func(a, b receiver) int {
		return cmp.Or(cmp.Compare(page[a.page], page[b.page]), b.inputAt.Compare(a.inputAt))
	})
	return out
}

// Open sends the route to a client: one of the machine on, else the best one.
func (o *Opener) Open(p Path, on string, src wire.OpenSource, agent string) (wire.OpenResult, error) {
	g, _ := o.group.Snapshot()
	self := o.group.Self().Machine
	if on != "" && !knows(g, self, on) {
		return wire.OpenResult{}, ErrUnknownMachine
	}
	id := newID()
	frame := wire.OpenRouteFrame{Type: wire.FrameOpenRoute,
		Open: wire.OpenRoute{ID: id, Path: p.Route, Focus: p.Focus, Source: src, Daemon: self, Agent: agent}}
	how := wire.OpenByInput
	if on != "" {
		how = wire.OpenOn
	}
	for _, r := range o.receivers(self) {
		if on != "" && !strings.EqualFold(r.machine, on) || !r.send(frame) {
			continue
		}
		idle := max(0, int(o.now().Sub(r.inputAt).Seconds()))
		o.Log.Info("link open", "id", id, "route", p.Route, "machine", r.machine, "how", how, "source", src)
		o.write(id, p, r.machine, how, src, agent)
		return wire.OpenResult{ID: id, Machine: r.machine, How: how, Idle: &idle, Group: g.Name}, nil
	}
	switch {
	case on == "":
		return wire.OpenResult{}, ErrNoApp
	case o.sockets.HasCaller(func(c server.Caller) bool { return !c.IsDaemon() && !c.IsWeb() && strings.EqualFold(c.Machine, on) }):
		return wire.OpenResult{}, &NeedsUpdateError{on}
	}
	return wire.OpenResult{}, &NotRunningError{on}
}

func (o *Opener) write(id string, p Path, machine string, how wire.OpenHow, src wire.OpenSource, agent string) {
	if o.events == nil {
		return
	}
	fields := map[string]any{"route": p.Route, "source": src, "how": how}
	where := "in a browser"
	if machine != "" {
		fields["opened"], where = machine, "on "+machine
	}
	payload, _ := json.Marshal(fields)
	d := wire.EventDraft{ID: "link:" + id, At: o.now(), Kind: wire.KindLinkOpened, Item: p.Item(), ActorType: wire.ActorHuman,
		Via: string(src), Summary: fmt.Sprintf("Opened %s %s", p.Route, where), Payload: payload}
	if agent != "" {
		d.ActorType, d.Actor = wire.ActorAgent, agent
	}
	o.events.AddFor(wire.DaemonSession{}, d)
}

func knows(g wire.Group, self, machine string) bool {
	if strings.EqualFold(self, machine) {
		return true
	}
	return slices.ContainsFunc(g.Members, func(m wire.GroupMember) bool { return strings.EqualFold(m.Machine, machine) }) ||
		slices.ContainsFunc(g.Devices, func(d wire.GroupDevice) bool { return strings.EqualFold(d.Machine, machine) })
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "o-" + hex.EncodeToString(b)
}

// serveGo sends a /go/ link to the page of the web app, in the browser of the click. The home serves it: a member
// redirects to the home, and a browser on the home itself goes to loopback, where it needs no pairing.
func (o *Opener) serveGo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	p, err := ParsePath(r.PathValue("path"), r.URL.Query().Get("focus"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	to := "/ui/" + p.Route
	if p.Focus != "" {
		to += "?focus=" + url.QueryEscape(p.Focus)
	}
	base, self := "", true
	if o.Home != nil {
		base, self = o.Home()
	}
	click, _ := netip.ParseAddrPort(r.RemoteAddr)
	switch local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); {
	case !self:
		to = base + to
	case ok && !click.Addr().Unmap().IsLoopback() && o.sockets.IsOwnAddr(click.Addr()):
		if _, port, err := net.SplitHostPort(local.String()); err == nil {
			to = "http://127.0.0.1:" + port + to
		}
	}
	if r.Method != http.MethodHead && r.Header.Get("Sec-Purpose") != "prefetch" && o.allowRow() {
		o.write(newID(), p, "", wire.OpenByClick, wire.OpenWeb, "")
	}
	http.Redirect(w, r, to, http.StatusFound)
}

func (o *Opener) allowRow() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows = slices.DeleteFunc(o.rows, func(at time.Time) bool { return o.now().Sub(at) >= time.Minute })
	if len(o.rows) >= goRows {
		return false
	}
	o.rows = append(o.rows, o.now())
	return true
}

// Routes gives /go/ (Public), POST /v1/presence (an app) and POST /v1/open (loopback).
func (o *Opener) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /go/{path...}", Access: server.Public, Handle: o.serveGo},
		{Pattern: "POST /v1/presence", Access: server.Member, Handle: server.RefuseDaemon("Only an app sends its presence.", o.servePresence)},
		{Pattern: "POST /v1/open", Access: server.LoopbackOnly, Handle: o.serveOpen},
	}
}

func (o *Opener) servePresence(w http.ResponseWriter, r *http.Request) {
	c, ok := server.CallerFrom(r.Context())
	if !ok || !c.Loopback && c.DeviceID == "" || c.IsCLI() {
		server.WriteError(w, http.StatusForbidden, "Only an app sends its presence.")
		return
	}
	var p wire.AppPresence
	if !server.Decode(w, r, 1<<10, "presence: ", &p) {
		return
	}
	if p.Idle < 0 {
		server.WriteError(w, http.StatusBadRequest, "presence: idle must not be negative")
		return
	}
	o.book.Report(c, o.group.Self().Machine, time.Duration(p.Idle)*time.Second)
	w.WriteHeader(http.StatusNoContent)
}

func (o *Opener) serveOpen(w http.ResponseWriter, r *http.Request) {
	var req wire.OpenRequest
	if !server.Decode(w, r, 4<<10, "open: ", &req) {
		return
	}
	p, err := ParsePath(req.Path, req.Focus)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := o.Open(p, req.On, wire.OpenCLI, req.Agent)
	if err != nil {
		server.WriteError(w, openStatus(err), err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, res)
}

func openStatus(err error) int {
	switch {
	case errors.Is(err, ErrUnknownMachine):
		return http.StatusNotFound
	case errors.As(err, new(*NeedsUpdateError)):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}
