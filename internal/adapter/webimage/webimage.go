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
	"strings"
	"sync"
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
	transport http.RoundTripper

	mu      sync.Mutex
	allowed map[string]bool // the trusted hosts
}

var _ icon.Fetcher = (*Fetcher)(nil)

func New() *Fetcher {
	f := &Fetcher{allowed: map[string]bool{}}
	f.transport = f.guarded()
	return f
}

// Trust lets the downloads reach the hosts of a tracker, also at a private address.
func (f *Fetcher) Trust(hosts []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range hosts {
		f.allowed[strings.ToLower(h)] = true
	}
}

// Fetch gets an HTTPS URL with no credential.
func (f *Fetcher) Fetch(ctx context.Context, address string) ([]byte, error) {
	if !strings.HasPrefix(address, "https://") {
		return nil, errors.New("the image address is not HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: f.transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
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
// no proxy, because a proxy resolves the name itself.
func (f *Fetcher) guarded() *http.Transport {
	// The address range of carrier NAT and of Tailscale.
	sharedNet := netip.MustParsePrefix("100.64.0.0/10")
	public := func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return errPrivate
		}
		if a := ap.Addr().Unmap(); !a.IsGlobalUnicast() || a.IsPrivate() || sharedNet.Contains(a) {
			return errPrivate
		}
		return nil
	}
	return &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: timeout}
		f.mu.Lock()
		trusted := f.allowed[strings.ToLower(host)]
		f.mu.Unlock()
		if !trusted {
			d.Control = public
		}
		return d.DialContext(ctx, network, address)
	}}
}
