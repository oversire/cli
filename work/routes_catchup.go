package work

import (
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// CatchUpRoutes serves the catch-up of an item.
type CatchUpRoutes struct {
	c       *CatchUps
	machine func() string
}

func NewCatchUpRoutes(c *CatchUps, machine func() string) *CatchUpRoutes {
	return &CatchUpRoutes{c, machine}
}

// Routes gives the catch-up of an item and its writes. home passes a call of a member to the home, which has all rows.
func (x *CatchUpRoutes) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	route := func(pattern string, h http.HandlerFunc) server.Route {
		return server.Route{Pattern: pattern, Access: server.Member, Handle: home(h)}
	}
	// A look and a confirm are of the user.
	person := func(w http.ResponseWriter, r *http.Request) (server.Who, bool) {
		who := server.WhoCalls(r, x.machine())
		if who.Type != wire.ActorHuman {
			server.WriteError(w, http.StatusForbidden, "Only a person marks an item as seen or confirms a choice.")
			return who, false
		}
		return who, true
	}
	answer := func(w http.ResponseWriter, r *http.Request, err error) {
		var out wire.CatchUp
		if err == nil {
			out, err = x.c.CatchUp(r.Context(), r.PathValue("key"))
		}
		if err != nil {
			server.Fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, out)
	}
	return []server.Route{
		route("GET /v1/items/{key}/catch-up", func(w http.ResponseWriter, r *http.Request) { answer(w, r, nil) }),
		route("POST /v1/items/{key}/catch-up/recap", func(w http.ResponseWriter, r *http.Request) {
			answer(w, r, x.c.Recap(r.Context(), r.PathValue("key")))
		}),
		route("POST /v1/items/{key}/catch-up/confirm", func(w http.ResponseWriter, r *http.Request) {
			var req wire.CatchConfirm
			if _, ok := person(w, r); !ok || !server.Decode(w, r, 4<<10, "The body is not valid JSON: ", &req) {
				return
			}
			answer(w, r, x.c.Confirm(r.Context(), r.PathValue("key"), req.ID))
		}),
		route("POST /v1/items/{key}/seen", func(w http.ResponseWriter, r *http.Request) {
			if who, ok := person(w, r); ok {
				answer(w, r, x.c.Seen(r.Context(), r.PathValue("key"), who))
			}
		}),
	}
}
