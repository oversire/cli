package events

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
)

// timeRoutes serves the agent time of an item: GET /v1/items/{key}/time and GET /v1/items/{key}/spans.
// A member that is not home sends the read to home, as GET /v1/usage does.
func (r *Routes) timeRoutes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/items/{key}/time", Access: server.Member, Handle: r.itemTime},
		{Pattern: "GET /v1/items/{key}/spans", Access: server.Member, Handle: r.itemSpans},
	}
}

func (r *Routes) itemTime(w http.ResponseWriter, req *http.Request) {
	if r.sendHome(w, req) {
		return
	}
	q, err := usage.ParseTimeQuery(req.PathValue("key"), req.URL.Query())
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.store.Usage().Time(req.Context(), q)
	switch {
	case errors.Is(err, usage.ErrBadTimeQuery):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, page)
	}
}

func (r *Routes) itemSpans(w http.ResponseWriter, req *http.Request) {
	if r.sendHome(w, req) {
		return
	}
	v := req.URL.Query()
	q, err := usage.ParseTimeQuery(req.PathValue("key"), v)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	after, limit, ok := cursor(w, v.Get("after"), v.Get("limit"))
	if !ok {
		return
	}
	page, err := r.store.Usage().ItemSpans(req.Context(), q.Item, usage.SpanFilter{Agent: q.Agent, Tree: q.Tree, Since: q.Since, Until: q.Until,
		After: after, Limit: limit})
	switch {
	case errors.Is(err, usage.ErrBadTimeQuery):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, page)
	}
}
