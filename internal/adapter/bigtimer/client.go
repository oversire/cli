package bigtimer

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

const (
	callTimeout = 60 * time.Second
	maxBody     = 64 << 20
	pageSize    = 500
	// The server blocks an address for 15 minutes after more than 10 refused calls in 1 minute.
	refusedPause = time.Minute
)

// client sends the requests of one server and token.
type client struct {
	base, token string
	http        HTTP
	now         func() time.Time

	mu      sync.Mutex
	refused time.Time // the last 401
}

// open sends one request. A status that is not 2xx gives an error. The caller closes the body.
func (c *client) open(ctx context.Context, method, path string, query url.Values, header http.Header, body any) (*http.Response, error) {
	c.mu.Lock()
	stopped := !c.refused.IsZero() && c.now().Sub(c.refused) < refusedPause
	c.mu.Unlock()
	if stopped {
		return nil, &vendors.Error{Kind: vendors.ErrUnauthorized}
	}
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, in)
	if err != nil {
		return nil, vendors.Transport(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "oversire")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	maps.Copy(req.Header, header)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, vendors.Transport(err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.refused = c.now()
		c.mu.Unlock()
	}
	return nil, c.statusError(req, resp)
}

// call is open with JSON out and a time limit. A nil out drops the answer.
func (c *client) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := c.open(ctx, method, path, query, nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case err != nil:
		return vendors.Transport(err)
	case len(data) > maxBody:
		return vendors.Decoding(path + " is too large")
	case out != nil && json.Unmarshal(data, out) != nil:
		return vendors.Decoding(path)
	}
	return nil
}

// pages follows next_cursor. cut is true when most pages were not enough.
func pages[T any](ctx context.Context, c *client, path string, query url.Values, most int) (rows []T, cut bool, err error) {
	q := url.Values{}
	maps.Copy(q, query)
	q.Set("limit", strconv.Itoa(pageSize))
	for range most {
		var page struct {
			Items []T    `json:"items"`
			Next  string `json:"next_cursor"`
		}
		if err := c.call(ctx, http.MethodGet, path, q, nil, &page); err != nil {
			return nil, false, err
		}
		rows = append(rows, page.Items...)
		if page.Next == "" {
			return rows, false, nil
		}
		q.Set("cursor", page.Next)
	}
	return rows, true, nil
}

type problem struct {
	Code   string            `json:"code"`
	Detail string            `json:"detail"`
	Errors map[string]string `json:"errors"`
}

// statusError maps an answer that is not 2xx. No message has the token or the raw body.
func (c *client) statusError(req *http.Request, resp *http.Response) error {
	var p problem
	if data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10)); err == nil {
		_ = json.Unmarshal(data, &p) // a body that is not a problem has no code and no text
	}
	clean := func(s string) string { return strings.ReplaceAll(s, c.token, "***") }
	status := resp.StatusCode
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return vendors.StatusError(status, vendors.RetryAfter(resp.Header.Get("Retry-After")), "")
	}
	if wait, _ := strconv.Atoi(resp.Header.Get("Retry-After")); status == http.StatusServiceUnavailable && wait > 0 {
		return &vendors.Error{Kind: vendors.ErrRateLimited, Code: p.Code, Message: clean(p.Detail), RetryAfter: time.Duration(wait) * time.Second}
	}
	if status >= 300 && status < 400 {
		to, err := req.URL.Parse(resp.Header.Get("Location"))
		if err != nil {
			to = req.URL
		}
		return vendors.Vendor(strconv.Itoa(status), clean("Big Timer moved to "+to.Scheme+"://"+to.Host+". Set it as the server."))
	}
	if status == http.StatusBadRequest && p.Code == "validation" {
		if text := ruleText(req.URL.Path, p.Errors); text != "" {
			return vendors.Vendor(p.Code, clean(text))
		}
	}
	code, text := p.Code, p.Detail
	if code == "" || status >= 500 { // vendors.NoAnswer reads the status
		code = strconv.Itoa(status)
	}
	if text == "" {
		text = http.StatusText(status)
	}
	short := []rune(clean(text))
	return vendors.Vendor(code, string(short[:min(len(short), 160)]))
}

// ruleText gives simple text for a broken rule of a link, a parent or an epic, else "".
// An unknown server text stays in the message.
func ruleText(path string, errors map[string]string) string {
	if strings.Contains(path, "/relations") && len(errors) > 0 {
		return relationText(errors)
	}
	if text, ok := errors["parent_uuid"]; ok {
		return parentText(text)
	}
	for _, field := range []string{"epic_uuid", "kind", "health", "epic"} {
		if text, ok := errors[field]; ok {
			return epicText(field, text)
		}
	}
	return ""
}

func parentText(text string) string {
	has := func(s string) bool { return strings.Contains(text, s) }
	switch {
	case has("a sub-item cannot have sub-items"):
		return "Big Timer: a sub-item cannot have sub-items."
	case has("so it cannot be a sub-item"):
		return "Big Timer: an item with sub-items cannot become a sub-item."
	case has("another project"):
		return "Big Timer: a sub-item must be in the project of its parent."
	case has("the issue itself"):
		return "Big Timer: an item cannot be its own parent."
	case has("is an epic"):
		return "Big Timer: an epic is not a parent. Put the item in the epic."
	case has("epic cannot be a sub-item"):
		return "Big Timer: an epic cannot be a sub-item."
	}
	return "Big Timer: the parent is not valid (" + text + ")."
}

func relationText(errors map[string]string) string {
	field := slices.Sorted(maps.Keys(errors))[0]
	for _, f := range []string{"kind", "issue"} {
		if _, ok := errors[f]; ok {
			field = f
		}
	}
	text := errors[field]
	has := func(of, s string) bool { return field == of && strings.Contains(text, s) }
	switch {
	case has("issue", "to itself"):
		return "Big Timer: an item cannot relate to itself."
	case field == "issue" && strings.HasPrefix(text, "the link makes a cycle"):
		return "Big Timer: " + strings.Trim(text, ".") + "."
	case has("issue", "another workspace"):
		return "Big Timer: the items are in two workspaces."
	case has("kind", "the other issue is a duplicate"):
		return "Big Timer: the other item is a duplicate of this item already."
	case has("kind", "is a duplicate of another issue"):
		return "Big Timer: the item is a duplicate of another item already."
	}
	return "Big Timer: the relation is not valid (" + field + ": " + text + ")."
}

func epicText(field, text string) string {
	has := func(s string) bool { return strings.Contains(text, s) }
	switch {
	case field == "epic_uuid" && has("sub-item uses the epic of its parent"):
		return "Big Timer: a sub-item uses the epic of its parent."
	case field == "epic_uuid" && has("epic cannot be in an epic"):
		return "Big Timer: an epic cannot be in an epic."
	case field == "epic_uuid" && has("another project"):
		return "Big Timer: an epic must be in the project of its items."
	case field == "epic_uuid" && has("is not an epic"), field == "epic":
		return "Big Timer: the item is not an epic."
	case field == "kind":
		return "Big Timer: the kind of an item is fixed after create."
	case field == "health" && has("only an update on an epic"):
		return "Big Timer: only an update on an epic has a health."
	case field == "health":
		return "Big Timer: the health must be on_track, at_risk or off_track."
	}
	return "Big Timer: the epic is not valid (" + text + ")."
}
