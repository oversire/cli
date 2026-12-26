package orders_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
)

const secretValue = "sk-ant-\"q\"\nVALUE"

// roster is mba in a group with the home mini at base.
type roster struct{ base string }

func (r roster) Snapshot() (fleet.Group, bool) { return fleet.Group{ID: "g", Home: "mini"}, true }
func (r roster) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: "mba"} }
func (r roster) HomeEndpoint() (string, string, bool) {
	return r.base, "group-token", false
}

// secretFill is the adapter of cmd/oversire on the secret env filler.
type secretFill struct{ env *agentsecret.Env }

func (a secretFill) Fill(ctx context.Context, order string, r session.LaunchRequest) (session.LaunchRequest, error) {
	env, err := a.env.Fill(ctx, agentsecret.Launch{Order: order, Account: r.DefinedAccount, Agent: r.AgentName(), Env: r.Env, Secrets: r.EnvSecrets})
	if err != nil {
		return r, err
	}
	r.Env, r.EnvSecrets = env, nil
	return r, nil
}

// fillWith gives a filler on mba that calls home.
func fillWith(home fleet.Remote) secretFill {
	return secretFill{agentsecret.NewEnv(roster{"http://mini"}, nil, home)}
}

// fakeHome is home: it answers POST /v1/agent-secrets/resolve with answer, or gives err.
type fakeHome struct {
	answer agent.AgentSecretValues
	err    error
	got    *agent.AgentSecretResolve
}

