package webimage_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversire/cli/internal/adapter/webimage"
	"github.com/oversire/cli/internal/tracker/icon"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The default transport dials a private address only for a trusted host.
func TestPrivateAddress(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var dials atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = c.Close()
		}
	}()
	address := "https://" + ln.Addr().String() + "/logo.png"
	f := webimage.New()
	_, err = f.Fetch(t.Context(), address, nil)
	if n := dials.Load(); n != 0 || err == nil || !strings.Contains(err.Error(), "the image is not at a public address") {
		t.Fatal("a private address was dialed", n, err)
	}
	_, err = f.Fetch(t.Context(), address, []string{"127.0.0.1"})
	n := dials.Load()
	if err == nil || n == 0 {
		t.Fatal("the tracker host was not dialed", err)
	}
	// The next download does not keep the trust.
	if _, err = f.Fetch(t.Context(), address, []string{"tracker.example"}); err == nil || dials.Load() != n {
		t.Fatal("a private address was dialed", err)
	}
}

func TestPublic(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]bool{
		"140.82.121.3":         true,
		"::ffff:140.82.121.3":  true,
		"64:ff9b::8c52:7903":   true, // NAT64 of 140.82.121.3
		"2002:8c52:7903::1":    true, // 6to4 of 140.82.121.3
		"2606:50c0:8000::154":  true,
		"2001:4860:4860::8888": true,
		"0.0.0.0":              false,
		"0.1.2.3":              false,
		"10.0.0.1":             false,
		"100.100.1.1":          false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"192.0.0.8":            false,
		"192.0.2.1":            false,
		"192.168.1.1":          false,
		"198.18.0.1":           false,
		"198.51.100.1":         false,
		"203.0.113.1":          false,
		"240.0.0.1":            false,
		"255.255.255.255":      false,
		"::":                   false,
		"::1":                  false,
		"::127.0.0.1":          false,
		"::ffff:10.0.0.1":      false,
		"64:ff9b::a00:1":       false, // NAT64 of 10.0.0.1
		"64:ff9b:1::a00:1":     false,
		"2002:a00:1::1":        false, // 6to4 of 10.0.0.1
		"2001::1":              false,
		"2001:db8::1":          false,
		"3fff::1":              false,
		"fd7a:115c:a1e0::1":    false,
		"fe80::1%en0":          false,
		"fec0::1":              false,
		"ff02::1":              false,
	} {
		if got := webimage.Public(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()
	const limit = 2 << 20
	for _, tc := range []struct {
		name, address, location, err string
		status, size                 int
	}{
		{name: "an image", address: "https://a.example/x", status: 200, size: 10},
		{name: "the largest image", address: "https://a.example/x", status: 200, size: limit},
		{name: "too large", address: "https://a.example/x", status: 200, size: limit + 1, err: icon.ErrImage.Error()},
		{name: "a status", address: "https://a.example/x", status: 404, err: "the image answered 404"},
		{name: "not HTTPS", address: "http://a.example/x", status: 200, err: "the image address is not HTTPS"},
		{name: "a redirect to HTTP", address: "https://a.example/x", status: 302, location: "http://a.example/y",
			err: "the redirect of the image is refused"},
		{name: "too many redirects", address: "https://a.example/x", status: 302, location: "https://a.example/x",
			err: "the redirect of the image is refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := webimage.New()
			var calls int
			f.SetTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Status: "404", Request: r,
					Header: http.Header{"Location": {tc.location}}, Body: io.NopCloser(bytes.NewReader(make([]byte, tc.size)))}, nil
			}))
			raw, err := f.Fetch(t.Context(), tc.address, nil)
			if tc.err == "" && (err != nil || len(raw) != tc.size) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatal(len(raw), err)
			}
			if tc.name == "too large" && !errors.Is(err, icon.ErrImage) || tc.name == "too many redirects" && calls != 6 {
				t.Fatal(calls, err)
			}
		})
	}
}
