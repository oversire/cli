package lease

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Group gives the roster of this machine (group.Store).
type Group interface {
	Snapshot() (wire.Group, bool)
	Self() wire.GroupMember
}

// Routes serves the leases on the home member of the group, also when the group has a cloud.
type Routes struct {
	book  *Book
	group Group
}

func NewRoutes(book *Book, group Group) *Routes { return &Routes{book: book, group: group} }

// notHome is the 409 body when this daemon is not home, as in the store routes. The app asks Home.
type notHome struct {
	Error string `json:"error"`
	Home  string `json:"home,omitempty"`
}

// refused is the 403 body when the caller cannot hold the automations.
type refused struct {
	Error string `json:"error"`
	Home  string `json:"home"`
}

func (r *Routes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/leases/{name}", Access: server.Member, Handle: r.home(r.acquire)},
		{Pattern: "DELETE /v1/leases/{name}", Access: server.Member, Handle: r.home(r.release)},
		{Pattern: "GET /v1/leases/{name}", Access: server.Member, Handle: r.home(r.get)},
	}
}

func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		g, ok := r.group.Snapshot()
		switch {
		case !ok:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: "this machine has no group"})
		case g.Home != r.group.Self().Machine:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
		default:
			next(w, req)
		}
	}
}

// mayHold tells if the caller can hold the automations: loopback, or an app of the home machine.
// ok is false when the request has no caller.
func mayHold(c server.Caller, ok bool, home string) bool {
	return c.Loopback || ok && c.Kind == string(wire.DeviceApp) && c.Machine == home
}

func (r *Routes) acquire(w http.ResponseWriter, req *http.Request) {
	g, _ := r.group.Snapshot()
	c, ok := server.CallerFrom(req.Context())
	if !mayHold(c, ok, g.Home) {
		server.WriteJSON(w, http.StatusForbidden, refused{Error: "Only the app on " + g.Home + " runs the automations.", Home: g.Home})
		return
	}
	var lr wire.LeaseRequest
	if !server.Decode(w, req, 1<<16, "bad json: ", &lr) {
		return
	}
	// The route sets take, so the home app replaces a holder from before this rule.
	lr.Take = true
	if req.URL.Query().Get("reads") == wire.ReadsDaemon {
		lr.Reads = wire.ReadsDaemon
	}
	l, err := r.book.Acquire(req.PathValue("name"), lr)
	switch {
	case errors.Is(err, ErrBadInput):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, l)
	}
}

func (r *Routes) release(w http.ResponseWriter, req *http.Request) {
	err := r.book.Release(req.PathValue("name"), req.URL.Query().Get("holder"))
	switch {
	case errors.Is(err, ErrNotHolder):
		server.WriteError(w, http.StatusForbidden, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (r *Routes) get(w http.ResponseWriter, req *http.Request) {
	l, ok := r.book.Get(req.PathValue("name"))
	if !ok {
		server.WriteError(w, http.StatusNotFound, "nobody holds the lease")
		return
	}
	server.WriteJSON(w, http.StatusOK, l)
}
