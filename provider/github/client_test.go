package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)

// run is a Runner for the answers that are not HTTP answers.
type run func(ctx context.Context, args []string, stdin []byte) ([]byte, []byte, error)

func (r run) Run(ctx context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
	return r(ctx, args, stdin)
}

// rig is one login with an injected clock. A wait of the gate moves the clock.
type rig struct {
	mu      sync.Mutex
	now     time.Time
	answers *providertest.Answers
	env     provider.Env
}

func newRig(t *testing.T) *rig {
	r := &rig{now: t0, answers: providertest.NewAnswers()}
	gates := provider.NewGates(provider.GatesOptions{Now: r.clock, Sleep: func(_ context.Context, d time.Duration) error {
		r.advance(d)
		return nil
	}})
	r.env = provider.Env{
		Runner: providertest.GH(r.answers), Gates: gates, CacheDir: t.TempDir(), Now: r.clock,
		Log: slog.New(slog.DiscardHandler),
	}
	return r
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

func (r *rig) client() *Client { return NewClient(r.env) }

func (r *rig) sent() []*http.Request { return r.answers.Requests() }

// reply is an answer with a quota. etag "" sends no ETag.
func reply(status int, body, etag string, more ...string) providertest.Answer {
	h := http.Header{}
	h.Set("X-Ratelimit-Limit", "5000")
	h.Set("X-Ratelimit-Remaining", "4900")
	h.Set("X-Ratelimit-Reset", strconv.FormatInt(t0.Add(time.Hour).Unix(), 10))
	if etag != "" {
		h.Set("Etag", etag)
	}
	for i := 0; i+1 < len(more); i += 2 {
		h.Set(more[i], more[i+1])
	}
	return providertest.Answer{Status: status, Header: h, Body: body}
}

type doc struct {
	N int `json:"n"`
}

func TestAnswerParts(t *testing.T) {
	for name, tt := range map[string]struct {
		stdout string
		exit   int
		status int // 0: no answer
		body   string
	}{
		"LF":                    {stdout: "HTTP/2.0 200 OK\nEtag: \"a\"\n\n{}", status: 200, body: "{}"},
		"CRLF":                  {stdout: "HTTP/2.0 200 OK\nEtag: \"a\"\r\n\r\n{}", status: 200, body: "{}"},
		"304 with exit code 1":  {stdout: "HTTP/2.0 304 Not Modified\nEtag: \"a\"\r\n\r\n", exit: 1, status: 304},
		"204":                   {stdout: "HTTP/2.0 204 No Content\nDate: x\r\n\r\n", status: 204},
		"body with empty line":  {stdout: "HTTP/1.1 200 OK\r\nA: b\r\n\r\none\n\ntwo\r\n\r\nthree", status: 200, body: "one\n\ntwo\r\n\r\nthree"},
		"stdout with no answer": {stdout: "not an answer\n", exit: 1},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := parseResponse([]byte(tt.stdout))
			if ok != (tt.status != 0) || got.status != tt.status || string(got.body) != tt.body {
				t.Fatalf("%v %d %q", ok, got.status, got.body)
			}
			r := newRig(t)
			r.env.Runner = run(func(context.Context, []string, []byte) ([]byte, []byte, error) {
				var err error
				if tt.exit != 0 {
					err = providertest.ExitError(tt.exit)
				}
				return []byte(tt.stdout), nil, err
			})
			err := r.client().Send(t.Context(), "POST", "x", nil, nil)
			if wantErr := tt.status == 0; (err != nil) != wantErr {
				t.Fatal(err)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	long := strings.Repeat("é", 300)
	for name, tt := range map[string]struct {
		status  int
		body    string
		graphQL bool
		kind    error
		code    string
		message string
	}{
		"401":                {status: 401, body: `{"message":"Bad credentials"}`, kind: provider.ErrUnauthorized, message: loginHint},
		"404":                {status: 404, body: `{"message":"Not Found"}`, kind: provider.ErrNotFound, message: "Not found"},
		"422 with messages":  {status: 422, body: `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for o:b."},{"code":"x"}]}`, kind: provider.ErrVendor, code: "422", message: "Validation Failed: A pull request already exists for o:b."},
		"422 with texts":     {status: 422, body: `{"message":"Validation Failed","errors":["one","two"]}`, kind: provider.ErrVendor, code: "422", message: "Validation Failed: one: two"},
		"500 with JSON":      {status: 500, body: `{"message":"Server Error"}`, kind: provider.ErrVendor, code: "500", message: "Server Error"},
		"500 with no JSON":   {status: 500, body: `<html>secret</html>`, kind: provider.ErrVendor, code: "500", message: "GitHub gave HTTP 500"},
		"cut at 200":         {status: 500, body: `{"message":"` + long + `"}`, kind: provider.ErrVendor, code: "500", message: strings.Repeat("é", 200)},
		"graphql not found":  {graphQL: true, body: `{"errors":[{"type":"NOT_FOUND","message":"gone"}]}`, kind: provider.ErrNotFound, message: "Not found"},
		"graphql other":      {graphQL: true, body: `{"data":{},"errors":[{"message":"bad query"}]}`, kind: provider.ErrVendor, code: "graphql", message: "bad query"},
		"graphql no data":    {graphQL: true, body: `{"data":null}`, kind: provider.ErrDecoding, message: "Bad answer: no data in the GraphQL answer"},
		"a body of bad JSON": {status: 200, body: `{`, kind: provider.ErrDecoding, message: "Bad answer: x"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.client()
			var out doc
			var err error
			if tt.graphQL {
				r.answers.On("POST", "graphql", reply(200, tt.body, ""))
				err = c.graphQL(t.Context(), "query", nil, &out)
			} else {
				r.answers.On("GET", "x", reply(tt.status, tt.body, ""))
				err = c.Get(t.Context(), "x", &out)
			}
			if !errors.Is(err, tt.kind) || provider.Code(err) != tt.code || err.Error() != tt.message {
				t.Fatalf("%v %q %q", err, provider.Code(err), err)
			}
		})
	}

	r := newRig(t)
	r.answers.On("POST", "graphql", reply(200, `{"data":{"n":7}}`, ""))
	var out doc
	if err := r.client().graphQL(t.Context(), "q", map[string]any{"a": 1}, &out); err != nil || out.N != 7 {
		t.Fatal(out, err)
	}
	body, _ := io.ReadAll(r.sent()[0].Body)
	if string(body) != `{"query":"q","variables":{"a":1}}` {
		t.Fatal(string(body))
	}
}

func TestNoAnswer(t *testing.T) {
	exit := providertest.ExitError(1)
	for name, tt := range map[string]struct {
		stderr  string
		start   error
		kind    error
		message string
	}{
		"rate limit":      {stderr: "gh: API rate limit exceeded", start: exit, kind: provider.ErrRateLimited},
		"connection":      {stderr: "error connecting to api.github.com", start: exit, kind: provider.ErrTransport},
		"unknown CA":      {stderr: "x509: certificate signed by unknown authority", start: exit, kind: provider.ErrTransport},
		"login":           {stderr: "To get started, please run: gh auth login", start: exit, kind: provider.ErrUnauthorized, message: loginHint},
		"404":             {stderr: "gh: Not Found (HTTP 404)", start: exit, kind: provider.ErrNotFound},
		"no repository":   {stderr: "Could not resolve to a Repository", start: exit, kind: provider.ErrNotFound},
		"gh is not there": {start: errors.New("executable file not found"), kind: provider.ErrTransport, message: "GitHub CLI not found. Install gh."},
		"other":           {stderr: strings.Repeat("z", 300), start: exit, kind: provider.ErrVendor, message: strings.Repeat("z", 120)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.env.Runner = run(func(context.Context, []string, []byte) ([]byte, []byte, error) {
				return nil, []byte(tt.stderr), tt.start
			})
			c := r.client()
			for call, err := range map[string]error{"api": c.Get(t.Context(), "x", &doc{}), "cli": second(c.cli(t.Context(), "search", "prs"))} {
				// The block of the first call stops the second one.
				if !errors.Is(err, tt.kind) || tt.message != "" && err.Error() != tt.message {
					t.Fatal(call, err)
				}
				if tt.kind == provider.ErrVendor && provider.Code(err) != "gh" {
					t.Fatal(call, provider.Code(err))
				}
			}
		})
	}
}

func second[T any](_ T, err error) error { return err }

func TestStoppedCall(t *testing.T) {
	for name, tt := range map[string]struct {
		parent  func(context.Context) (context.Context, context.CancelFunc)
		live    bool // gh stops with no end of a context
		kind    error
		message string
		after   time.Duration
	}{
		"the limit": {kind: provider.ErrTransport, message: "GitHub did not answer in 60 s.", after: time.Minute},
		"a cancel of the caller": {kind: context.Canceled, after: time.Second, parent: func(ctx context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			time.AfterFunc(time.Second, cancel)
			return ctx, cancel
		}},
		"a deadline of the caller": {kind: context.DeadlineExceeded, after: time.Second, parent: func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, time.Second)
		}},
		"-1 with a live context": {live: true, kind: provider.ErrTransport, message: "gh was stopped."},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				gates := provider.NewGates(provider.GatesOptions{})
				c := NewClient(provider.Env{
					Gates: gates, CacheDir: dir, Now: time.Now, Log: slog.New(slog.DiscardHandler),
					Runner: run(func(ctx context.Context, _ []string, _ []byte) ([]byte, []byte, error) {
						if !tt.live {
							<-ctx.Done()
						}
						// A part of an answer, with a text that would start a block.
						return []byte("HTTP/2.0 403 Forbidden\n\r\nsecondary rate limit"), []byte("rate limit"), providertest.ExitError(-1)
					}),
				})
				ctx := t.Context()
				if tt.parent != nil {
					var cancel context.CancelFunc
					ctx, cancel = tt.parent(ctx)
					defer cancel()
				}
				start := time.Now()
				err := c.Get(ctx, "x", &doc{})
				if !errors.Is(err, tt.kind) || tt.message != "" && err.Error() != tt.message || time.Since(start) != tt.after {
					t.Fatal(err, time.Since(start))
				}
				if s := gates.Status(); s[0].Block != nil {
					t.Fatal(s[0].Block)
				}
			})
		})
	}
}

