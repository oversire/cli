package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

// Members gives the members of the group (fleet.Roster).
type Members interface {
	Self() fleet.GroupMember
	// MemberEndpoint gives the address of a member from the roster, and the credential of this daemon.
	MemberEndpoint(machine string) (base, token string, ok bool)
}

// OnMember passes a call with ?machine=<member> to that member, with the credential of this daemon. With no
// machine, or with this machine, it runs next. The browser talks only to the home, and the rights of the
// browser apply before this handler. limit is the time that the member has for its answer.
func OnMember(m Members, limit time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		machine := r.URL.Query().Get("machine")
		if machine == "" || machine == m.Self().Machine {
			next(w, r)
			return
		}
		switch {
		case writes(r.Method) && r.Header.Get(app.AgentHeader) != "":
			WriteError(w, http.StatusForbidden, "An agent cannot write on another machine.")
			return
		case r.Header.Get("Upgrade") != "": // the member cannot apply the rights of the browser to a socket
			WriteError(w, http.StatusBadRequest, "A socket does not pass to another machine.")
			return
		}
		base, token, ok := m.MemberEndpoint(machine)
		target, err := url.Parse(base)
		if !ok || err != nil {
			WriteError(w, http.StatusNotFound, "No machine "+machine+" in the group.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()
		memberProxy(machine, target, token).ServeHTTP(w, r.WithContext(ctx))
	}
}

// memberProxy passes one call to the member at target.
func memberProxy(machine string, target *url.URL, token string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Host = target.Host
			// Nothing that the member reads as a fact comes from the caller.
			for _, name := range slices.Collect(maps.Keys(p.Out.Header)) {
				if fromCaller(strings.ToLower(name)) {
					p.Out.Header.Del(name)
				}
			}
			p.Out.Header.Set("Authorization", "Bearer "+token)
		},
		ModifyResponse: cleanMemberResponse,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, errOldMember) {
				WriteError(w, http.StatusConflict, "Update oversire on "+machine+".")
				return
			}
			WriteError(w, http.StatusBadGateway, machine+" does not answer.")
		},
	}
}

// fromCaller tells if the request header of the lower case name speaks about the caller.
func fromCaller(name string) bool {
	return strings.HasPrefix(name, "sec-fetch-") || name == "cookie" || name == "origin" ||
		name == strings.ToLower(CSRFHeader) || name == strings.ToLower(ForwardedHeader) || name == strings.ToLower(ViaHeader)
}

func cleanMemberResponse(res *http.Response) error {
	// The home sets its own headers. A member sets no cookie on the address of the home.
	for _, name := range slices.Collect(maps.Keys(res.Header)) {
		if name == "Set-Cookie" || name == "X-Content-Type-Options" || name == "Content-Security-Policy" ||
			name == "Cross-Origin-Resource-Policy" || strings.HasPrefix(name, "Access-Control-") {
			res.Header.Del(name)
		}
	}
	// A route that the member does not have answers with the plain text of the router.
	if (res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed) &&
		!strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return errOldMember
	}
	return nil
}

// writes tells if a request of the method changes something.
func writes(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
}

var errOldMember = errors.New("server: the member has no such route")
