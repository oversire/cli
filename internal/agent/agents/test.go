package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

const (
	testPrompt = "Reply with the word OK."
	testWait   = 90 * time.Second
	// observedWait is how long a test waits for the link to the observed account after the turn.
	observedWait = 3 * time.Second
	testTextMax  = 200
	// statusNotFound is the HTTP status of an agent that home does not have. Only the edges import net/http.
	statusNotFound = 404
)

// Starter runs the test session of an agent on this machine. cmd wires it to the order runner and the session book.
type Starter interface {
	Start(ctx context.Context, t Trial) (Started, error)
	Session(id string) (agent.Session, bool)
	// Watch gives the id of each session that changes. The func ends the watch.
	Watch() (<-chan string, func())
}

// Trial is the test session of an agent.
type Trial struct {
	Dir, Name, Title, Key                      string
	CLI, Model, Effort, Profile, Account, Mode string
	Prompt                                     string
	Env                                        map[string]string
	Secrets                                    map[string]agent.AgentSecretRef
}

// Started is a test session that runs.
type Started struct {
	ID     string
	Reused bool // a test with this key runs now
	Stop   func(context.Context) error
}

// Home tells where home is (*fleet.Roster). A member reads the agent from home.
type Home interface {
	MirrorHome() (base, token string, self bool)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// WithTests sets what Test needs. remote reads the agent from home. kick asks for a new link of the sessions to their
// observed accounts. It can be nil, and so can home.
func (c *Catalog) WithTests(run Starter, home Home, remote fleet.Remote, kick func()) *Catalog {
	c.run, c.home, c.remote, c.kick = run, home, remote, kick
	return c
}

// Test runs one short turn of the agent, with the env of its account, in a new folder on this machine. The session is
// an oversire session with the key test:<name>. It stops at the end. A start that fails or a turn that does not end
// gives a result with Error. An agent that is not there is an app.NotFound refusal. machine is the machine of this
// daemon: a request that names a different one is refused.
func (c *Catalog) Test(ctx context.Context, name string, in agent.AgentTestRequest, machine string) (agent.AgentTestResult, error) {
	if in.Machine != "" && in.Machine != machine {
		return agent.AgentTestResult{}, app.Refuse(app.Invalid, "This daemon is on %s, not on %s. Run the test on that machine.", machine, in.Machine)
	}
	if c.run == nil {
		return agent.AgentTestResult{}, app.Refuse(app.Unavailable, "This daemon cannot start a session.")
	}
	res := agent.AgentTestResult{Agent: name, Machine: machine}
	d, err := c.agentOnHome(ctx, name)
	if err != nil {
		return res, err
	}
	res.Account = d.Account
	harness := d.CLI
	switch {
	case harness == "":
		return res, app.Refuse(app.Invalid, "The agent %s has no cli. Set the cli to test it.", name)
	case len(d.RunsOn) > 0 && !slices.Contains(d.RunsOn, machine):
		return res, app.Refuse(app.Invalid, "The agent %s runs on %s, not on %s.", name, strings.Join(d.RunsOn, ", "), machine)
	}
	dir, err := os.MkdirTemp("", "oversire-agent-test-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)

	start := c.clock()
	done := func(msg string) (agent.AgentTestResult, error) {
		res.MS = int(c.clock().Sub(start).Milliseconds())
		res.Error, res.OK = msg, msg == ""
		return res, nil
	}
	st, err := c.run.Start(ctx, trial(dir, name, in.Prompt, d))
	if err != nil {
		return done(err.Error())
	}
	if st.Reused {
		return done("A test of the agent " + name + " runs now. Try again when it ends.")
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = st.Stop(stop)
	}()
	s, msg := c.followTurn(ctx, st.ID)
	if msg != "" {
		return done(msg)
	}
	res.Model, res.Text = cmp.Or(s.Model, d.Model), app.Clip(strings.TrimSpace(s.LastMessage), testTextMax)
	res.Observed = c.observed(ctx, st.ID)
	return done("")
}

// trial is the test session of the agent d in the folder dir. An empty prompt gets the default.
func trial(dir, name, prompt string, d agent.AgentDef) Trial {
	slug := strings.Trim(unsafeName.ReplaceAllString(name, "-"), "-")
	slug = app.Clip(cmp.Or(slug, "agent"), 100)
	t := Trial{Dir: dir, Name: "test-" + slug, Title: "test · " + name, Key: "test:" + slug,
		CLI: d.CLI, Model: d.Model, Effort: d.Effort, Profile: name, Account: d.Account, Prompt: cmp.Or(prompt, testPrompt)}
	if _, ok := agent.ModeFlags(d.CLI, agent.ModePlan); ok {
		t.Mode = string(agent.ModePlan)
	}
	t.Env, t.Secrets = Env(map[string]string{"name": t.Name, "KEY": t.Key, "key": strings.ToLower(t.Key), "title": t.Title}, d)
	return t
}

// followTurn waits until the session ends its first turn. msg is the reason when it does not.
func (c *Catalog) followTurn(ctx context.Context, id string) (s agent.Session, msg string) {
	changes, cancel := c.run.Watch()
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(c.testWait)
	defer timeout.Stop()
	for {
		s, _ = c.run.Session(id)
		switch {
		case s.Turn == agent.TurnFailed:
			return s, "The session failed. " + app.Clip(strings.TrimSpace(s.LastMessage), testTextMax)
		case s.Turn == agent.TurnLimited && s.ResetsAt != nil:
			return s, "Usage limit; resets at " + s.ResetsAt.Format(time.RFC3339)
		case s.Turn == agent.TurnLimited:
			return s, "Usage limit; reset time unknown"
		case s.Turn == agent.TurnBlocked:
			return s, "The agent waits for an answer, so the test cannot finish."
		case s.Turn == agent.TurnEnded && s.LastMessage != "":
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
		s, _ := c.run.Session(id)
		return s.Account
	}
	c.kick()
	until := time.Now().Add(observedWait)
	for {
		if s, _ := c.run.Session(id); s.Account != "" || !time.Now().Before(until) {
			return s.Account
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// agentOnHome reads the agent from the store on this daemon when it is home, else from home.
func (c *Catalog) agentOnHome(ctx context.Context, name string) (agent.AgentDef, error) {
	base, token, self := "", "", true
	if c.home != nil {
		base, token, self = c.home.MirrorHome()
	}
	if self {
		d, ok, err := c.Def(name)
		if err == nil && !ok {
			err = app.Refuse(app.NotFound, "No agent %s.", name)
		}
		return d, err
	}
	noRoute := errors.New("This daemon cannot reach home to read the agent.") //nolint:staticcheck // a person reads the text
	if base == "" || token == "" {
		return agent.AgentDef{}, noRoute
	}
	var v agent.AgentView
	err := c.remote.Do(ctx, "GET", base+"/v1/agents/"+url.PathEscape(name), token, nil, &v)
	answer, refused := errors.AsType[*fleet.RemoteError](err)
	switch {
	case err == nil:
		return v.Def, nil
	case refused && answer.Code == statusNotFound:
		return agent.AgentDef{}, app.Refuse(app.NotFound, "No agent %s.", name)
	case refused:
		return agent.AgentDef{}, fmt.Errorf("Home refused to give the agent %s: %d.", name, answer.Code) //nolint:staticcheck // a person reads the text
	case errors.Is(err, fleet.ErrDown):
		return agent.AgentDef{}, noRoute
	case errors.Is(err, fleet.ErrBadAnswer):
		return agent.AgentDef{}, errors.New("Home gave an answer that is not valid.") //nolint:staticcheck // a person reads the text
	}
	return agent.AgentDef{}, err
}
