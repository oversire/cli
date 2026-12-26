package ai

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/wire"
)

const (
	cliTimeout  = 90 * time.Second
	refusedWait = 15 * time.Minute
	noToolsRule = "\n\nAnswer in text only. You have no tools."
)

// Starter starts the agent CLI of a short job and tells which CLIs the machine has (*agentwire.Runtime).
type Starter interface {
	Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error)
	Detect(ctx context.Context, h agentwire.Harness) (agentwire.Detection, error)
	InvalidateDetect(h agentwire.Harness)
}

// Limits gives the plan windows of the agent accounts (*agentaccount.Ledger).
type Limits interface {
	Page() agent.AgentAccountsPage
}

// noTools gives the arguments that turn the tools of a CLI off. Only a CLI in this table can run a job.
// A CLI is in the table only after a pass of the live test (live_test.go). pi has no pass yet.
func noTools(harness string) (args []string, ok bool) {
	switch agentwire.Harness(harness) {
	case agentwire.Claude:
		return []string{"--tools", "", "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands"}, true
	}
	return nil, false
}

func notPermitted(harness string) string {
	return harness + " cannot run with its tools off. Choose claude, or set an API key."
}

// CLI is one agent CLI of the machine. Jobs tells if it can do a short job.
type CLI struct {
	Harness   string `json:"harness"`
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Supported bool   `json:"supported"`
	Ready     bool   `json:"ready"`
	Login     string `json:"login,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Jobs      bool   `json:"jobs"`
}

// CLIs gives the agent CLIs that agent-wire knows. refresh reads the login of each one again.
func (c *Client) CLIs(ctx context.Context, refresh bool) []CLI {
	var harnesses []agentwire.Harness
	for _, h := range agentwire.Harnesses() {
		if h != agentwire.Fake && h != agentwire.Native {
			harnesses = append(harnesses, h)
		}
	}
	list := make([]CLI, len(harnesses))
	var wg sync.WaitGroup
	for i, h := range harnesses {
		wg.Go(func() { list[i] = c.cli(ctx, h, refresh) })
	}
	wg.Wait()
	return list
}

func (c *Client) cli(ctx context.Context, h agentwire.Harness, refresh bool) CLI {
	if refresh {
		c.o.Start.InvalidateDetect(h)
	}
	out := CLI{Harness: string(h), Name: agentaccount.Title(string(h))}
	_, out.Jobs = noTools(out.Harness)
	d, err := c.o.Start.Detect(ctx, h)
	if err != nil {
		out.Detail = err.Error()
	} else {
		out.Version, out.Supported, out.Ready, out.Login, out.Detail = d.Version, d.Supported, d.Ready, string(d.Auth), d.Detail
	}
	if !out.Jobs {
		out.Detail = notPermitted(out.Harness)
	}
	return out
}

// childEnv empties each variable that a job does not need. agent-wire gives the child the environment of the
// daemon, and a request can only add or replace a variable.
func childEnv(harness string, environ []string) map[string]string {
	keep := []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH", "LANG", "TMPDIR", "TERM", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"}
	proxies := []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY"}
	prefixes := []string{"LC_"}
	switch agentwire.Harness(harness) {
	case agentwire.Claude:
		prefixes = append(prefixes, "ANTHROPIC_", "CLAUDE_")
	}
	env := map[string]string{}
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		kept := slices.Contains(keep, name) || slices.Contains(proxies, strings.ToUpper(name)) ||
			slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) })
		if name != "" && !kept {
			env[name] = ""
		}
	}
	env["OVERSIRE_SESSION"] = wire.AIJobSession
	return env
}

// planGuard pauses the jobs of an agent CLI on a plan limit of its login.
type planGuard struct {
	limits Limits

	mu      sync.Mutex
	refused map[string]time.Time // by harness
}

// refuse keeps that the CLI refused a call on a limit.
func (g *planGuard) refuse(harness string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refused == nil {
		g.refused = map[string]time.Time{}
	}
	g.refused[harness] = now
}

// pause tells why the jobs of the harness wait now, or "".
func (g *planGuard) pause(harness, machine string, above int, now time.Time) string {
	g.mu.Lock()
	at, refused := g.refused[harness]
	g.mu.Unlock()
	if refused && now.Sub(at) < refusedWait {
		return "The CLI refused the last call on a plan limit."
	}
	full := g.fullWindow(harness, machine, above, now)
	if full == nil {
		return ""
	}
	return fmt.Sprintf("The %s plan window is at %d%%. Jobs pause above %d%%.", agentaccount.WindowName(*full), int(full.UsedPercent), above)
}

// fullWindow gives the most used window at or above the limit, or nil. The windows are those of the own login of
// this machine.
func (g *planGuard) fullWindow(harness, machine string, above int, now time.Time) *agent.AgentLimitWindow {
	if g.limits == nil {
		return nil
	}
	var full *agent.AgentLimitWindow
	for _, a := range g.limits.Page().Accounts {
		own := slices.ContainsFunc(a.Origins, func(o agent.AgentAccountOrigin) bool {
			return o.Kind == agent.OriginLogin && o.Home == agent.OriginHomeUser && o.Machine == machine
		})
		if a.Harness != harness || !own || a.Limits == nil {
			continue
		}
		for _, w := range a.Limits.Windows {
			if w.UsedPercent >= float64(above) && (w.ResetsAt == nil || w.ResetsAt.After(now)) && (full == nil || w.UsedPercent > full.UsedPercent) {
				full = &w
			}
		}
	}
	return full
}

// localEngine runs one turn of the agent CLI of the user, with its own login. Each failure means that the CLI
// cannot run the task, so the next engine can take it.
type localEngine struct {
	start Starter
	cfg   settings.EngineSettings
	guard *planGuard
	now   func() time.Time
}

func (e localEngine) Run(ctx context.Context, p Prompt) (Reply, error) {
	h := e.cfg.CLIHarness
	args, ok := noTools(h)
	if !ok {
		return Reply{}, UnavailableError{notPermitted(h)}
	}
	dir, err := os.MkdirTemp("", "oversire-ai-")
	if err != nil {
		return Reply{}, UnavailableError{err.Error()}
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	s, err := e.start.Start(ctx, agentwire.StartRequest{Harness: agentwire.Harness(h), WorkingDir: dir, Env: childEnv(h, os.Environ()),
		Model: e.cfg.CLIModel, Effort: e.cfg.CLIEffort, Instructions: p.System + noToolsRule,
		Permissions: agentwire.PermissionPolicy{Mode: agentwire.PermissionAsk}, ExtraArgs: args})
	if err != nil {
		return Reply{}, e.failed(ctx, "", h+" did not start: "+err.Error())
	}
	defer s.Close(context.WithoutCancel(ctx))
	return e.turn(ctx, s, p.User)
}

// turn sends the prompt and reads the events to the end of the turn.
func (e localEngine) turn(ctx context.Context, s agentwire.Session, prompt string) (Reply, error) {
	h := e.cfg.CLIHarness
	if err := s.Prompt(ctx, agentwire.Prompt{Text: prompt, Kind: "job"}); err != nil {
		return Reply{}, e.failed(ctx, "", h+": "+err.Error())
	}
	read := turnRead{engine: e, session: s}
	for {
		var ev agentwire.Event
		open := true
		select {
		case <-ctx.Done():
			return Reply{}, e.failed(ctx, "", ctx.Err().Error())
		case ev, open = <-s.Events():
		}
		if !open {
			return Reply{}, e.failed(ctx, "", h+" stopped before the end of the turn.")
		}
		if r, done, err := read.take(ctx, ev); done {
			return r, err
		}
	}
}

// turnRead holds what the events of one turn gave before its end.
type turnRead struct {
	engine  localEngine
	session agentwire.Session
	out     strings.Builder
	last    agentwire.Event // the last error of the stream
}

// take reads one event. done tells that the turn has its end.
func (t *turnRead) take(ctx context.Context, ev agentwire.Event) (r Reply, done bool, err error) {
	switch ev.Type {
	case agentwire.EventAssistant:
		if !ev.Delta {
			t.out.Reset()
		}
		t.out.WriteString(ev.Text)
	case agentwire.EventPermission:
		if ev.Permission != nil {
			// A refused answer changes nothing: the CLI has no tools.
			_ = t.session.AnswerPermission(ctx, ev.Permission.ID, agentwire.Decision{Message: "OverSire jobs run with no tools."})
		}
	case agentwire.EventLimits:
		if ev.Limits != nil && ev.Limits.Rejected {
			t.engine.guard.refuse(t.engine.cfg.CLIHarness, t.engine.now())
		}
	case agentwire.EventError:
		t.last = ev
	case agentwire.EventResult:
		if ev.Result != nil {
			r, err = t.result(ctx, ev.Result)
			return r, true, err
		}
	case agentwire.EventExit:
		why := cmp.Or(ev.Error, t.last.Error, "the process stopped")
		return Reply{}, true, t.engine.failed(ctx, t.last.EndReason, t.engine.cfg.CLIHarness+": "+app.ClipWithEllipsis(why, 200))
	}
	return Reply{}, false, nil
}

// result gives the reply of the result event.
func (t *turnRead) result(ctx context.Context, r *agentwire.Result) (Reply, error) {
	e, h := t.engine, t.engine.cfg.CLIHarness
	if r.IsError {
		why := cmp.Or(r.Text, r.Subtype)
		return Reply{}, e.failed(ctx, cmp.Or(r.EndReason, t.last.EndReason), h+": "+app.ClipWithEllipsis(why, 200))
	}
	text := cmp.Or(strings.TrimSpace(r.Text), strings.TrimSpace(t.out.String()))
	if text == "" {
		return Reply{}, e.failed(ctx, "", h+" gave an empty reply.")
	}
	u := r.Usage
	usage := wire.AIUsage{Input: u.Input + u.CacheRead + u.CacheCreation, Output: u.Output}
	if u.CacheRead > 0 {
		usage.Cached = &u.CacheRead
	}
	if u.CostUSD > 0 {
		usage.CostUSD = &u.CostUSD
	}
	model := e.cfg.CLIModel
	if len(r.Models) > 0 {
		model = r.Models[0].Model
	}
	return Reply{Text: text, Model: model, Usage: usage}, nil
}

// failed gives the error of a CLI that cannot run the task. reason is the end reason of agent-wire.
func (e localEngine) failed(ctx context.Context, reason, text string) error {
	h := e.cfg.CLIHarness
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return UnavailableError{fmt.Sprintf("%s did not reply in %d s.", h, int(cliTimeout.Seconds()))}
	case reason == "auth":
		return UnavailableError{h + " is not logged in. Run " + h + " once in a terminal."}
	case reason == "limit":
		e.guard.refuse(h, e.now())
		return UnavailableError{h + " refused the call on a plan limit."}
	}
	return UnavailableError{text}
}
