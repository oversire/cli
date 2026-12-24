package artifact

// An artifact lives on the machine of its agent. The home reads and writes the artifacts of each member.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/group"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Group gives the members of the group and calls them (group.Store).
type Group interface {
	server.Members
	Members() []wire.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

const (
	listLimit    = 5 * time.Second  // the rows of one member
	forwardLimit = 30 * time.Second // one forwarded call
)

// listAll adds the rows of each member to page, which holds the rows of this machine. query is the
// query of the list call, so each member applies the same filters.
func (s *Service) listAll(ctx context.Context, page wire.ArtifactsPage, query url.Values, limit int) wire.ArtifactsPage {
	query.Del("all")
	path := "/v1/artifacts"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	members := slices.DeleteFunc(s.group.Members(), func(m wire.GroupMember) bool { return m.Machine == s.machine })
	rows := make([][]wire.ArtifactRow, len(members))
	page.Machines = make([]wire.ArtifactsMachine, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, listLimit)
			defer cancel()
			var theirs wire.ArtifactsPage
			err := s.group.Call(ctx, m.Machine, http.MethodGet, path, nil, &theirs)
			page.Machines[i] = wire.ArtifactsMachine{Machine: m.Machine}
			switch {
			case errors.Is(err, group.ErrOffline):
				page.Machines[i].Error = m.Machine + " does not answer."
			case err != nil:
				page.Machines[i].Error = err.Error()
			}
			rows[i] = theirs.Artifacts
		})
	}
	wg.Wait()
	page.Machines = append([]wire.ArtifactsMachine{{Machine: s.machine}}, page.Machines...)
	page.Artifacts = append(page.Artifacts, slices.Concat(rows...)...)
	slices.SortFunc(page.Artifacts, func(a, b wire.ArtifactRow) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	if limit > 0 && len(page.Artifacts) > limit {
		page.Artifacts = page.Artifacts[:limit]
	}
	return page
}

// onMember passes a call with ?machine=<member> to that member (server.OnMember). The frames of a
// member do not reach a browser of this daemon, so it sends one after a forwarded write.
func (s *Service) onMember(next http.HandlerFunc) http.HandlerFunc {
	if s.group == nil {
		return next
	}
	forward := server.OnMember(s.group, forwardLimit, next)
	return func(w http.ResponseWriter, r *http.Request) {
		machine := r.URL.Query().Get("machine")
		if r.Method == http.MethodGet || machine == "" || machine == s.machine {
			forward(w, r)
			return
		}
		// A move names its artifact in the body.
		id := r.PathValue("id")
		if id == "" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPutBody))
			if err != nil {
				server.Fail(w, server.Refuse(server.Invalid, "The call is too large."))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var in wire.ArtifactMove
			_ = json.Unmarshal(body, &in) // the member checks the body
			id = in.ID
		}
		status := &statusWriter{ResponseWriter: w}
		forward(status, r)
		if status.code/100 == 2 && id != "" && s.notify != nil {
			s.notify(wire.ArtifactFrame{Type: "artifact", ID: id, Tickets: []string{}})
		}
	}
}

// statusWriter keeps the status of a reply.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap gives the proxy the flusher of the writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
