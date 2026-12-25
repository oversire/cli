package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	answerTimeout = 2 * time.Minute
	fileTimeout   = 30 * time.Minute
	firstWait     = 5 * time.Second
	maxWait       = 5 * time.Minute
	lowRemaining  = 20 // calls that stay free for the daemon
	maxAnswer     = 256 << 20
)

// errExpired tells that the storage refused a signed address.
var errExpired = errors.New("the storage refused the signed address")

// statusError is an answer that a new try does not change.
type statusError struct {
	path string
	code int
}

func (e statusError) Error() string {
	if e.code == http.StatusUnauthorized || e.code == http.StatusForbidden {
		return fmt.Sprintf("Plane refused the token (HTTP %d) for %s. Examine PLANE_API_TOKEN and the access of its user.", e.code, e.path)
	}
	return fmt.Sprintf("GET %s: Plane gave HTTP %d", e.path, e.code)
}

func gone(err error) bool {
	var s statusError
	return errors.As(err, &s) && (s.code == http.StatusNotFound || s.code == http.StatusGone)
}

// refused is a final answer that is not about an unknown token.
func refused(err error) bool {
	var s statusError
	return errors.As(err, &s) && s.code != http.StatusUnauthorized && s.code != http.StatusForbidden
}

type clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
	return ctx.Err()
}

// getOnly refuses each request that can change data.
type getOnly struct{ base http.RoundTripper }

func (g getOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, fmt.Errorf("plane-move only reads: it refuses %s", r.Method)
	}
	return g.base.RoundTrip(r)
}

// client reads Plane and its file storage, one call at a time.
type client struct {
	host, workspace, token string
	api, storage           *http.Client
	clock                  clock
	gap                    time.Duration // between two API calls
	next                   time.Time     // the earliest time of the next API call
	calls                  int
	tick                   func(trouble string) // after each try
}

func newClient(host, workspace, token string, perMinute int, c clock) *client {
	transport := getOnly{http.DefaultTransport}
	return &client{
		host: host, workspace: workspace, token: token, clock: c, gap: time.Minute / time.Duration(perMinute),
		// A redirect of the API would carry the token to another host.
		api: &http.Client{Transport: transport, Timeout: answerTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		storage: &http.Client{Transport: transport, Timeout: fileTimeout},
		tick:    func(string) {},
	}
}

func (c *client) v1() string { return "/api/v1/workspaces/" + c.workspace + "/" }
func (c *client) v2() string { return "/api/v2/workspaces/" + c.workspace + "/" }

// get gives the bytes of one API answer. It waits through a lost network, a 429 and a 5xx.
func (c *client) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	address := c.host + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	wait := firstWait
	for {
		if err := c.clock.Sleep(ctx, c.next.Sub(c.clock.Now())); err != nil {
			return nil, err
		}
		c.next = c.clock.Now().Add(c.gap)
		c.calls++
		data, resp, err := c.once(ctx, address)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		trouble := ""
		switch {
		case err != nil:
			trouble = "Plane gives no answer"
		case resp.StatusCode == http.StatusTooManyRequests:
			c.next = c.reset(resp.Header)
			c.tick("Plane gave HTTP 429")
			continue
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout:
			trouble = "Plane gave HTTP " + strconv.Itoa(resp.StatusCode)
		case resp.StatusCode >= 300:
			c.throttle(resp.Header)
			return nil, statusError{path, resp.StatusCode}
		case !json.Valid(data):
			trouble = "the answer of Plane is not JSON"
		default:
			c.throttle(resp.Header)
			c.tick("")
			return data, nil
		}
		c.tick(trouble)
		if err := c.clock.Sleep(ctx, wait); err != nil {
			return nil, err
		}
		wait = min(2*wait, maxWait)
	}
}

func (c *client) once(ctx context.Context, address string) ([]byte, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("X-Api-Key", c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "oversire")
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return data, resp, err
}

func (c *client) throttle(h http.Header) {
	if left, err := strconv.Atoi(h.Get("X-RateLimit-Remaining")); err == nil && left < lowRemaining {
		c.next = c.reset(h)
	}
}

// reset gives the time of the next permitted call, from the headers.
func (c *client) reset(h http.Header) time.Time {
	now := c.clock.Now()
	at := now.Add(time.Minute)
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		at = now.Add(time.Duration(s) * time.Second)
	} else if unix, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		at = time.Unix(unix, 0)
	}
	if latest := now.Add(maxWait); at.After(latest) {
		return latest
	}
	if first := now.Add(c.gap); at.Before(first) {
		return first
	}
	return at
}

// file writes the bytes of a signed address to the file at to. The address gets no token.
// No error holds the address.
func (c *client) file(ctx context.Context, address, to string) error {
	base, err := url.Parse(c.host)
	if err != nil {
		return errors.New("the Plane host is not an address")
	}
	signed, err := base.Parse(address)
	if err != nil {
		return errors.New("Plane gave a file address that is not valid")
	}
	wait := firstWait
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, signed.String(), nil)
		if err != nil {
			return errors.New("Plane gave a file address that is not valid")
		}
		trouble := "the storage gives no answer"
		if resp, err := c.storage.Do(req); err == nil {
			code := resp.StatusCode
			switch {
			case code == http.StatusOK:
				err = save(to, resp.Body)
				_ = resp.Body.Close()
				var disk *fs.PathError
				var rename *os.LinkError
				if err == nil || errors.As(err, &disk) || errors.As(err, &rename) {
					return err
				}
				trouble = "the storage stopped in a file"
			case code == http.StatusBadRequest || code == http.StatusUnauthorized || code == http.StatusForbidden:
				_ = resp.Body.Close()
				return errExpired
			case code == http.StatusTooManyRequests || code >= 500:
				_ = resp.Body.Close()
				trouble = "the storage gave HTTP " + strconv.Itoa(code)
			default:
				_ = resp.Body.Close()
				return statusError{"a file of the storage", code}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.tick(trouble)
		if err := c.clock.Sleep(ctx, wait); err != nil {
			return err
		}
		wait = min(2*wait, maxWait)
	}
}

// save writes through a temporary name, so a file that exists is complete.
func save(path string, from io.Reader) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".part-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	if err = cmp.Or(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name()) // the next run does not read a part
	}
	return err
}
