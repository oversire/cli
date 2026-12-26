package server

import (
	"cmp"
	"context"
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

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

// Sockets are the WebSocket clients of the daemon (Server).
type Sockets interface {
	Screens() []Screen
	SendScreen(id uint64, msg any) bool
	HasCaller(match func(Caller) bool) bool
	IsOwnAddr(a netip.Addr) bool
}

var (
	errNoApp          = errors.New("No OverSire shim or page is open.")      //nolint:staticcheck // a person reads the text
	errUnknownMachine = errors.New("No machine of the group has this name.") //nolint:staticcheck // a person reads the text
)

// notRunningError is a Mac of the group whose app is not connected.
type notRunningError struct{ Machine string }

func (e *notRunningError) Error() string { return "OverSire on " + e.Machine + " is not running." }

// needsUpdateError is an app that is connected but does not tell that it opens links: it is too old.
type needsUpdateError struct{ Machine string }

func (e *needsUpdateError) Error() string { return "Update OverSire on " + e.Machine + "." }

// The most rows of /go/ links in a minute: the route needs no credential.
const goRows = 30

// Opener sends a route to a client of the daemon, and sends a /go/ link to the web app.
type Opener struct {
	Log *slog.Logger
	// Home gives the address of the home daemon when this daemon is a member. Nil: this daemon is the home.
	Home func() (base string, self bool)

	sockets Sockets
	group   HomeGroup
	events  fleet.Rows
	now     func() time.Time

	mu   sync.Mutex
	rows []time.Time // the /go/ rows of the last minute
}

func NewOpener(s Sockets, g HomeGroup, ev fleet.Rows, now func() time.Time) *Opener {
	return &Opener{Log: slog.Default(), sockets: s, group: g, events: ev, now: now}
}

// receiver is a client that can open a page: a shim or a page.
type receiver struct {
	machine string
	page    bool
	inputAt time.Time
	send    func(msg any) bool
}

// receivers gives the clients that can open a page, the best first: a shim before a page, then the latest input.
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
	page := map[bool]int{true: 1}
	slices.SortStableFunc(out, func(a, b receiver) int {
		return cmp.Or(cmp.Compare(page[a.page], page[b.page]), b.inputAt.Compare(a.inputAt))
	})
	return out
}

// Open sends the route to a client: one of the machine on, else the best one.
func (o *Opener) Open(ctx context.Context, p fleet.LinkPath, on string, src fleet.OpenSource, agent string) (fleet.OpenResult, error) {
	g, _ := o.group.Snapshot()
	self := o.group.Self().Machine
	if on != "" && !knows(g, self, on) {
		return fleet.OpenResult{}, errUnknownMachine
	}
	id := newID()
	frame := fleet.OpenRouteFrame{Type: fleet.FrameOpenRoute,
		Open: fleet.OpenRoute{ID: id, Path: p.Route, Focus: p.Focus, Source: src, Daemon: self, Agent: agent}}
	how := fleet.OpenByInput
	if on != "" {
		how = fleet.OpenOn
	}
	for _, r := range o.receivers(self) {
		if on != "" && !strings.EqualFold(r.machine, on) || !r.send(frame) {
			continue
		}
		idle := max(0, int(o.now().Sub(r.inputAt).Seconds()))
		o.Log.InfoContext(ctx, "link open", "id", id, "route", p.Route, "machine", r.machine, "how", how, "source", src)
		o.write(ctx, id, p, r.machine, how, src, agent)
		return fleet.OpenResult{ID: id, Machine: r.machine, How: how, Idle: &idle, Group: g.Name}, nil
	}
	switch {
	case on == "":
		return fleet.OpenResult{}, errNoApp
	case o.sockets.HasCaller(func(c Caller) bool { return !c.IsDaemon() && !c.IsWeb() && strings.EqualFold(c.Machine, on) }):
		return fleet.OpenResult{}, &needsUpdateError{on}
	}
	return fleet.OpenResult{}, &notRunningError{on}
}

func (o *Opener) write(ctx context.Context, id string, p fleet.LinkPath, machine string, how fleet.OpenHow, src fleet.OpenSource, agent string) {
	if o.events == nil {
		return
	}
	fields := map[string]any{"route": p.Route, "source": src, "how": how}
	where := "in a browser"
	if machine != "" {
		fields["opened"], where = machine, "on "+machine
	}
	payload, _ := json.Marshal(fields)
	d := event.Draft{ID: "link:" + id, At: o.now(), Kind: fleet.KindLinkOpened, Item: p.Item(), ActorType: event.ActorHuman,
		Via: string(src), Summary: fmt.Sprintf("Opened %s %s", p.Route, where), Payload: payload}
	if agent != "" {
		d.ActorType, d.Actor = event.ActorAgent, agent
	}
	o.events.Add(ctx, d)
}

func knows(g fleet.Group, self, machine string) bool {
	if strings.EqualFold(self, machine) {
		return true
	}
	return slices.ContainsFunc(g.Members, func(m fleet.GroupMember) bool { return strings.EqualFold(m.Machine, machine) }) ||
		slices.ContainsFunc(g.Devices, func(d fleet.GroupDevice) bool { return strings.EqualFold(d.Machine, machine) })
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
	p, err := fleet.ParseLinkPath(r.PathValue("path"), r.URL.Query().Get("focus"))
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
		o.write(r.Context(), newID(), p, "", fleet.OpenByClick, fleet.OpenWeb, "")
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

// Routes gives /go/ (Public) and POST /v1/open (loopback).
func (o *Opener) Routes() []Route {
	return []Route{
		{Pattern: "GET /go/{path...}", Access: Public, Handle: o.serveGo},
		{Pattern: "POST /v1/open", Access: LoopbackOnly, Handle: o.serveOpen},
	}
}

func (o *Opener) serveOpen(w http.ResponseWriter, r *http.Request) {
	var req fleet.OpenRequest
	if !Decode(w, r, 4<<10, "open: ", &req) {
		return
	}
	p, err := fleet.ParseLinkPath(req.Path, req.Focus)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := o.Open(r.Context(), p, req.On, fleet.OpenCLI, req.Agent)
	if err != nil {
		WriteError(w, openStatus(err), err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

func openStatus(err error) int {
	switch {
	case errors.Is(err, errUnknownMachine):
		return http.StatusNotFound
	case errors.As(err, new(*needsUpdateError)):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}
