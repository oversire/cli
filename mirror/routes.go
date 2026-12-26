package mirror

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

// LeaseAutomations is the lease that the source of the mirror holds.
const LeaseAutomations = fleet.LeaseAutomations

// Group gives the roster of this machine (group.Store). It is the same as lease.Group.
type Group interface {
	Snapshot() (wire.Group, bool)
	Self() wire.GroupMember
}

// Routes serves the mirror on the home member of the group, also when the group has a cloud.
type Routes struct {
	store  *Store
	group  Group
	self   func() wire.GroupMember
	online func(Source) bool
	// owns is true while the daemon runs the actions.
	owns func() bool
}

// NewRoutes makes the mirror routes. self gives this machine, for a loopback caller. online tells if a WebSocket client
// of the source is connected.
func NewRoutes(s *Store, g Group, self func() wire.GroupMember, online func(Source) bool, owns func() bool) *Routes {
	if online == nil {
		online = func(Source) bool { return false }
	}
	return &Routes{store: s, group: g, self: self, online: online, owns: owns}
}

type notHome struct {
	Error string `json:"error"`
	Home  string `json:"home,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

func (r *Routes) Routes() []webserver.Route {
	return []webserver.Route{
		{Pattern: "GET /v1/mirror", Access: webserver.Member, Handle: r.home(r.head)},
		{Pattern: "GET /v1/mirror/docs", Access: webserver.Member, Handle: r.home(r.page)},
		{Pattern: "GET /v1/mirror/index", Access: webserver.Member, Handle: r.home(r.apps(r.index))},
	}
}

func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		g, ok := r.group.Snapshot()
		switch {
		case !ok:
			writeJSON(w, http.StatusConflict, notHome{Error: "this machine has no group"})
		case g.Home != r.group.Self().Machine:
			writeJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
		default:
			next(w, req)
		}
	}
}

// apps refuses a daemon credential: only an app reads the index.
func (r *Routes) apps(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if c, ok := webserver.CallerFrom(req.Context()); ok && c.Kind == string(wire.DeviceDaemon) {
			writeJSON(w, http.StatusForbidden, errorBody{Error: "only an app reads the index"})
			return
		}
		next(w, req)
	}
}

// caller is the sender of a request. A loopback caller has the machine of this daemon.
func (r *Routes) caller(req *http.Request) Source {
	c, _ := webserver.CallerFrom(req.Context())
	src := Source{Device: c.DeviceID, Name: c.Name, Machine: c.Machine, Loopback: c.Loopback}
	if c.Loopback {
		src.Machine = r.self().Machine
	}
	return src
}

// seen records the reader of a request. head < 0 keeps the head that the store has. A browser is no reader:
// its reads change nothing.
func (r *Routes) seen(req *http.Request, head int64) {
	if c, _ := webserver.CallerFrom(req.Context()); c.IsWeb() {
		return
	}
	c := r.caller(req)
	r.store.Seen(wire.MirrorReader{Machine: c.Machine, Name: c.Name, Device: c.Device, Head: head})
}

// withOnline tells if a source can run a click. The daemon is the source while it owns the actions.
func (r *Routes) withOnline(h wire.MirrorHead) wire.MirrorHead {
	if src, ok := r.store.Source(); ok {
		h.SourceOnline = r.online(src)
	}
	if !r.owns() {
		return h
	}
	h.SourceOnline = true
	if h.Source == "" {
		me := r.self().Machine
		h.Source, h.SourceName, h.SourceMachine = me, me, me
	}
	return h
}

func (r *Routes) head(w http.ResponseWriter, req *http.Request) {
	// peek=1 reads the head without a reader record (the Machines page).
	if req.URL.Query().Get("peek") != "1" {
		r.seen(req, -1)
	}
	writeJSON(w, http.StatusOK, r.withOnline(r.store.Head()))
}

func (r *Routes) page(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	p, err := r.store.Page(after, limit, q.Get("epoch"), Filter{WithCI: q.Get("with") == "ci"})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: err.Error()})
		return
	}
	if p.Reset {
		r.seen(req, 0)
	} else {
		r.seen(req, p.Next)
	}
	if !strings.Contains(req.Header.Get("Accept-Encoding"), "gzip") {
		writeJSON(w, http.StatusOK, p)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.WriteHeader(http.StatusOK)
	zw := gzip.NewWriter(w)
	_ = json.NewEncoder(zw).Encode(p)
	_ = zw.Close()
}

func (r *Routes) index(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, r.store.Index(req.URL.Query().Get("with") == "ci"))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
