package adaptertest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/vendors"
)

// HTTP is the upstream of the calls of an adapter, for example *http.Client.
type HTTP interface {
	Do(*http.Request) (*http.Response, error)
}

// Runner runs the command line tool of a vendor. An exit that is not 0 gives an error with ExitCode() int.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Replay plays <dir>/<name>.json. The nth equal call plays <name>.<n>.json when it is there, else the last one.
// With OVERSIRE_RECORD=1 and an upstream it records, with no tokens.
// The format and the names are those of ReplayTransport and ReplayCommandRunner in the app.
type Replay struct {
	dir    string
	http   HTTP
	run    Runner
	record bool

	mu      sync.Mutex
	calls   map[string]int
	missing []string
}

// NewReplay takes nil upstreams to replay only.
func NewReplay(dir string, http HTTP, run Runner) *Replay {
	return &Replay{dir: dir, http: http, run: run, record: os.Getenv("OVERSIRE_RECORD") == "1", calls: map[string]int{}}
}

type httpFixture struct {
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers"`
	Method  string            `json:"method"`
	Status  int               `json:"status"`
	URL     string            `json:"url"`
}

type runFixture struct {
	Command []string `json:"command"`
	Status  int      `json:"status"`
	Stderr  string   `json:"stderr"`
	Stdout  string   `json:"stdout"`
}

// Missing gives the calls with no fixture.
func (r *Replay) Missing() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.missing)
}

func fixtureHash(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// next counts the call and gives its number.
func (r *Replay) next(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[name]++
	return r.calls[name]
}

func (r *Replay) file(name string, n int) string {
	if n > 1 {
		name = fmt.Sprintf("%s.%d", name, n)
	}
	return filepath.Join(r.dir, name+".json")
}

// load reads the fixture of the nth call. what describes a call with no fixture.
func (r *Replay) load(name string, n int, what string, fixture any) error {
	for ; n > 0; n-- {
		data, err := os.ReadFile(r.file(name, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(data, fixture)
	}
	miss := name + " for " + what
	r.mu.Lock()
	r.missing = append(r.missing, miss)
	r.mu.Unlock()
	return vendors.Transport(errors.New("no fixture " + miss))
}

func (r *Replay) save(name string, n int, fixture any) error {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(fixture); err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.file(name, n), out.Bytes(), 0o644)
}

func (r *Replay) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	url := req.URL.String()
	key := body
	if sorted, ok := sortedJSON(body, nil); ok {
		key = sorted
	}
	name := req.Method + "-" + fixtureHash([]byte(req.Method), []byte(url), key)
	n := r.next(name)

	if r.record && r.http != nil {
		resp, err := r.http.Do(req)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		f := httpFixture{Method: req.Method, URL: redact(url), Status: resp.StatusCode, Headers: map[string]string{}, Body: redactText(data)}
		for k, v := range resp.Header {
			// The length is not that of the redacted body.
			if !secretName.MatchString(k) && k != "Set-Cookie" && k != "Content-Length" {
				f.Headers[k] = redact(strings.Join(v, ", "))
			}
		}
		return resp, r.save(name, n, f)
	}

	var f httpFixture
	if err := r.load(name, n, req.Method+" "+url, &f); err != nil {
		return nil, err
	}
	h := http.Header{}
	for k, v := range f.Headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: f.Status, Header: h, Body: io.NopCloser(strings.NewReader(f.Body)), Request: req}, nil
}

func (r *Replay) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	command := append([]string{filepath.Base(exe)}, args...)
	var parts [][]byte
	for _, a := range command {
		parts = append(parts, []byte(a))
	}
	name := "cmd-" + fixtureHash(append(parts, stdin)...)
	n := r.next(name)

	if r.record && r.run != nil {
		stdout, stderr, err := r.run.Run(ctx, exe, args, stdin)
		f := runFixture{Stdout: redactText(stdout), Stderr: redact(string(stderr))}
		if err != nil {
			var exit interface{ ExitCode() int }
			if !errors.As(err, &exit) {
				return stdout, stderr, err
			}
			f.Status = exit.ExitCode()
		}
		for _, a := range command {
			f.Command = append(f.Command, redact(a))
		}
		if err := r.save(name, n, f); err != nil {
			return nil, nil, err
		}
		return stdout, stderr, err
	}

	var f runFixture
	if err := r.load(name, n, strings.Join(command, " "), &f); err != nil {
		return nil, nil, err
	}
	var err error
	if f.Status != 0 {
		err = ExitError(f.Status)
	}
	return []byte(f.Stdout), []byte(f.Stderr), err
}

var (
	secretValue = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]{20,}|(?i:bearer\s+[A-Za-z0-9._~+/=-]+)|plane_api_[A-Za-z0-9]+|sk-[A-Za-z0-9_-]{20,}`)
	secretName  = regexp.MustCompile(`(?i)token|secret|password|api_?key|authorization`)
)

func redact(s string) string { return secretValue.ReplaceAllString(s, "REDACTED") }

// redactText also removes the JSON fields with a secret name.
func redactText(data []byte) string {
	if clean, ok := sortedJSON(data, hide); ok {
		return redact(string(clean))
	}
	return redact(string(data))
}

func hide(v any) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if _, ok := x.(string); ok && secretName.MatchString(k) {
				v[k] = "REDACTED"
			} else {
				hide(x)
			}
		}
	case []any:
		for _, x := range v {
			hide(x)
		}
	}
}

// sortedJSON writes one JSON value with sorted keys. It gives false for other text.
func sortedJSON(data []byte, edit func(any)) ([]byte, bool) {
	if !json.Valid(data) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil, false
	}
	if edit != nil {
		edit(v)
	}
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return nil, false
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), true
}