func (f fakeHome) Do(_ context.Context, method, url, token string, in, out any) error {
	q, ok := in.(agent.AgentSecretResolve)
	if !ok || method != "POST" || url != "http://mini/v1/agent-secrets/resolve" || token != "group-token" || q.Machine != "mba" {
		return &fleet.RemoteError{Code: 400}
	}
	if f.got != nil {
		*f.got = q
	}
	if f.err != nil {
		return f.err
	}
	data, err := json.Marshal(f.answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func secretOrder(id string) orders.WorkOrder {
	o := order(id, "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.Env = map[string]string{"PLAIN": "1"}
	p.EnvSecrets = map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": {Agent: "claude", Scope: "shared"}}
	o.Payload = p
	return o
}

// paneRuntimes records each order and gives a pane key, so that the book keeps the session.
type paneRuntimes struct{ fakeRuntimes }

func (f *paneRuntimes) Do(ctx context.Context, o orders.WorkOrder) (*session.WorkOrderResult, error) {
	out, err := f.fakeRuntimes.Do(ctx, o)
	out.PaneKey = out.Session.ID
	return out, err
}

func envRig(env orders.Env) (*orders.Runner, *paneRuntimes, *session.Book) {
	rts := &paneRuntimes{}
	book := session.NewBook("mba", "", nil, func() time.Time { return now })
	r := orders.NewRunner(rts, fakeAllow{agent: "claude"}, &memJournal{res: map[string]orders.Result{}, sent: map[string]bool{}}, func() time.Time { return now })
	if env != nil {
		r.WithEnv(env)
	}
	return r.WithKeys(book), rts, book
}

func TestLaunchResolvesTheSecretsFirst(t *testing.T) {
	r, rts, book := envRig(fillWith(fakeHome{answer: agent.AgentSecretValues{Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": secretValue}}}))
	res, _ := r.Run(context.Background(), secretOrder("wo-1"), trusted())
	if res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	got := rts.calls[0].Payload.(session.LaunchRequest)
	if got.Env["ANTHROPIC_AUTH_TOKEN"] != secretValue || got.Env["PLAIN"] != "1" || got.EnvSecrets != nil {
		t.Fatalf("launch = %+v", got)
	}
	s, ok := book.Get("s-1")
	if !ok || strings.Join(s.EnvKeys, ",") != "ANTHROPIC_AUTH_TOKEN,PLAIN" {
		t.Fatalf("book = %+v %v", s, ok)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "VALUE") {
		t.Fatalf("the result holds the value: %s", b)
	}
}

func TestLaunchSecretErrors(t *testing.T) {
	refused := func(code int, text string) fleet.Remote {
		return fakeHome{err: &fleet.RemoteError{Code: code, Text: text}}
	}
	down := func(cause error) fleet.Remote { return fakeHome{err: fmt.Errorf("%w: %w", fleet.ErrDown, cause)} }
	cases := []struct {
		name string
		env  orders.Env
		want string
	}{
		{"offline", fillWith(down(errors.New("connection refused"))), "mini (home) is offline. claude needs the secret ANTHROPIC_AUTH_TOKEN."},
		{"no route", fillWith(down(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)})),
			"mba cannot reach mini (home). A secret needs a route to home."},
		{"no value", fillWith(refused(http.StatusNotFound, "mini has no value for ANTHROPIC_AUTH_TOKEN of claude. Type it again in Settings › Agents.")),
			"mini has no value for ANTHROPIC_AUTH_TOKEN of claude. Type it again in Settings › Agents."},
		{"runs on", fillWith(refused(http.StatusForbidden, "claude cannot run on build-box. Its Runs on list is mbp, mba.")),
			"claude cannot run on build-box. Its Runs on list is mbp, mba."},
		{"no filler", nil, "This daemon has no route to the agent secrets."},
	}
	for _, c := range cases {
		r, rts, _ := envRig(c.env)
		res, _ := r.Run(context.Background(), secretOrder("wo-"+c.name), trusted())
		if res.State != orders.ResultFailed || res.Result.Error != c.want {
			t.Errorf("%s: result = %+v", c.name, res.Result)
		}
		if rts.count() != 0 {
			t.Errorf("%s: the runtime launched", c.name)
		}
	}
}

func TestDirectRefusesABadEnvKey(t *testing.T) {
	g := newRig(t)
	o := order("wo-1", "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.Env = map[string]string{"OVERSIRE_SESSION": "x"}
	o.Payload = p
	if code, body := g.post(t, "/v1/orders", o); code != http.StatusBadRequest || !strings.Contains(string(body), "OVERSIRE_SESSION") {
		t.Fatalf("post = %d %s", code, body)
	}
}

func TestDirectLogsNoSecretValue(t *testing.T) {
	g := newRig(t)
	g.runner.WithEnv(fillWith(fakeHome{answer: agent.AgentSecretValues{Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": secretValue}}}))
	var buf lockedBuf
	g.d.Log = slog.New(slog.NewTextHandler(&buf, nil))
	o := secretOrder("wo-1")
	p := o.Payload.(session.LaunchRequest)
	p.Env["PLAIN"] = "plain-VALUE"
	o.Payload = p
	if code, body := g.post(t, "/v1/orders", o); code != http.StatusAccepted {
		t.Fatalf("post = %d %s", code, body)
	}
	g.d.Wait()
	if _, st := g.state(t, "wo-1"); st.State != orders.StateDone {
		t.Fatalf("state = %+v", st)
	}
	slog.New(slog.NewTextHandler(&buf, nil)).Info("launch", "req", g.rts.calls[0].Payload)
	if strings.Contains(buf.String(), "VALUE") || !strings.Contains(buf.String(), "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("log = %s", buf.String())
	}
}

// echoEnv fills nothing and keeps the request.
type echoEnv struct{}

func (echoEnv) Fill(_ context.Context, _ string, r session.LaunchRequest) (session.LaunchRequest, error) {
	return r, r.CheckEnv()
}

func accountOrder(id string) orders.WorkOrder {
	o := order(id, "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.DefinedAccount = "claude:zai"
	o.Payload = p
	return o
}

func TestStartWithAccountFillsEnv(t *testing.T) {
	var got agent.AgentSecretResolve
	home := fakeHome{got: &got, answer: agent.AgentSecretValues{Env: map[string]string{"ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic", "ANTHROPIC_AUTH_TOKEN": secretValue}}}
	r, rts, book := envRig(fillWith(home))
	res, _ := r.Run(context.Background(), accountOrder("wo-1"), trusted())
	if res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	if got.Account != "claude:zai" || len(got.Refs) != 0 || got.Machine != "mba" {
		t.Fatalf("resolve body = %+v", got)
	}
	launch := rts.calls[0].Payload.(session.LaunchRequest)
	if launch.Env["ANTHROPIC_AUTH_TOKEN"] != secretValue || launch.Env["ANTHROPIC_BASE_URL"] == "" || launch.DefinedAccount != "claude:zai" {
		t.Fatalf("launch = %+v", launch)
	}
	if s, ok := book.Get("s-1"); !ok || s.DefinedAccount != "claude:zai" {
		t.Fatalf("book = %+v %v", s, ok)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "VALUE") {
		t.Fatalf("the result holds the value: %s", b)
	}
}

func TestStartKeepsDefinedAccount(t *testing.T) {
	r, _, book := envRig(echoEnv{})
	if res, _ := r.Run(context.Background(), accountOrder("wo-1"), trusted()); res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	if s, ok := book.Get("s-1"); !ok || s.DefinedAccount != "claude:zai" || s.Key != "" {
		t.Fatalf("book = %+v %v", s, ok)
	}
	r, _, book = envRig(echoEnv{})
	o := order("wo-2", "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.Mode = "plan"
	o.Payload = p
	if res, _ := r.Run(context.Background(), o, trusted()); res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	if _, ok := book.Get("s-1"); !ok {
		t.Fatal("a start with a mode makes no book entry")
	}
}

func TestStartAccountWithoutEnvRoute(t *testing.T) {
	r, rts, _ := envRig(nil)
	res, _ := r.Run(context.Background(), accountOrder("wo-1"), trusted())
	if res.State != orders.ResultFailed || res.Result.Error != "This daemon has no route to the account claude:zai." || rts.count() != 0 {
		t.Fatalf("result = %+v", res.Result)
	}
}
