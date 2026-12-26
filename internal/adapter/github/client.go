// Package github reads and writes GitHub through the gh CLI and its login. The daemon holds no GitHub token.
package github

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

const (
	gateKey   = "github.com"
	callLimit = time.Minute
	loginHint = "Not authenticated. Run: gh auth login"
)

// Runner runs gh. It must not log: gh exits with 1 for a 304, and a logged runner writes a warning for it.
// An exit that is not 0 gives an error with ExitCode() int.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Env is the I/O of the GitHub adapters.
type Env struct {
	Runner   Runner
	Gates    *vendors.Gates
	CacheDir string // folder for the kept answers; "": keep none
	Now      func() time.Time
	Log      *slog.Logger
}

// limits are the rules of the gate of github.com.
func limits() vendors.Limits {
	return vendors.Limits{
		PerMinute: 150, Burst: 10, Concurrent: 3, Reserved: 1,
		FirstBlock: time.Minute, MaxBlock: 30 * time.Minute, Quiet: 10 * time.Minute,
	}
}

// Client is the one door to GitHub. Its state is in files, so many clients can share one login.
type Client struct {
	env     Env
	gate    *vendors.Gate
	answers answers
}

// NewClient does no I/O.
func NewClient(env Env) *Client {
	dir := ""
	if env.CacheDir != "" {
		dir = filepath.Join(env.CacheDir, "github-etags")
	}
	return &Client{env: env, gate: env.Gates.Get(gateKey, limits()), answers: answers{dir: dir, now: env.Now}}
}

// Answer describes one conditional GET.
type Answer struct {
	Status int
	ETag   string
	Budget *checks.CIBudget // nil: GitHub sent no quota
}

// Get is a GET with the ETag of the kept answer. A 304 costs no quota and gives the kept body.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	_, err := c.GetIf(ctx, path, "", out)
	return err
}

// GetIf is a GET with the ETag of the caller: a 304 leaves out as it is.
// With an empty etag it works as Get: out is always filled and the status is 200.
func (c *Client) GetIf(ctx context.Context, path, etag string, out any) (Answer, error) {
	var kept []byte
	own := false // the ETag is that of the kept answer
	if etag == "" {
		etag, kept, own = c.answers.get(path)
	}
	var header []string
	if etag != "" {
		header = []string{"-H", "If-None-Match: " + etag}
	}
	resp, err := c.call(ctx, http.MethodGet, path, nil, header...)
	if err != nil {
		return Answer{}, err
	}
	a := Answer{Status: resp.status, ETag: cmp.Or(resp.header.Get("Etag"), etag), Budget: resp.budget}
	body := resp.body
	if resp.status == http.StatusNotModified {
		if !own {
			return a, nil
		}
		a.Status, body = http.StatusOK, kept
	}
	if err := decode(path, body, out); err != nil {
		return Answer{}, err
	}
	if tag := resp.header.Get("Etag"); resp.status == http.StatusOK && tag != "" {
		c.answers.put(path, tag, body)
	}
	return a, nil
}

// Send is a REST write. A person waits for it, so it goes before the reads. body and out can be nil.
func (c *Client) Send(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := c.call(vendors.WithUser(ctx), method, path, payload)
	if err != nil || out == nil || len(resp.body) == 0 {
		return err
	}
	return decode(path, resp.body, out)
}

