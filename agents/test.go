package agents

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/wire"
)

const (
	testPrompt = "Reply with the word OK."
	testWait   = 90 * time.Second
	// observedWait is how long a test waits for the link to the observed account after the turn.
	observedWait = 3 * time.Second
	testTextMax  = 200
)

// Starter starts and stops a session on a runtime of this machine (*orders.Runner).
type Starter interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r wire.LaunchRequest) (runtime.Started, error)
	Stop(ctx context.Context, rt string, o runtime.Order, s wire.SessionRef) error
}

// Follower follows the sessions of this machine (*sessions.Book).
type Follower interface {
	Get(id string) (wire.DaemonSession, bool)
	Watch() (<-chan string, func())
}

// HomeFinder tells where home is (group.Store). A member reads the agent from home.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
}

var (
	unsafeName  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	placeholder = regexp.MustCompile(`(\$?)\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// WithTests sets what Test needs: the starter, the book that follows the sessions and the finder of home.
// kick asks for a new link of the sessions to their observed accounts. It can be nil, and so can home.
func (c *Catalog) WithTests(run Starter, book Follower, home HomeFinder, kick func()) *Catalog {
	c.starter, c.book, c.home, c.kick = run, book, home, kick
	return c
}

// Test runs one short turn of the agent, with the env of its account, in a new folder on this machine. The session is
// an oversire session with the key test:<name>. It stops at the end. A start that fails or a turn that does not end
// gives a result with Error. An agent that is not there gives ErrNotFound. in.Machine is the machine of this daemon.
func (c *Catalog) Test(ctx context.Context, name string, in wire.AgentTestRequest, run Starter) (wire.AgentTestResult, error) {
	res := wire.AgentTestResult{Agent: name, Machine: in.Machine}
	d, err := c.agentOnHome(ctx, name)
	if err != nil {
		return res, err
	}
	res.Account = d.Account
	harness := d.CLI
	switch {
	case harness == "":
		return res, invalid("The agent %s has no cli. Set the cli to test it.", name)
	case len(d.RunsOn) > 0 && !slices.Contains(d.RunsOn, in.Machine):
		return res, invalid("The agent %s runs on %s, not on %s.", name, strings.Join(d.RunsOn, ", "), in.Machine)
	case c.book == nil:
		return res, errors.New("This daemon cannot follow a session.")
	}
	dir, err := os.MkdirTemp("", "oversire-agent-test-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)

	slug := strings.Trim(unsafeName.ReplaceAllString(name, "-"), "-")
	slug = wire.Clip(cmp.Or(slug, "agent"), 100)
	start := c.clock()
	req := wire.LaunchRequest{Repo: dir, InPlace: true, Name: "test-" + slug, Title: "test · " + name, Key: "test:" + slug,
		Agent: harness, Model: d.Model, Effort: d.Effort, Profile: name, DefinedAccount: d.Account, Prompt: testPrompt}
	if in.Prompt != "" {
		req.Prompt = in.Prompt
	}
	if _, ok := wire.ModeFlags(harness, wire.ModePlan); ok {
		req.Mode = string(wire.ModePlan)
	}
	req.Env, req.EnvSecrets = c.testEnv(d, req)

	done := func(r wire.AgentTestResult, msg string) (wire.AgentTestResult, error) {
		r.MS = int(c.clock().Sub(start).Milliseconds())
		r.Error, r.OK = msg, msg == ""
		return r, nil
	}
	order := func(kind string) runtime.Order {
		return runtime.Order{ID: "agent-test-" + kind + "-" + wire.RandomHex(8), ExpiresAt: c.clock().Add(2 * time.Minute)}
	}
	st, err := run.Launch(ctx, wire.RuntimeOversire, order("start"), req)
	if err != nil {
		return done(res, err.Error())
	}
	if st.Reused {
		return done(res, "A test of the agent "+name+" runs now. Try again when it ends.")
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = run.Stop(stop, wire.RuntimeOversire, order("stop"), st.Session)
	}()
	id := cmp.Or(st.PaneKey, st.Session.ID)
	s, msg := c.followTurn(ctx, id)
	if msg != "" {
		return done(res, msg)
	}
	res.Model, res.Text = cmp.Or(s.Model, d.Model), wire.Clip(strings.TrimSpace(s.LastMessage), testTextMax)
	res.Observed = c.observed(ctx, id)
	return done(res, "")
}

// followTurn waits until the session ends its first turn. msg is the reason when it does not.
func (c *Catalog) followTurn(ctx context.Context, id string) (s wire.DaemonSession, msg string) {
	changes, cancel := c.book.Watch()
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(c.testWait)
	defer timeout.Stop()
	for {
		s, _ = c.book.Get(id)
		switch {
		case s.State == wire.PhaseFailed:
			return s, "The session failed. " + wire.Clip(strings.TrimSpace(s.LastMessage), testTextMax)
		case s.State == wire.PhaseLimited:
			if s.Limit != nil && s.Limit.ResetsAt != nil {
				return s, "Usage limit; resets at " + s.Limit.ResetsAt.Format(time.RFC3339)
			}
			return s, "Usage limit; reset time unknown"
		case s.State == wire.PhaseWaiting && (s.Reason == wire.ReasonPermission || s.Reason == wire.ReasonQuestion):
			return s, "The agent waits for an answer, so the test cannot finish."
		case (s.State == wire.PhaseDone || s.State == wire.PhaseWaiting && s.Reason == wire.ReasonTurnEnd) && s.LastMessage != "":
			return s, ""
		}
		select {
		case <-ctx.Done():
			return s, "The test was cancelled."
		case <-timeout.C:
			return s, fmt.Sprintf("The agent did not end a turn in %d s.", int(c.testWait.Seconds()))
		case <-changes:
		case <-tick.C:
		}
	}
}

// observed gives the observed account that the session links to. It can be empty: the link comes a little later.
func (c *Catalog) observed(ctx context.Context, id string) string {
	if c.kick == nil {
		s, _ := c.book.Get(id)
		return s.Account
	}
	c.kick()
	until := time.Now().Add(observedWait)
	for {
		if s, _ := c.book.Get(id); s.Account != "" || !time.Now().Before(until) {
			return s.Account
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// testEnv gives the env of the agent for the test: the plain rows with the placeholders filled, and the refs of the secrets.
func (c *Catalog) testEnv(d wire.AgentDef, req wire.LaunchRequest) (map[string]string, map[string]wire.AgentSecretRef) {
	values := map[string]string{"name": req.Name, "KEY": req.Key, "key": strings.ToLower(req.Key), "title": req.Title}
	var env map[string]string
	var secrets map[string]wire.AgentSecretRef
	for _, v := range d.Env {
		switch {
		case v.Secret:
			if secrets == nil {
				secrets = map[string]wire.AgentSecretRef{}
			}
			secrets[v.Key] = wire.AgentSecretRef{Agent: d.Name, Scope: wire.AgentSecretShared}
		case v.Value != nil:
			if env == nil {
				env = map[string]string{}
			}
			env[v.Key] = placeholder.ReplaceAllStringFunc(*v.Value, func(m string) string {
				p := placeholder.FindStringSubmatch(m)
				if val, ok := values[p[2]]; ok && p[1] == "" {
					return val
				}
				return m
			})
		}
	}
	return env, secrets
}

// agentOnHome reads the agent from the store on this daemon when it is home, else from home.
func (c *Catalog) agentOnHome(ctx context.Context, name string) (wire.AgentDef, error) {
	base, token, self := "", "", true
	if c.home != nil {
		base, token, self = c.home.MirrorHome()
	}
	if self {
		d, ok, err := c.read(name)
		if err == nil && !ok {
			err = refusal{ErrNotFound, fmt.Sprintf("No agent %s.", name)}
		}
		return d, err
	}
	if base == "" || token == "" {
		return wire.AgentDef{}, errors.New("This daemon cannot reach home to read the agent.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/agents/"+url.PathEscape(name), nil)
	if err != nil {
		return wire.AgentDef{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return wire.AgentDef{}, errors.New("This daemon cannot reach home to read the agent.")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var v wire.AgentView
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return wire.AgentDef{}, refusal{ErrNotFound, fmt.Sprintf("No agent %s.", name)}
	case resp.StatusCode != http.StatusOK:
		return wire.AgentDef{}, fmt.Errorf("Home refused to give the agent %s: %d.", name, resp.StatusCode)
	case json.Unmarshal(data, &v) != nil:
		return wire.AgentDef{}, errors.New("Home gave an answer that is not valid.")
	}
	return v.Def, nil
}
