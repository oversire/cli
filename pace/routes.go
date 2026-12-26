package pace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 16 << 10

// wrapper runs a handler on home (server.Forward).
type wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// Routes are the /v1/pace routes. They run on home; a member forwards them, or answers 409 with the home name.
type Routes struct {
	book   *Book
	store  *Store
	group  agentaccount.Group
	events Events
	fwd    wrapper
	self   func() string
	clock  func() time.Time
}

// NewRoutes makes the routes. It gives the book the group: on a member the book does nothing.
func NewRoutes(b *Book, store *Store, group agentaccount.Group, events Events, clock func() time.Time) *Routes {
	if clock == nil {
		clock = time.Now
	}
	b.group = group
	return &Routes{book: b, store: store, group: group, events: events, self: b.machine, clock: clock}
}

// WithForward makes a member forward the routes to home. Without it, a member answers 409 with the home name.
func (r *Routes) WithForward(f wrapper) *Routes {
	r.fwd = f
	return r
}

func (r *Routes) Routes() []server.Route {
	home := r.home
	if r.fwd != nil {
		home = r.fwd.Wrap
	}
	return []server.Route{
		{Pattern: "GET /v1/pace", Access: server.Member, Handle: home(r.get)},
		{Pattern: "PUT /v1/pace/settings", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded("only an app or the CLI changes the pace settings", home(r.put))},
	}
}

// notHome is the 409 body, as in the other home routes.
type notHome struct {
	Error string `json:"error"`
	Home  string `json:"home"`
}

// home answers 409 on a member of a group with a daemon home. Without a group or with a cloud home, each daemon
// answers from its own ledger.
func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if g, ok := r.group.Snapshot(); ok && g.Cloud == nil && g.Home != "" && g.Home != r.group.Self().Machine {
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
			return
		}
		next(w, req)
	}
}

// get answers the page. ?account=ID keeps one account.
func (r *Routes) get(w http.ResponseWriter, req *http.Request) {
	account := req.URL.Query().Get("account")
	if account != "" && !agentaccount.AccountIDRE.MatchString(account) {
		server.WriteError(w, http.StatusBadRequest, "The account id "+account+" is not valid.")
		return
	}
	server.WriteJSON(w, http.StatusOK, r.book.Page(account))
}

func (r *Routes) put(w http.ResponseWriter, req *http.Request) {
	var next wire.PaceSettings
	if !server.Decode(w, req, maxBody, "bad json: ", &next) {
		return
	}
	by := "app"
	if req.URL.Query().Get("by") == "cli" {
		by = "cli"
	}
	from := r.from(req)
	old := r.store.Get()
	out, err := r.store.Put(next, by+"@"+from)
	var stale *StaleError
	switch {
	case errors.As(err, &stale):
		server.WriteJSON(w, http.StatusConflict, map[string]any{"error": ErrStale.Error(), "current": stale.Current})
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	case err != nil:
		server.Fail(w, err)
	default:
		r.changed(req.Context(), old, out, by, from)
		server.WriteJSON(w, http.StatusOK, out)
	}
}

// from gives the machine of the caller.
func (r *Routes) from(req *http.Request) string {
	c, _ := server.CallerFrom(req.Context())
	if c.Loopback {
		return r.self()
	}
	return cmp.Or(c.Machine, c.Name, r.self())
}

// changed writes the settings.changed row when a top-level key changed. from is the machine of the caller.
func (r *Routes) changed(ctx context.Context, old, now wire.PaceSettings, by, from string) {
	if r.events == nil {
		return
	}
	var keys []string
	for _, k := range []struct {
		name    string
		changed bool
	}{
		{"on", old.On != now.On}, {"reserve", old.Reserve != now.Reserve}, {"margin", old.Margin != now.Margin},
		{"atReserve", old.AtReserve != now.AtReserve}, {"wake", old.Wake != now.Wake}, {"applies", old.Applies != now.Applies},
		{"accounts", !reflect.DeepEqual(old.Accounts, now.Accounts)},
	} {
		if k.changed {
			keys = append(keys, k.name)
		}
	}
	if len(keys) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{"section": "pace", "keys": keys, "from": from})
	r.events.AddFor(ctx, wire.DaemonSession{}, wire.EventDraft{
		ID: fmt.Sprintf("pace:%s:settings:%d", r.self(), now.Revision), At: r.clock(), Kind: wire.KindSettingsChanged,
		ActorType: wire.ActorHuman, Via: by, Summary: "Pacing settings changed from " + from, Payload: payload,
	})
}
