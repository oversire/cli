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

// maxRefusal is the largest part of an answer that Upload reads.
const maxRefusal = 4 << 10

// Client does the calls.
type Client struct {
	http      *http.Client
	forwarded bool
}

// New gives a client that sends its calls with c.
func New(c *http.Client) *Client { return &Client{http: c} }

// NewForwarded is New for the calls of a member daemon to home: each call has the header app.ForwardedHeader.
func NewForwarded(c *http.Client) *Client { return &Client{http: c, forwarded: true} }

// Do sends one call with the credential token, if it is not "". A nil in sends no body, and a nil out reads none. An
// answer that is not 2xx gives *app.RemoteError. No answer gives an error that is app.ErrDown. A 2xx answer that is
// not valid gives an error that is app.ErrBadAnswer. An out of type *[]byte gets the bytes of a 2xx answer as they
// came, with no check of the JSON. It gets them also from a cut answer, which stays app.ErrBadAnswer.
func (c *Client) Do(ctx context.Context, method, url, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := c.request(ctx, method, url, token, "application/json", body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return refusal(resp, data)
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
	} else if err == nil && out != nil && resp.StatusCode != http.StatusNoContent {
		err = json.Unmarshal(data, out) // an empty body is not valid JSON
	}
	if err != nil {
		return fmt.Errorf("the answer of %s %w: %w", url, app.ErrBadAnswer, err)
	}
	return nil
}

// Upload sends the size bytes of the tar body with PUT. Its errors are those of Do, but the answer of a 2xx is not
// read, and app.RemoteError.Body holds only the start of an answer.
func (c *Client) Upload(ctx context.Context, url, token string, body io.Reader, size int64) error {
	req, err := c.request(ctx, http.MethodPut, url, token, "application/x-tar", body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusal)) // the status is the error, also with a cut text
		return refusal(resp, data)
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, url, token, content string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", content)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if c.forwarded {
		req.Header.Set(app.ForwardedHeader, "1")
	}
	return req, nil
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
