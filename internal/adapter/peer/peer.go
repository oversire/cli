// Package peer calls the /v1 API of a different daemon or of the cloud.
package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/core/app"
)

// maxAnswer is the largest answer that Do reads. A page of store records can be large.
const maxAnswer = 64 << 20

// Client does the calls.
type Client struct{ http *http.Client }

// New gives a client that sends its calls with c.
func New(c *http.Client) *Client { return &Client{http: c} }

// Do sends one call with the credential token, if it is not "". A nil in sends no body, and a nil out reads none. An
// answer that is not 2xx gives *app.RemoteError. No answer gives an error that is app.ErrDown.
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
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer)) // a part of an answer is not valid JSON
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return refusal(resp, data)
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the answer of %s is not valid: %w", url, err)
	}
	return nil
}

// refusal gives the error of an answer that is not 2xx.
func refusal(resp *http.Response, data []byte) *app.RemoteError {
	var body struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &body) // an answer with no JSON has no text
	seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	return &app.RemoteError{Code: resp.StatusCode, Status: resp.Status, Text: body.Error, Body: data,
		RetryAfter: time.Duration(seconds) * time.Second}
}
