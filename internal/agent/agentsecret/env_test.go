package agentsecret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
)

func launch(refs map[string]agent.AgentSecretRef) Launch {
	return Launch{Order: "o1", Agent: "claude", Env: map[string]string{"PLAIN": "1"}, Secrets: refs}
}

func runner(me, base string) *fakeGroup {
	g := groupOf(me, "mini")
	g.base, g.token = base, "group-token"
	return g
}

type failRemote struct{ err error }

func (f failRemote) Do(context.Context, string, string, string, any, any) error {
	return fmt.Errorf("%w: %w", fleet.ErrDown, f.err)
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

func TestFillChecksTheKeysFirst(t *testing.T) {
	_, err := NewEnv(runner("mba", ""), nil, failRemote{errors.New("no call")}).Fill(context.Background(), Launch{Agent: "claude", Env: map[string]string{"OVERSIRE_SESSION": "x"}})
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
