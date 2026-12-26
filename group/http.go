package group

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Errors of the join flows (internal/fleet).
var (
	ErrBadCode  = fleet.ErrBadCode
	ErrExpired  = fleet.ErrExpired
	ErrDenied   = fleet.ErrDenied
	ErrRate     = fleet.ErrRate
	ErrBusy     = fleet.ErrBusy
	ErrInGroup  = fleet.ErrInGroup
	ErrDecided  = fleet.ErrDecided
	ErrBadInput = fleet.ErrBadInput
)

// RemoteError is a 4xx or 5xx answer of another daemon.
type RemoteError = fleet.RemoteError

// peerClient calls the /v1 API of other daemons. limit is the time limit of each call; 0 sets none.
type peerClient struct {
	remote fleet.Remote
	limit  time.Duration
}

// ErrOffline is in the error of a Call to a daemon that does not answer.
var ErrOffline = fleet.ErrDown

// Call calls the /v1 API of the daemon of machine: this machine on loopback with no token, another member with the
// group token. The caller always gives the time limit in ctx. An answer that is not 2xx gives a *RemoteError.
func (s *Store) Call(ctx context.Context, machine, method, path string, body, out any) error {
	var base, token string
	if self := s.Self(); machine == self.Machine {
		base = Endpoint("127.0.0.1", self.Port)
	} else {
		var ok bool
		if base, token, ok = s.MemberEndpoint(machine); !ok {
			return fmt.Errorf("%s is not in the group.", machine)
		}
	}
	code, err := s.calls.do(ctx, method, base+path, token, body, out)
	switch {
	case errors.Is(err, ErrOffline):
		return fmt.Errorf("%s %w", machine, err)
	case err != nil && code == 0: // the request did not go out
		return fmt.Errorf("%s %w: %w", machine, ErrOffline, err)
	}
	return err
}

// do is one call. code is the status of the answer: 200 for each answer in 2xx, and 0 with no answer or no request.
func (c peerClient) do(ctx context.Context, method, url, token string, in, out any) (code int, err error) {
	if c.limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.limit)
		defer cancel()
	}
	err = c.remote.Do(ctx, method, url, token, in, out)
	if re, ok := errors.AsType[*RemoteError](err); ok {
		return re.Code, err
	}
	if err != nil && !errors.Is(err, fleet.ErrBadAnswer) {
		return 0, err
	}
	return http.StatusOK, err
}

