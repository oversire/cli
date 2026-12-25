// Package peer calls the /v1 API of a different daemon.
package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/oversire/cli/internal/core/app"
)

// maxAnswer is the largest answer that Do reads.
const maxAnswer = 1 << 22

// Client does the calls.
type Client struct{ http *http.Client }

// New gives a client that sends its calls with c.
func New(c *http.Client) *Client { return &Client{http: c} }

// Do sends one call with the credential token. A nil in sends no body, and a nil out reads none. An answer that is not
// 2xx gives *app.RemoteError. No answer gives an error that is app.ErrDown.
func (c *Client) Do(ctx context.Context, method, url, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &app.RemoteError{Code: resp.StatusCode, Status: resp.Status}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(out)
}
