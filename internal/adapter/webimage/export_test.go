package webimage

import "net/http"

// Public tells if a download can reach an address.
var Public = public

// SetTransport answers the downloads with rt in place of the network.
func (f *Fetcher) SetTransport(rt http.RoundTripper) { f.transport = rt }
