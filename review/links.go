package review

import (
	"net/http"

	"github.com/oversire/cli/server"
)

// links gives the Arbor addresses of a review.
func (rt *Routes) links(w http.ResponseWriter, r *http.Request) {
	c, _ := server.CallerFrom(r.Context())
	out, err := rt.engine.Links(r.Context(), pathKey(r), queryKind(r), foldOf(r.URL.Query()), c.Loopback && !c.IsDaemon(), rt.d.Arbor)
	reply(w, http.StatusOK, out, err)
}