func TestBlocks(t *testing.T) {
	reset := t0.Add(time.Hour)
	empty := []string{"X-Ratelimit-Remaining", "0"}
	limited := `{"errors":[{"type":"RATE_LIMITED","message":"limit"}]}`
	for name, tt := range map[string]struct {
		answer providertest.Answer
		stderr string
		kind   provider.BlockKind // "": no block
		until  time.Time
		err    error
	}{
		"retry after":           {answer: reply(403, `{}`, "", "Retry-After", "90"), kind: provider.BlockSecondary, until: t0.Add(91 * time.Second)},
		"403 with no calls":     {answer: reply(403, `{}`, "", empty...), kind: provider.BlockPrimary, until: reset.Add(time.Second)},
		"429 with calls":        {answer: reply(429, `{}`, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"403 secondary":         {answer: reply(403, `{"message":"You have exceeded a Secondary Rate Limit"}`, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"403 abuse":             {answer: reply(403, `{"message":"abuse detection"}`, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"403 scraping":          {answer: reply(403, `scraping`, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"403 other":             {answer: reply(403, `{"message":"Must have admin rights"}`, ""), err: provider.ErrForbidden},
		"graphql no calls":      {answer: reply(200, limited, "", empty...), kind: provider.BlockPrimary, until: reset.Add(time.Second)},
		"graphql with calls":    {answer: reply(200, limited, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"graphql secondary":     {answer: reply(200, `{"errors":[{"message":"secondary rate limit"}]}`, ""), kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
		"stderr with no answer": {stderr: "You have triggered an abuse detection mechanism", kind: provider.BlockSecondary, until: t0.Add(time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			path := "x"
			graph := strings.HasPrefix(name, "graphql")
			if graph {
				path = "graphql"
				r.answers.On("POST", path, tt.answer)
			} else {
				r.answers.On("GET", path, tt.answer)
			}
			calls := 0
			if tt.stderr != "" {
				r.env.Runner = run(func(context.Context, []string, []byte) ([]byte, []byte, error) {
					calls++
					return nil, []byte(tt.stderr), providertest.ExitError(1)
				})
			}
			call := func(c *Client) error {
				if graph {
					return c.graphQL(t.Context(), "q", nil, &doc{})
				}
				return c.Get(t.Context(), path, &doc{})
			}
			c := r.client()
			err := call(c)
			block := r.env.Gates.Status()[0].Block
			if tt.kind == "" {
				if block != nil || !errors.Is(err, tt.err) {
					t.Fatal(block, err)
				}
				return
			}
			var e *provider.Error
			if !errors.As(err, &e) || e.Kind != provider.ErrRateLimited || e.RetryAfter != tt.until.Sub(t0) {
				t.Fatal(err, e.RetryAfter)
			}
			if block == nil || block.Kind != tt.kind || !block.Until.Equal(tt.until) {
				t.Fatal(block)
			}
			// The same client, and a client of the other adapter on the same Gates.
			for _, other := range []*Client{c, r.client()} {
				if err := call(other); !errors.Is(err, provider.ErrRateLimited) {
					t.Fatal(err)
				}
			}
			if n := len(r.sent()) + calls; n != 1 {
				t.Fatal("calls", n)
			}
		})
	}
}

func TestGetKeepsAnswers(t *testing.T) {
	r := newRig(t)
	r.answers.On("GET", "a", reply(200, `{"n":1}`, `"v1"`), reply(304, "", `"v1"`))
	r.answers.On("GET", "b", reply(200, `{"n":2}`, `"v2"`), reply(304, "", `"v2"`))
	get := func(c *Client, path string, want int) {
		t.Helper()
		var out doc
		if err := c.Get(t.Context(), path, &out); err != nil || out.N != want {
			t.Fatal(out, err)
		}
	}
	tag := func() string { return r.sent()[len(r.sent())-1].Header.Get("If-None-Match") }
	c := r.client()
	get(c, "a", 1)
	get(c, "a", 1) // 304
	if tag() != `"v1"` {
		t.Fatal(tag())
	}
	get(r.client(), "a", 1)
	if tag() != `"v1"` {
		t.Fatal("a second client:", tag())
	}

	var out doc
	a, err := c.GetIf(t.Context(), "b", `"old"`, &out)
	want := &wire.CIBudget{Limit: 5000, Remaining: 4900, ResetAt: t0.Add(time.Hour)}
	if err != nil || out.N != 2 || a.Status != 200 || a.ETag != `"v2"` || *a.Budget != *want || tag() != `"old"` {
		t.Fatal(out, a, err)
	}
	out = doc{}
	if a, err = c.GetIf(t.Context(), "b", `"v2"`, &out); err != nil || a.Status != 304 || out.N != 0 {
		t.Fatal(out, a, err)
	}
	if a, err = r.client().GetIf(t.Context(), "b", "", &out); err != nil || a.Status != 200 || a.ETag != `"v2"` || out.N != 2 || tag() != `"v2"` {
		t.Fatal("a new client:", out, a, err)
	}
	if got := r.env.Gates.Status()[0].Budgets["core"]; got != *want {
		t.Fatal(got)
	}
}

func TestAnswerFiles(t *testing.T) {
	get := func(t *testing.T, r *rig, path, body string) {
		t.Helper()
		r.answers.On("GET", path, reply(200, body, `"e"`))
		var out any
		if err := r.client().Get(t.Context(), path, &out); err != nil {
			t.Fatal(err)
		}
	}
	dir := func(r *rig) string { return filepath.Join(r.env.CacheDir, "github-etags") }
	// old writes a file with its last use this long ago.
	old := func(t *testing.T, r *rig, name string, size int, age time.Duration) {
		t.Helper()
		file := filepath.Join(dir(r), name)
		at := r.clock().Add(-age)
		if err := errors.Join(os.MkdirAll(dir(r), 0o700), os.WriteFile(file, make([]byte, size), 0o600), os.Chtimes(file, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	has := func(r *rig, name string) bool {
		_, err := os.Stat(filepath.Join(dir(r), name))
		return err == nil
	}
	kept := func(r *rig, path string) string { return filepath.Base(r.client().answers.file(path)) }

	for name, run := range map[string]func(t *testing.T, r *rig){
		"modes": func(t *testing.T, r *rig) {
			get(t, r, "a", `1`)
			for file, mode := range map[string]os.FileMode{dir(r): 0o700, filepath.Join(dir(r), kept(r, "a")): 0o600} {
				if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != mode {
					t.Fatal(file, err)
				}
			}
		},
		"a bad file is a miss and goes": func(t *testing.T, r *rig) {
			for _, data := range []string{"no JSON", `{"v":2,"key":"a","etag":"x"}`, `{"v":1,"key":"other"}`, `{"v":1,"key":"a","body":"eA=="}`} {
				old(t, r, kept(r, "a"), 0, 0)
				if err := os.WriteFile(filepath.Join(dir(r), kept(r, "a")), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, _, ok := r.client().answers.get("a"); ok || has(r, kept(r, "a")) {
					t.Fatal(data)
				}
			}
		},
		"the file limit": func(t *testing.T, r *rig) {
			old(t, r, "oldest", 1, 3*time.Hour)
			for i := range maxFiles - 1 {
				old(t, r, strconv.Itoa(i), 1, 2*time.Hour)
			}
			get(t, r, "a", `1`)
			if has(r, "oldest") || !has(r, "0") || !has(r, kept(r, "a")) {
				t.Fatal("not the oldest use")
			}
		},
		"the byte limit": func(t *testing.T, r *rig) {
			old(t, r, "older", 10<<20, 2*time.Hour)
			old(t, r, "newer", 10<<20, time.Hour)
			get(t, r, "a", `1`)
			if has(r, "older") || !has(r, "newer") {
				t.Fatal("not the oldest use")
			}
		},
		"the age": func(t *testing.T, r *rig) {
			get(t, r, "used", `1`)
			get(t, r, "unused", `1`)
			r.advance(10 * 24 * time.Hour)
			if _, _, ok := r.client().answers.get("used"); !ok {
				t.Fatal("miss")
			}
			r.advance(5 * 24 * time.Hour)
			get(t, r, "a", `1`)
			if has(r, kept(r, "unused")) || !has(r, kept(r, "used")) {
				t.Fatal("not the age of the last use")
			}
		},
		"one clean each hour": func(t *testing.T, r *rig) {
			get(t, r, "a", `1`)
			old(t, r, "stale", 1, 30*24*time.Hour)
			r.advance(59 * time.Minute)
			get(t, r, "b", `1`)
			if !has(r, "stale") {
				t.Fatal("a second client cleaned")
			}
			r.advance(2 * time.Minute)
			get(t, r, "c", `1`)
			if has(r, "stale") {
				t.Fatal("no clean after an hour")
			}
		},
		"a body that is too large": func(t *testing.T, r *rig) {
			noise := make([]byte, 3<<20)
			_, _ = rand.NewChaCha8([32]byte{}).Read(noise)
			body, _ := json.Marshal(noise)
			get(t, r, "a", string(body))
			if has(r, kept(r, "a")) {
				t.Fatal("kept")
			}
		},
		"no cache folder": func(t *testing.T, r *rig) {
			t.Chdir(t.TempDir())
			r.env.CacheDir = ""
			get(t, r, "a", `1`)
			get(t, r, "a", `1`)
			entries, err := os.ReadDir(".")
			if err != nil || len(entries) != 0 || r.sent()[1].Header.Get("If-None-Match") != "" {
				t.Fatal(entries, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { run(t, newRig(t)) })
	}
}

func TestSendGoesFirst(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		var stdin string
		gates := provider.NewGates(provider.GatesOptions{})
		c := NewClient(provider.Env{
			Gates: gates, CacheDir: dir, Now: time.Now, Log: slog.New(slog.DiscardHandler),
			Runner: run(func(_ context.Context, args []string, in []byte) ([]byte, []byte, error) {
				mu.Lock()
				defer mu.Unlock()
				order = append(order, args[3])
				if in != nil {
					stdin = string(in)
					if strings.Contains(strings.Join(args, " "), "secret title") || !slices.Equal(args[len(args)-2:], []string{"--input", "-"}) {
						t.Error(args)
					}
				}
				return []byte("HTTP/2.0 200 OK\n\r\n{}"), nil, nil
			}),
		})
		var leave []func()
		for range limits.Concurrent {
			done, err := c.gate.Enter(provider.WithUser(t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			leave = append(leave, done)
		}
		for range 2 {
			go func() {
				if err := c.Get(t.Context(), "x", &doc{}); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		go func() {
			if err := c.Send(t.Context(), "PATCH", "x", map[string]string{"title": "secret title"}, nil); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		leave[0]()
		synctest.Wait()
		if !slices.Equal(order, []string{"PATCH"}) || stdin != `{"title":"secret title"}` {
			t.Fatal(order, stdin)
		}
		leave[1]()
		leave[2]()
		synctest.Wait()
		if !slices.Equal(order, []string{"PATCH", "GET", "GET"}) {
			t.Fatal(order)
		}
	})
}

func TestTail(t *testing.T) {
	const path = "repos/o/r/actions/jobs/1/logs"
	// logs plays the API and the storage. It records the range and the flags of each GET.
	type logs struct {
		head, get  providertest.Answer
		oldGH      bool
		want       string
		wantRange  string
		kind       error
		wantCalls  int
		wantNoFlag bool
	}
	size := func(n int) providertest.Answer { return reply(200, "", "", "Content-Length", strconv.Itoa(n)) }
	for name, tt := range map[string]logs{
		"a large log":         {head: size(20), get: reply(206, "part\nlast 1\n", ""), want: "last 1\n", wantRange: "bytes=10-", wantCalls: 2},
		"a small log":         {head: size(8), get: reply(200, "one\ntwo\n", ""), want: "one\ntwo\n", wantCalls: 2},
		"no size":             {head: reply(200, "", ""), get: reply(200, "one\ntwo\nthree\n", ""), want: "three\n", wantCalls: 2},
		"a HEAD that fails":   {head: reply(500, "", ""), get: reply(200, "ok", ""), want: "ok", wantCalls: 2},
		"a 200 for a range":   {head: size(14), get: reply(200, "one\ntwo\nthree\n", ""), want: "three\n", wantRange: "bytes=4-", wantCalls: 2},
		"a cut in a rune":     {head: size(12), get: reply(206, "\xa9 rest\n\xff!\n", ""), want: "\uFFFD!\n", wantRange: "bytes=2-", wantCalls: 2},
		"404":                 {head: reply(404, "", ""), get: reply(404, "{}", ""), kind: provider.ErrNotFound, wantCalls: 2},
		"410":                 {head: reply(410, "", ""), get: reply(410, "{}", ""), kind: provider.ErrNotFound, wantCalls: 2},
		"a block at the HEAD": {head: reply(429, "", ""), kind: provider.ErrRateLimited, wantCalls: 1},
		"an old gh":           {head: size(2), get: reply(200, "ok", ""), oldGH: true, want: "ok", wantCalls: 3, wantNoFlag: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.answers.On("HEAD", path, tt.head)
			r.answers.On("GET", path, tt.get)
			gh := r.env.Runner
			calls, flag := 0, false
			r.env.Runner = run(func(ctx context.Context, args []string, stdin []byte) ([]byte, []byte, error) {
				calls++
				flag = slices.Contains(args, "--allow-escape-sequences")
				if tt.oldGH && flag {
					return nil, []byte("unknown flag: --allow-escape-sequences\n\nMakes an authenticated HTTP request"), providertest.ExitError(1)
				}
				return gh.Run(ctx, "gh", args, stdin)
			})
			got, err := r.client().Tail(t.Context(), path, 10)
			if !errors.Is(err, tt.kind) || got != tt.want || calls != tt.wantCalls {
				t.Fatalf("%q %v %d", got, err, calls)
			}
			if sent := r.sent(); len(sent) > 1 {
				if h := sent[len(sent)-1].Header.Get("Range"); h != tt.wantRange || flag == tt.wantNoFlag {
					t.Fatal(h, flag)
				}
			}
			if _, err := os.Stat(filepath.Join(r.env.CacheDir, "github-etags")); err == nil {
				t.Fatal("a tail is kept")
			}
		})
	}

	// gh prints the headers and no body, then it exits with 1.
	r := newRig(t)
	r.env.Runner = run(func(context.Context, []string, []byte) ([]byte, []byte, error) {
		return []byte("HTTP/1.1 200 OK\n\r\n"), []byte("the response contains terminal escape sequences"), providertest.ExitError(1)
	})
	if _, err := r.client().Tail(t.Context(), path, 10); !errors.Is(err, provider.ErrVendor) {
		t.Fatal("a cut answer:", err)
	}
}

func TestIdentity(t *testing.T) {
	r := newRig(t)
	r.answers.On("GET", "user", reply(200, `{"id":42,"login":"ada","name":""}`, `"u"`))
	c := r.client()
	for range 2 {
		got, err := c.Identity(t.Context())
		if err != nil || got.Person != (wire.PersonRef{ID: "42", Name: "ada", Login: "ada"}) {
			t.Fatal(got, err)
		}
	}
	if tag := r.sent()[1].Header.Get("If-None-Match"); tag != "" {
		t.Fatal(tag)
	}
}

func TestNoTokenCommand(t *testing.T) {
	r := newRig(t)
	var commands []string
	r.env.Runner = run(func(_ context.Context, args []string, _ []byte) ([]byte, []byte, error) {
		commands = append(commands, args[0])
		return []byte("HTTP/2.0 200 OK\n\r\n{}"), nil, nil
	})
	c, ctx := r.client(), t.Context()
	_ = c.Get(ctx, "x", &doc{})
	_ = c.Send(ctx, "DELETE", "x", nil, nil)
	_ = c.graphQL(ctx, "q", nil, &doc{})
	_, _ = c.Tail(ctx, "x", 10)
	_, _ = c.Identity(ctx)
	_, _ = c.cli(ctx, "search", "prs")
	if len(commands) != 7 || slices.Contains(commands, "auth") {
		t.Fatal(commands)
	}
}

// TestLive reads a public repository with the gh login of this machine.
func TestLive(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("set OVERSIRE_LIVE=1")
	}
	c := NewClient(provider.Env{
		Runner: proc.Local{}, Gates: provider.NewGates(provider.GatesOptions{}), CacheDir: t.TempDir(), Now: time.Now,
		Log: slog.New(slog.DiscardHandler),
	})
	var runs struct {
		Runs []struct{ ID int64 } `json:"workflow_runs"`
	}
	var jobs struct {
		Jobs []struct {
			ID         int64
			Conclusion string
		}
	}
	if err := c.Get(t.Context(), "repos/cli/cli/actions/runs?status=completed&per_page=1", &runs); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), "repos/cli/cli/actions/runs/"+strconv.FormatInt(runs.Runs[0].ID, 10)+"/jobs", &jobs); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs.Jobs {
		if j.Conclusion != "success" {
			continue
		}
		path := "repos/cli/cli/actions/jobs/" + strconv.FormatInt(j.ID, 10) + "/logs"
		// The first size needs a range. The second one reads the full log, with its color codes.
		for _, n := range []int{600, 4 << 20} {
			text, err := c.Tail(t.Context(), path, n)
			if err != nil || text == "" || len(text) > n {
				t.Fatal(n, len(text), err)
			}
			t.Log(n, len(text), strings.Count(text, "\x1b"))
		}
		return
	}
	t.Skip("the newest run has no job with success")
}
