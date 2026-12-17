package artifact

import (
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Routes gives the /v1 routes of the artifacts. The put route reads a folder of the machine of
// the daemon, so it is HostOnly; the other routes are Member.
func (s *Service) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/artifacts/put", Access: server.HostOnly, Handle: s.putRoute},
		{Pattern: "GET /v1/artifacts", Access: server.Member, Handle: s.listRoute},
		{Pattern: "GET /v1/artifacts/{key}/{name}", Access: server.Member, Handle: s.detailRoute},
		{Pattern: "POST /v1/artifacts/{key}/{name}/publish", Access: server.Member, Handle: s.publishRoute},
		{Pattern: "GET /v1/artifact-targets", Access: server.Member, Handle: s.targetsGet},
		{Pattern: "PUT /v1/artifact-targets", Access: server.Member, Handle: s.targetsPut},
	}
}

const maxPutBody = 16 << 10

func (s *Service) putRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactPut
	if !server.Decode(w, r, maxPutBody, "artifact put", &in) {
		return
	}
	ans, err := s.Put(r.Context(), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) listRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	server.WriteJSON(w, http.StatusOK, s.List(Filter{
		Key:     q.Get("item"),
		Project: q.Get("project"),
		State:   wire.ArtifactCopyState(q.Get("state")),
	}))
}

func (s *Service) detailRoute(w http.ResponseWriter, r *http.Request) {
	d, err := s.Detail(r.PathValue("key"), r.PathValue("name"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, d)
}

func (s *Service) publishRoute(w http.ResponseWriter, r *http.Request) {
	ans, err := s.Publish(r.Context(), r.PathValue("key"), r.PathValue("name"), r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) targetsGet(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, s.Targets())
}

func (s *Service) targetsPut(w http.ResponseWriter, r *http.Request) {
	if c, ok := server.CallerFrom(r.Context()); ok && (c.IsDaemon() || c.IsCLI()) {
		server.WriteError(w, http.StatusForbidden, "only an app sets the targets")
		return
	}
	var t wire.ArtifactTargets
	if !server.Decode(w, r, maxPutBody, "artifact targets", &t) {
		return
	}
	if err := s.SetTargets(t); err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, s.Targets())
}

// Web gives the public handler of the artifacts: the stable link of each artifact and the page
// host of the library for /a/, /_t/, /h/ and the bridge routes.
func (s *Service) Web() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /artifacts/{token}", s.stableRoute)
	mux.Handle("/", s.host.Handler())
	return mux
}

func (s *Service) stableRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	if err := s.host.ServeLatest(w, r, ID(rec.Key, rec.Name), artifacts.HostPageOptions{}); err != nil {
		http.NotFound(w, r)
	}
}

// isWebPath tells if a path is one of the public prefixes of the artifacts.
func isWebPath(p string) bool {
	for _, prefix := range []string{"/a/", "/_t/", "/h/", "/artifacts/", "/bridge"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}
