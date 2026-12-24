package review

// The Arbor addresses of a review (OVERSIRE-1199). The daemon that has the review makes them.

import (
	"net/http"
	"strings"

	arborlinks "github.com/oversire/cli/arbor"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// links gives the Arbor addresses of a review. A page adds #L<n> or #O<n> to a file address.
func (rt *Routes) links(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), pathKey(r)
	d, err := rt.engine.Get(ctx, key, queryKind(r), foldOf(r.URL.Query()))
	if err != nil {
		server.Fail(w, err)
		return
	}
	out := wire.ReviewLinks{Changes: []wire.ReviewChangesLink{}, Files: []wire.ReviewFileLink{}, Landed: []wire.ReviewLandedLink{}}
	c, _ := server.CallerFrom(ctx)
	base, refusal := arborBase(rt.d.Arbor(), c.Loopback && !c.IsDaemon(), rt.engine.d.Machine)
	if refusal != "" {
		out.Refusal = refusal
		server.WriteJSON(w, http.StatusOK, out)
		return
	}
	changes := func(part string) {
		for _, l := range arborlinks.Changes(base, d.Summary, part) {
			out.Changes = append(out.Changes, wire.ReviewChangesLink{Title: l.Title, URL: l.URL, Part: part})
		}
	}
	files := func(d wire.ReviewDetail, item string) {
		for _, f := range d.Files {
			if url, ok := arborlinks.File(base, d.Summary, f, 0, false); ok {
				out.Files = append(out.Files, wire.ReviewFileLink{Repo: f.Repo, Path: f.Path, URL: url, Item: item})
			}
		}
		for _, l := range d.Summary.Landed {
			if url, ok := arborlinks.Landed(base, l); ok {
				out.Landed = append(out.Landed, wire.ReviewLandedLink{Repo: l.Name, URL: url, Item: item})
			}
		}
	}
	changes("")
	if len(d.Summary.Parts) == 0 {
		files(d, "")
	}
	// Each part has its own detail: two parts can have the same repo, and one can be merged.
	for _, p := range d.Summary.Parts {
		changes(p.Key)
		part, err := rt.engine.Get(ctx, p.Key, wire.ReviewCode, Fold{})
		if server.NotFound.Of(err) {
			continue
		}
		if err != nil {
			server.Fail(w, err)
			return
		}
		files(part, p.Key)
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// arborBase gives the address of the Arbor hub of this machine: loopback for a local caller, else the tailnet. With
// no address it gives why. The texts are the same as ArborBase.refusal in the app.
func arborBase(info *wire.ArborInfo, local bool, machine string) (base, refusal string) {
	if info == nil {
		return "", "Update oversire on " + machine + " to use Arbor."
	}
	switch info.State {
	case wire.ArborRunning, wire.ArborStarting:
		if local && info.Loopback != "" {
			return strings.TrimRight(info.Loopback, "/"), ""
		}
		if !local && info.Tailnet != "" {
			return strings.TrimRight(info.Tailnet, "/"), ""
		}
		if !local {
			return "", "Arbor on " + machine + " does not serve the tailnet."
		}
	case wire.ArborOff:
		return "", "Arbor is off on " + machine + "."
	case wire.ArborOld:
		return "", "Arbor on " + machine + " is too old. Run arbor server restart there."
	case wire.ArborUnsupported:
		return "", "Arbor is not supported on " + machine + "."
	}
	return "", "Arbor does not run on " + machine + "."
}
