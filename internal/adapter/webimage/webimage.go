// Package webimage gets one image from the web with no credential. It reaches public addresses and the trusted
// hosts only.
package webimage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/tracker/icon"
)

const (
	maxDownload = 2 << 20
	timeout     = 30 * time.Second // of one dial
)

var errPrivate = errors.New("the image is not at a public address")

// Fetcher gets images. It implements icon.Fetcher.
type Fetcher struct {
	transport http.RoundTripper // of a test
}

var _ icon.Fetcher = (*Fetcher)(nil)

func New() *Fetcher { return &Fetcher{} }

// Fetch gets an HTTPS URL with no credential. Only this download can reach the trusted hosts at a private address.
func (f *Fetcher) Fetch(ctx context.Context, address string, trusted []string) ([]byte, error) {
	if !strings.HasPrefix(address, "https://") {
		return nil, errors.New("the image address is not HTTPS")
	}
	transport := f.transport
	if transport == nil {
		transport = guarded(trusted)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("the redirect of the image is refused")
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the image answered %s", res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxDownload+1))
	if err == nil && len(raw) > maxDownload {
		err = icon.ErrImage
	}
	return raw, err
}

// guarded checks each address that it dials, so a name that resolves to a private address does not pass. It uses
// no proxy, because a proxy resolves the name itself. It keeps no connection for a later download.
func guarded(trusted []string) *http.Transport {
	control := func(_, address string, _ syscall.RawConn) error {
		if ap, err := netip.ParseAddrPort(address); err != nil || !public(ap.Addr()) {
			return errPrivate
		}
		return nil
	}
	return &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: timeout}
		if !slices.ContainsFunc(trusted, func(h string) bool { return strings.EqualFold(h, host) }) {
			d.Control = control
		}
		return d.DialContext(ctx, network, address)
	}}
}

// public tells if a is the address of a public host. For an IPv6 form of an IPv4 address, the IPv4 address counts.
func public(a netip.Addr) bool {
	in := func(ranges ...string) bool {
		return slices.ContainsFunc(ranges, func(r string) bool { return netip.MustParsePrefix(r).Contains(a) })
	}
	a = a.Unmap()
	switch b := a.As16(); {
	case in("64:ff9b::/96"): // NAT64
		a = netip.AddrFrom4([4]byte(b[12:]))
	case in("2002::/16"): // 6to4
		a = netip.AddrFrom4([4]byte(b[2:6]))
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	if a.Is6() {
		// Not the protocols (also Teredo) and the documentation.
		return in("2000::/3") && !in("2001::/23", "2001:db8::/32", "3fff::/20")
	}
	// Carrier NAT and Tailscale, then the protocols, the documentation, the tests and the reserved range.
	return !in("0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
		"198.18.0.0/15", "240.0.0.0/4")
}
