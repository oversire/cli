package agentsecret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
)

func launch(refs map[string]agent.AgentSecretRef) Launch {
	return Launch{Order: "o1", Agent: "claude", Env: map[string]string{"PLAIN": "1"}, Secrets: refs}
}

// httpRemote sends a call as the peer adapter does.
type httpRemote struct{ client *http.Client }

var direct = httpRemote{http.DefaultClient}

func (h httpRemote) Do(ctx context.Context, method, url, token string, in, out any) error {
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", fleet.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var b struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &b)
		return &fleet.RemoteError{Code: resp.StatusCode, Text: b.Error}
	}
	return json.Unmarshal(data, out)
}

// remoteHome serves a real Home behind a server that gives the credential of caller.
func remoteHome(t *testing.T, caller server.Caller) (*homeFixture, *httptest.Server) {
	t.Helper()
	f := newHome(t, groupOf("mini", "mini"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer group-token" {
			http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
			return
		}
		f.handler(caller).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func runner(me, base string) *fakeGroup {
	g := groupOf(me, "mini")
	g.base, g.token = base, "group-token"
	return g
}

func TestFillOnARunnerCallsHome(t *testing.T) {
	f, srv := remoteHome(t, mbaD)
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", tricky)
	env, err := NewEnv(runner("mba", srv.URL), nil, direct).Fill(context.Background(), launch(claudeRef))
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != tricky || env["PLAIN"] != "1" {
		t.Fatalf("filled = %+v", env)
	}
	if len(f.events.rows) != 1 || f.events.rows[0].Kind != "secret.resolved" {
		t.Fatalf("events = %+v", f.events.rows)
	}
}

func TestFillOnHomeResolvesInProcess(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "codex", "ANTHROPIC_AUTH_TOKEN", token)
	in := launch(map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": {Agent: "codex", Scope: "shared"}})
	env, err := NewEnv(f.home.group.(*fakeGroup), f.home, nil).Fill(context.Background(), in)
	if err != nil || env["ANTHROPIC_AUTH_TOKEN"] != token {
		t.Fatalf("filled = %+v, %v", env, err)
	}
	if _, ok := in.Env["ANTHROPIC_AUTH_TOKEN"]; ok {
		t.Fatal("Fill changed the env map of the caller")
	}
}

type failRemote struct{ err error }

func (f failRemote) Do(context.Context, string, string, string, any, any) error {
	return fmt.Errorf("%w: %w", fleet.ErrDown, f.err)
}

func TestFillErrors(t *testing.T) {
	_, srv := remoteHome(t, mbaD)
	_, boxSrv := remoteHome(t, boxD)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	cases := []struct {
		name string
		env  *Env
		want string
	}{
		{"offline", NewEnv(runner("mba", closed.URL), nil, direct),
			"mini (home) is offline. claude needs the secret ANTHROPIC_AUTH_TOKEN."},
		{"no route", NewEnv(runner("mba", srv.URL), nil, failRemote{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}}),
			"mba cannot reach mini (home). A secret needs a route to home."},
		{"no endpoint", NewEnv(runner("mba", ""), nil, direct),
			"mba cannot reach mini (home). A secret needs a route to home."},
		{"no value", NewEnv(runner("mba", srv.URL), nil, direct),
			"mini has no value for ANTHROPIC_AUTH_TOKEN of claude. Type it again in Settings › Agents."},
		{"runs on", NewEnv(runner("build-box", boxSrv.URL), nil, direct),
			"claude cannot run on build-box. Its Runs on list is mbp, mba."},
	}
	for _, c := range cases {
		_, err := c.env.Fill(context.Background(), launch(claudeRef))
		var e *Error
		if !errors.As(err, &e) || e.Text != c.want {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestFillChecksTheKeysFirst(t *testing.T) {
	_, err := NewEnv(runner("mba", ""), nil, direct).Fill(context.Background(), Launch{Agent: "claude", Env: map[string]string{"OVERSIRE_SESSION": "x"}})
	if err == nil || !strings.Contains(err.Error(), "OVERSIRE_SESSION") {
		t.Fatalf("err = %v", err)
	}
}

func accountLaunch() Launch {
	return Launch{Order: "o1", Agent: "claude", Account: "claude:zai", Env: map[string]string{"PLAIN": "1"}}
}

func wantZaiEnv(t *testing.T, env map[string]string) {
	t.Helper()
	want := map[string]string{"PLAIN": "1", "ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic", "ANTHROPIC_MODEL": "glm-5.3", "ANTHROPIC_AUTH_TOKEN": zaiKey}
	if !maps.Equal(env, want) {
		t.Fatalf("env keys = %v", slices.Sorted(maps.Keys(env)))
	}
}

func TestFillAccountOnHome(t *testing.T) {
	f := newHome(t, groupOf("mba", "mba"))
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	in := accountLaunch()
	env, err := NewEnv(f.home.group.(*fakeGroup), f.home, nil).Fill(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	wantZaiEnv(t, env)
	if _, ok := in.Env["ANTHROPIC_AUTH_TOKEN"]; ok {
		t.Fatal("Fill changed the env map of the caller")
	}
}

type spyTransport struct {
	bodies []string
}

func (d *spyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	d.bodies = append(d.bodies, string(b))
	r.Body = io.NopCloser(bytes.NewReader(b))
	return http.DefaultTransport.RoundTrip(r)
}

func TestFillAccountRemote(t *testing.T) {
	f, srv := remoteHome(t, mbaD)
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	spy := &spyTransport{}
	env, err := NewEnv(runner("mba", srv.URL), nil, httpRemote{&http.Client{Transport: spy}}).Fill(context.Background(), accountLaunch())
	if err != nil {
		t.Fatal(err)
	}
	wantZaiEnv(t, env)
	if len(spy.bodies) != 1 || !strings.Contains(spy.bodies[0], `"account":"claude:zai"`) || strings.Contains(spy.bodies[0], zaiKey) {
		t.Fatalf("bodies = %v", spy.bodies)
	}
}

func TestFillAccountMachineRefused(t *testing.T) {
	_, srv := remoteHome(t, boxD)
	_, err := NewEnv(runner("build-box", srv.URL), nil, direct).Fill(context.Background(), accountLaunch())
	var e *Error
	if !errors.As(err, &e) || e.Status != 403 || e.Text != "claude:zai cannot run on build-box. Its machines are mbp, mba." {
		t.Fatalf("err = %v", err)
	}
}

func TestFillAccountNoValue(t *testing.T) {
	_, srv := remoteHome(t, mbaD)
	_, err := NewEnv(runner("mba", srv.URL), nil, direct).Fill(context.Background(), accountLaunch())
	var e *Error
	want := "mini has no value for ANTHROPIC_AUTH_TOKEN of claude:zai. Set it with: oversire agent secret set ANTHROPIC_AUTH_TOKEN --account claude:zai"
	if !errors.As(err, &e) || e.Status != 404 || e.Text != want {
		t.Fatalf("err = %v", err)
	}
}

func TestFillAccountWinsOverAgentKey(t *testing.T) {
	f := newHome(t, groupOf("mba", "mba"))
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	var buf bytes.Buffer
	env := NewEnv(f.home.group.(*fakeGroup), f.home, nil)
	env.Log = slog.New(slog.NewTextHandler(&buf, nil))
	in := accountLaunch()
	in.Env["ANTHROPIC_MODEL"] = "agent-model"
	got, err := env.Fill(context.Background(), in)
	if err != nil || got["ANTHROPIC_MODEL"] != "glm-5.3" || got["PLAIN"] != "1" {
		t.Fatalf("env = %v, err = %v", got, err)
	}
	if !strings.Contains(buf.String(), "ANTHROPIC_MODEL") || strings.Contains(buf.String(), "agent-model") || strings.Contains(buf.String(), zaiKey) {
		t.Fatalf("log = %s", buf.String())
	}
}

func TestFillNoAccountUnchanged(t *testing.T) {
	in := Launch{Agent: "claude", Env: map[string]string{"A": "1"}}
	env, err := NewEnv(runner("mba", ""), nil, failRemote{errors.New("no call")}).Fill(context.Background(), in)
	if err != nil || !maps.Equal(env, in.Env) {
		t.Fatalf("env = %v, err = %v", env, err)
	}
}