// Tail gives the last n bytes of a file behind a redirect, for example a job log.
// gh follows the redirect and does not send its token to the storage host.
func (c *Client) Tail(ctx context.Context, path string, n int) (string, error) {
	// The storage takes no range from the end, so the size comes first.
	size := 0
	head, err := c.call(ctx, http.MethodHead, path, nil)
	if errors.Is(err, vendors.ErrRateLimited) {
		return "", err
	}
	if err == nil {
		size, _ = strconv.Atoi(head.header.Get("Content-Length"))
	}
	var args []string
	if size > n {
		args = []string{"-H", fmt.Sprintf("Range: bytes=%d-", size-n)}
	}
	// A log has color codes. Without the flag, a new gh drops the body. An old gh does not know the flag.
	resp, err := c.call(ctx, http.MethodGet, path, nil, append(args, "--allow-escape-sequences")...)
	if err != nil && strings.Contains(err.Error(), "unknown flag") {
		resp, err = c.call(ctx, http.MethodGet, path, nil, args...)
	}
	if vendors.Code(err) == "410" {
		return "", &vendors.Error{Kind: vendors.ErrNotFound}
	}
	if err != nil {
		return "", err
	}
	text, cut := resp.body, resp.status == http.StatusPartialContent
	if !cut && len(text) > n {
		text, cut = text[len(text)-n:], true
	}
	if cut {
		// The first line is a part.
		if i := bytes.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	return strings.ToValidUTF8(string(text), "\uFFFD"), nil
}

// Identity gives the user of the gh login. It keeps no answer, so a probe saves nothing.
func (c *Client) Identity(ctx context.Context) (vendors.Identity, error) {
	resp, err := c.call(ctx, http.MethodGet, "user", nil)
	if err != nil {
		return vendors.Identity{}, err
	}
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if json.Unmarshal(resp.body, &u) != nil || u.Login == "" {
		return vendors.Identity{}, vendors.Decoding("no user in the answer")
	}
	return vendors.Identity{Person: vendors.PersonRef{ID: strconv.FormatInt(u.ID, 10), Name: cmp.Or(u.Name, u.Login), Login: u.Login}}, nil
}

type graphAnswer struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"errors"`
}

// graphQL decodes the data of one query into out.
func (c *Client) graphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	resp, err := c.call(ctx, http.MethodPost, "graphql", payload)
	if err != nil {
		return err
	}
	var a graphAnswer
	if err := decode("graphql", resp.body, &a); err != nil {
		return err
	}
	if len(a.Errors) > 0 {
		if a.Errors[0].Type == "NOT_FOUND" {
			return &vendors.Error{Kind: vendors.ErrNotFound}
		}
		return vendors.Vendor("graphql", clip(a.Errors[0].Message, 200))
	}
	if len(a.Data) == 0 || string(a.Data) == "null" {
		return vendors.Decoding("no data in the GraphQL answer")
	}
	return decode("graphql", a.Data, out)
}

// cli runs a gh command that is not "gh api", for example "gh search prs".
func (c *Client) cli(ctx context.Context, args ...string) (stdout []byte, err error) {
	ctx, line := c.gate.Line(ctx, "github "+args[0], true) // each command of this kind is a read
	defer func() { line.End(err) }()
	leave, err := line.Enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	out, err := c.exec(ctx, nil, args)
	if err != nil {
		return nil, err
	}
	if out.failed != nil {
		return nil, c.noAnswer(out)
	}
	return out.stdout, nil
}

// call sends one "gh api" through the gate. A block starts before the call leaves the gate,
// so that no parked call goes first.
func (c *Client) call(ctx context.Context, method, path string, body []byte, extra ...string) (_ response, err error) {
	args := append([]string{"api", "-i", "-X", method, path}, extra...)
	if body != nil {
		args = append(args, "--input", "-")
	}
	// A GraphQL query is a POST that reads.
	read := method == http.MethodGet || method == http.MethodHead || path == "graphql" && !bytes.HasPrefix(body, []byte(`{"query":"mutation`))
	ctx, line := c.gate.Line(ctx, "github "+method, read)
	clean, _, _ := strings.Cut(path, "?")
	line.Add(slog.String("path", clean))
	defer func() { line.End(err) }()
	leave, err := line.Enter(ctx)
	if err != nil {
		return response{}, err
	}
	defer leave()
	out, err := c.exec(ctx, body, args)
	if err != nil {
		return response{}, err
	}
	resp, ok := parseResponse(out.stdout)
	line.Add(slog.Int("status", resp.status))
	if resp.budget != nil {
		line.Add(slog.Int("remaining", resp.budget.Remaining))
		c.gate.Record(cmp.Or(resp.header.Get("X-Ratelimit-Resource"), "core"), *resp.budget)
	}
	if !ok {
		return response{}, c.noAnswer(out)
	}
	if err := c.refusal(path, resp); err != nil {
		return response{}, err
	}
	// gh exits with 1 for GraphQL errors. For each other 2xx answer, it did not print all of the body.
	if out.failed != nil && resp.status < 300 && path != "graphql" {
		return response{}, c.noAnswer(out)
	}
	return resp, nil
}

type output struct {
	stdout, stderr []byte
	failed         error // the error of the runner
}

// exec runs gh with a time limit. It reads no part of the output of a stopped process.
func (c *Client) exec(ctx context.Context, stdin []byte, args []string) (output, error) {
	limited, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	stdout, stderr, err := c.env.Runner.Run(limited, "gh", args, stdin)
	if err != nil {
		var exit interface{ ExitCode() int }
		switch {
		case ctx.Err() != nil:
			return output{}, ctx.Err()
		case limited.Err() != nil:
			return output{}, &vendors.Error{Kind: vendors.ErrTransport, Message: "GitHub did not answer in 60 s."}
		case errors.As(err, &exit) && exit.ExitCode() == -1:
			return output{}, &vendors.Error{Kind: vendors.ErrTransport, Message: "gh was stopped."}
		}
	}
	return output{stdout, stderr, err}, nil
}

// refusal gives the error of an answer, and starts a block when GitHub asks for a pause.
func (c *Client) refusal(path string, r response) error {
	var paused error
	switch {
	case r.status == http.StatusForbidden || r.status == http.StatusTooManyRequests:
		paused = c.pause(r)
	case r.status == http.StatusOK && path == "graphql":
		paused = c.graphPause(r)
	}
	if paused != nil {
		return paused
	}
	err := vendors.StatusError(r.status, 0, errorText(r.status, r.body)) // no wait time: pause takes each 429
	if errors.Is(err, vendors.ErrUnauthorized) {
		return &vendors.Error{Kind: vendors.ErrUnauthorized, Message: loginHint}
	}
	return err
}

// pause starts the block that a 403 or a 429 asks for. nil: the answer asks for none.
func (c *Client) pause(r response) error {
	seconds, _ := strconv.Atoi(r.header.Get("Retry-After"))
	switch {
	case seconds > 0:
		return c.block(vendors.BlockSecondary, time.Duration(seconds)*time.Second, time.Time{})
	case r.budget != nil && r.budget.Remaining == 0:
		return c.block(vendors.BlockPrimary, 0, r.budget.ResetAt)
	case r.status == http.StatusTooManyRequests || containsAny(string(r.body), "secondary rate limit", "abuse", "scraping"):
		return c.block(vendors.BlockSecondary, 0, time.Time{})
	}
	return nil
}

// graphPause starts the block that the errors of a GraphQL answer ask for. nil: they ask for none.
func (c *Client) graphPause(r response) error {
	var a graphAnswer
	_ = json.Unmarshal(r.body, &a) // graphQL reports a bad body
	for _, e := range a.Errors {
		limited := e.Type == "RATE_LIMITED"
		switch {
		case limited && r.budget != nil && r.budget.Remaining == 0:
			return c.block(vendors.BlockPrimary, 0, r.budget.ResetAt)
		case limited || containsAny(e.Message, "secondary rate limit"):
			return c.block(vendors.BlockSecondary, 0, time.Time{})
		}
	}
	return nil
}

func (c *Client) block(kind vendors.BlockKind, retryAfter time.Duration, resetAt time.Time) error {
	b := c.gate.Block(kind, retryAfter, resetAt)
	return vendors.RateLimited(b.Until.Sub(c.env.Now()))
}

// noAnswer reads the error of a gh run that gave no HTTP answer. The first match wins.
func (c *Client) noAnswer(o output) error {
	text := strings.TrimSpace(string(o.stderr))
	var exit interface{ ExitCode() int }
	switch {
	case strings.HasPrefix(text, "unknown flag"):
		// The usage text of gh follows, and it has words of the cases below.
		line, _, _ := strings.Cut(text, "\n")
		return vendors.Vendor("gh", line)
	case containsAny(text, "rate limit", "abuse detection", "scraping"):
		return c.block(vendors.BlockSecondary, 0, time.Time{})
	case containsAny(text, "error connecting", "dial tcp", "no such host", "x509", "tls", "timeout"):
		return &vendors.Error{Kind: vendors.ErrTransport, Message: clip(text, 120)}
	case containsAny(text, "auth", "login", "bad credentials"):
		return &vendors.Error{Kind: vendors.ErrUnauthorized, Message: loginHint}
	case containsAny(text, "404", "could not resolve to a repository"):
		return &vendors.Error{Kind: vendors.ErrNotFound}
	case o.failed != nil && !errors.As(o.failed, &exit):
		return &vendors.Error{Kind: vendors.ErrTransport, Message: "GitHub CLI not found. Install gh."}
	}
	return vendors.Vendor("gh", clip(cmp.Or(text, "gh failed"), 120))
}

// response is the HTTP answer that "gh api -i" prints.
type response struct {
	status int
	header http.Header
	body   []byte
	budget *checks.CIBudget
}

func parseResponse(stdout []byte) (response, bool) {
	r := textproto.NewReader(bufio.NewReader(bytes.NewReader(stdout)))
	line, err := r.ReadLine()
	fields := strings.Fields(line)
	if err != nil || len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return response{}, false
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return response{}, false
	}
	mime, err := r.ReadMIMEHeader()
	if err != nil {
		return response{}, false
	}
	body, err := io.ReadAll(r.R)
	if err != nil {
		return response{}, false
	}
	resp := response{status: status, header: http.Header(mime), body: body}
	limit, errLimit := strconv.Atoi(resp.header.Get("X-Ratelimit-Limit"))
	left, errLeft := strconv.Atoi(resp.header.Get("X-Ratelimit-Remaining"))
	reset, errReset := strconv.ParseInt(resp.header.Get("X-Ratelimit-Reset"), 10, 64)
	if errLimit == nil && errLeft == nil && errReset == nil {
		resp.budget = &checks.CIBudget{Limit: limit, Remaining: left, ResetAt: time.Unix(reset, 0).UTC()}
	}
	return resp, true
}

// errorText gives the message of an error answer. It never gives the raw body.
func errorText(status int, body []byte) string {
	var a struct {
		Message string `json:"message"`
		Errors  []any  `json:"errors"` // a text, or an object with a message
	}
	_ = json.Unmarshal(body, &a)
	var parts []string
	add := func(v any) {
		if s, _ := v.(string); s != "" {
			parts = append(parts, s)
		}
	}
	add(a.Message)
	for _, e := range a.Errors {
		if o, ok := e.(map[string]any); ok {
			e = o["message"]
		}
		add(e)
	}
	if len(parts) == 0 {
		return fmt.Sprintf("GitHub gave HTTP %d", status)
	}
	return clip(strings.Join(parts, ": "), 200)
}

func decode(what string, body []byte, out any) error {
	if json.Unmarshal(body, out) != nil {
		return vendors.Decoding(what)
	}
	return nil
}

// containsAny ignores the case of text. Each of the subs is lower case.
func containsAny(text string, subs ...string) bool {
	text = strings.ToLower(text)
	for _, s := range subs {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// clip cuts text to at most n characters.
func clip(text string, n int) string {
	if r := []rune(text); len(r) > n {
		return string(r[:n])
	}
	return text
}
