package server

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/fleet"
)

// Homes is the group as Forward uses it (fleet.Roster). The mirror home is the home of the group also when the group
// has a cloud.
type Homes interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() fleet.GroupMember
}

// Forward sends a request of a member daemon to home. Only home has the data.
type Forward struct {
	g      Homes
	client *http.Client
	from   string // the name of this machine in an error; empty: its machine name
}

// NewForward makes the forward of the group g.
func NewForward(g Homes, client *http.Client) *Forward {
	return &Forward{g: g, client: client}
}

// Wrap runs next on home. On a member it sends the request to home and copies the answer.
func (f *Forward) Wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		base, token, self := f.g.MirrorHome()
		if self {
			next(w, req)
			return
		}
		_, home := f.g.Info()
		if req.Header.Get(ForwardedHeader) != "" {
			WriteJSON(w, http.StatusConflict, map[string]string{"error": home + " is home", "home": home})
			return
		}
		f.send(w, req, base, token, home)
	}
}

func (f *Forward) send(w http.ResponseWriter, req *http.Request, base, token, home string) {
	out, err := http.NewRequestWithContext(req.Context(), req.Method, base+req.URL.Path, req.Body)
	if err != nil {
		WriteError(w, http.StatusBadGateway, f.noRoute(home))
		return
	}
	out.ContentLength = req.ContentLength
	if ct := req.Header.Get("Content-Type"); ct != "" {
		out.Header.Set("Content-Type", ct)
	}
	out.URL.RawQuery = req.URL.RawQuery
	out.Header.Set("Authorization", "Bearer "+token)
	out.Header.Set(ForwardedHeader, "1")
	obs.Inject(req.Context(), out.Header)
	if agent := req.Header.Get(app.AgentHeader); agent != "" {
		out.Header.Set(app.AgentHeader, agent)
	}
	if c, _ := CallerFrom(req.Context()); c.Loopback {
		out.Header.Set(ViaHeader, "cli@"+f.g.Self().Machine)
	}
	resp, err := f.client.Do(out)
	if err != nil {
		var dns *net.DNSError
		switch {
		case req.Context().Err() != nil:
		case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns):
			WriteError(w, http.StatusBadGateway, f.noRoute(home))
		default:
			WriteError(w, http.StatusServiceUnavailable, home+" (home) is offline.")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		WriteError(w, http.StatusBadGateway, f.noRoute(home))
		return
	}
	for _, h := range []string{"Content-Type", "Content-Disposition", "Retry-After"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (f *Forward) noRoute(home string) string {
	return fmt.Sprintf("%s cannot reach %s (home).", cmp.Or(f.from, f.g.Self().Machine), home)
}
