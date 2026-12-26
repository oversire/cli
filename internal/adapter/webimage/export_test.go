package webimage

import "net/http"

// SetTransport answers the downloads with rt in place of the network.
func (f *Fetcher) SetTransport(rt http.RoundTripper) { f.transport = rt }
