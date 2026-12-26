// Package releases downloads the releases of the vendor CLIs.
package releases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Client does the downloads. No call has a token.
type Client struct {
	http  *http.Client
	agent string
}

// New gives a client that sends its calls with c and the User-Agent userAgent. c must follow redirects.
func New(c *http.Client, userAgent string) *Client { return &Client{http: c, agent: userAgent} }

// Get gives the body of url, at most limit bytes. An accept of "" sends no Accept header. The time limit is that of
// ctx.
func (c *Client) Get(ctx context.Context, url, accept string, limit int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Cache-Control", "no-cache") // a cached index hides a new release
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	host := req.URL.Hostname()
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case host == "api.github.com" && (res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusTooManyRequests):
		return nil, errors.New("GitHub allows 60 calls in one hour without a login. Try again later.") //nolint:staticcheck // a person reads the text
	case res.StatusCode < 200 || res.StatusCode > 299:
		return nil, fmt.Errorf("%s returned %d.", host, res.StatusCode) //nolint:staticcheck // a person reads the text
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("The answer of %s is larger than %d KiB. OverSire installs nothing.", host, limit>>10) //nolint:staticcheck // a person reads the text
	}
	return data, nil
}
