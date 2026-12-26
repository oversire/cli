package webimage_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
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
	_, err = f.Fetch(t.Context(), address)
	if n := dials.Load(); n != 0 || err == nil || !strings.Contains(err.Error(), "the image is not at a public address") {
		t.Fatal("a private address was dialed", n, err)
	}
	f.Trust([]string{"127.0.0.1"})
	if _, err = f.Fetch(t.Context(), address); err == nil || dials.Load() == 0 {
		t.Fatal("the tracker host was not dialed", err)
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
			raw, err := f.Fetch(t.Context(), tc.address)
			if tc.err == "" && (err != nil || len(raw) != tc.size) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatal(len(raw), err)
			}
			if tc.name == "too large" && !errors.Is(err, icon.ErrImage) || tc.name == "too many redirects" && calls != 6 {
				t.Fatal(calls, err)
			}
		})
	}
}