// RequestJoin sends a join request to the daemon at base, which waits for approval there.
// r.Nonce must have 8 or more characters: PollJoin needs it. A non-2xx answer gives a *RemoteError.
func RequestJoin(ctx context.Context, remote fleet.Remote, base string, r wire.JoinRequest) (wire.JoinPending, error) {
	var p wire.JoinPending
	_, err := peerClient{remote: remote}.do(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/group/requests", "", r, &p)
	return p, err
}

// PollJoin asks the daemon at base one time for the decision of the join request id.
// status is pending, approved, denied or expired. Only approved gives a result.
// An unknown request or a wrong nonce is expired, as the request is gone some time after it expires.
func PollJoin(ctx context.Context, remote fleet.Remote, base, id, nonce string) (wire.JoinResult, string, error) {
	var res wire.JoinResult
	u := strings.TrimRight(base, "/") + "/v1/group/requests/" + url.PathEscape(id) + "?nonce=" + url.QueryEscape(nonce)
	code, err := peerClient{remote: remote}.do(ctx, http.MethodGet, u, "", nil, &res)
	var re *RemoteError
	switch {
	case err == nil && code == http.StatusOK && res.Group.ID != "":
		return res, StatusApproved, nil
	case err == nil:
		return wire.JoinResult{}, StatusPending, nil
	case errors.As(err, &re) && re.Code == http.StatusForbidden:
		return wire.JoinResult{}, StatusDenied, nil
	case errors.As(err, &re) && (re.Code == http.StatusGone || re.Code == http.StatusNotFound):
		return wire.JoinResult{}, StatusExpired, nil
	}
	return wire.JoinResult{}, "", err
}

// JoinWithCode joins the group of the daemon at base with the invite code in r.Code.
// A bad or used code gives a *RemoteError with code 403.
func JoinWithCode(ctx context.Context, remote fleet.Remote, base string, r wire.JoinRequest) (wire.JoinResult, error) {
	var res wire.JoinResult
	_, err := peerClient{remote: remote}.do(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/group/join", "", r, &res)
	return res, err
}

// MemberBases gives the base URLs to dial m without a list of tailnet peers: the IPv4 addresses, the host, then the other addresses.
func MemberBases(m wire.GroupMember) []string {
	var out []string
	add := func(host string) {
		if b := Endpoint(host, m.Port); host != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	addrs := orderAddrs(m.Addrs)
	for _, a := range addrs {
		if isIPv4(a) == 1 {
			add(a)
		}
	}
	add(m.Host)
	for _, a := range addrs {
		if isIPv4(a) == 0 {
			add(a)
		}
	}
	return out
}

// Endpoint gives the base URL of a daemon: host, host:port or a URL. port is used when host has no port.
func Endpoint(host string, port int) string {
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return strings.TrimRight(host, "/")
	}
	if _, _, err := net.SplitHostPort(host); err == nil {
		return "http://" + host
	}
	if port == 0 {
		port = config.DefaultPort
	}
	return "http://" + net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
}

// memberURL gives the base URL of a member: its first address, else its host.
func memberURL(addrs []string, host string, port int) string {
	if len(addrs) > 0 {
		return Endpoint(addrs[0], port)
	}
	return Endpoint(host, port)
}

// candidate is one base URL to dial a member. verify is true when the member record does not hold it
// and the poke did not come from it: whoami must name the member first.
type candidate struct {
	base   string
	verify bool
}

// memberURLs gives the base URLs to dial m, in order: the address of a poke, the live addresses of the matching
// tailnet peer, the stored addresses, the MagicDNS name, the short host name. A base appears one time.
func memberURLs(m wire.GroupMember, hint netip.Addr, peers []server.Peer) []candidate {
	var out []candidate
	add := func(host string, verify bool) {
		if host == "" {
			return
		}
		base := Endpoint(host, m.Port)
		if !slices.ContainsFunc(out, func(c candidate) bool { return c.base == base }) {
			out = append(out, candidate{base, verify})
		}
	}
	if hint.IsValid() {
		add(hint.String(), false)
	}
	peer, found := matchPeer(m, peers)
	if found {
		for _, a := range orderAddrs(addrStrings(peer.Addrs)) {
			add(a, !slices.Contains(m.Addrs, a))
		}
	}
	for _, a := range m.Addrs {
		add(a, false)
	}
	if found {
		add(peer.DNS, true)
	}
	add(shortName(m.Host), true)
	return out
}

func addrStrings(addrs []netip.Addr) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out
}

// matchPeer finds the tailnet peer of m: a shared address first, then the name (case-insensitive).
// An online peer wins over an offline one.
func matchPeer(m wire.GroupMember, peers []server.Peer) (server.Peer, bool) {
	names := []string{shortName(m.Machine), shortName(m.Host)}
	named := func(p server.Peer) bool {
		label, _, _ := strings.Cut(p.DNS, ".")
		return slices.ContainsFunc(names, func(n string) bool {
			return n != "" && (strings.EqualFold(n, p.Name) || strings.EqualFold(n, label))
		})
	}
	sharesAddr := func(p server.Peer) bool {
		return slices.ContainsFunc(p.Addrs, func(a netip.Addr) bool { return slices.Contains(m.Addrs, a.String()) })
	}
	for _, match := range []func(server.Peer) bool{sharesAddr, named} {
		var best server.Peer
		found := false
		for _, p := range peers {
			if match(p) && (!found || p.Online && !best.Online) {
				best, found = p, true
			}
		}
		if found {
			return best, true
		}
	}
	return server.Peer{}, false
}

// shortName gives host without its domain. An IP literal, a host:port and a .ts.net name stay.
func shortName(host string) string {
	if strings.Contains(host, ":") || strings.HasSuffix(host, ".ts.net") {
		return host
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	short, _, _ := strings.Cut(host, ".")
	return short
}

// via gives host, plus the port when it is not the default port.
func via(host string, port int) string {
	if port == 0 || port == config.DefaultPort {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}
