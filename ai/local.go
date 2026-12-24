package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/settings"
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
	Page() wire.AgentAccountsPage
}

// noTools gives the arguments that turn the tools of a CLI off. Only a CLI in this table can run a job.
// A CLI that fails the live test (live_test.go) leaves the table.
func noTools(harness string) (args []string, ok bool) {
	switch agentwire.Harness(harness) {
	case agentwire.Claude:
		return []string{"--tools", "", "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands"}, true
	case agentwire.Pi:
		return []string{"--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-context-files"}, true
	}
	return nil, false
}

func notPermitted(harness string) string {
	return harness + " cannot run with its tools off. Choose claude or pi, or set an API key."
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
	case agentwire.Pi:
		prefixes = append(prefixes, "PI_")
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

// pause tells why the jobs of the harness wait now, or "". The windows are those of the own login of this machine.
func (g *planGuard) pause(harness, machine string, above int, now time.Time) string {
	g.mu.Lock()
	at, refused := g.refused[harness]
	g.mu.Unlock()
	if refused && now.Sub(at) < refusedWait {
		return "The CLI refused the last call on a plan limit."
	}
	if g.limits == nil {
		return ""
	}
	var full *wire.AgentLimitWindow
	for _, a := range g.limits.Page().Accounts {
		own := slices.ContainsFunc(a.Origins, func(o wire.AgentAccountOrigin) bool {
			return o.Kind == wire.OriginLogin && o.Home == wire.OriginHomeUser && o.Machine == machine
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
	if full == nil {
		return ""
	}
	return fmt.Sprintf("The %s plan window is at %d%%. Jobs pause above %d%%.", agentaccount.WindowName(*full), int(full.UsedPercent), above)
}

// localEngine runs one turn of the agent CLI of the user, with its own login. Each failure means that the CLI
// cannot run the task, so the next engine can take it.
type localEngine struct {
	start Starter
	cfg   settings.EngineSettings
	guard *planGuard
	now   func() time.Time
}

func (e localEngine) run(ctx context.Context, p Prompt) (reply, error) {
	h := e.cfg.CLIHarness
	args, ok := noTools(h)
	if !ok {
		return reply{}, UnavailableError{notPermitted(h)}
	}
	dir, err := os.MkdirTemp("", "oversire-ai-")
	if err != nil {
		return reply{}, UnavailableError{err.Error()}
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	s, err := e.start.Start(ctx, agentwire.StartRequest{Harness: agentwire.Harness(h), WorkingDir: dir, Env: childEnv(h, os.Environ()),
		Model: e.cfg.CLIModel, Effort: e.cfg.CLIEffort, Instructions: p.System + noToolsRule,
		Permissions: agentwire.PermissionPolicy{Mode: agentwire.PermissionAsk}, ExtraArgs: args})
	if err != nil {
		return reply{}, e.failed(ctx, "", h+" did not start: "+err.Error())
	}
	defer s.Close(context.WithoutCancel(ctx))
	return e.turn(ctx, s, p.User)
}

// turn sends the prompt and reads the events to the end of the turn.
func (e localEngine) turn(ctx context.Context, s agentwire.Session, prompt string) (reply, error) {
	h := e.cfg.CLIHarness
	if err := s.Prompt(ctx, agentwire.Prompt{Text: prompt, Kind: "job"}); err != nil {
		return reply{}, e.failed(ctx, "", h+": "+err.Error())
	}
	var out strings.Builder
	var last agentwire.Event // the last error of the stream
	for {
		var ev agentwire.Event
		open := true
		select {
		case <-ctx.Done():
			return reply{}, e.failed(ctx, "", ctx.Err().Error())
		case ev, open = <-s.Events():
		}
		if !open {
			return reply{}, e.failed(ctx, "", h+" stopped before the end of the turn.")
		}
		switch ev.Type {
		case agentwire.EventAssistant:
			if !ev.Delta {
				out.Reset()
			}
			out.WriteString(ev.Text)
		case agentwire.EventPermission:
			if ev.Permission != nil {
				// A refused answer changes nothing: the CLI has no tools.
				_ = s.AnswerPermission(ctx, ev.Permission.ID, agentwire.Decision{Message: "OverSire jobs run with no tools."})
			}
		case agentwire.EventLimits:
			if ev.Limits != nil && ev.Limits.Rejected {
				e.guard.refuse(h, e.now())
			}
		case agentwire.EventError:
			last = ev
		case agentwire.EventResult:
			r := ev.Result
			if r == nil {
				continue
			}
			if r.IsError {
				why := r.Text
				if why == "" {
					why = r.Subtype
				}
				reason := r.EndReason
				if reason == "" {
					reason = last.EndReason
				}
				return reply{}, e.failed(ctx, reason, h+": "+wire.ClipWithEllipsis(why, 200))
			}
			text := strings.TrimSpace(r.Text)
			if text == "" {
				text = strings.TrimSpace(out.String())
			}
			if text == "" {
				return reply{}, e.failed(ctx, "", h+" gave an empty reply.")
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
			return reply{text: text, model: model, usage: usage}, nil
		case agentwire.EventExit:
			why := ev.Error
			if why == "" {
				why = last.Error
			}
			if why == "" {
				why = "the process stopped"
			}
			return reply{}, e.failed(ctx, last.EndReason, h+": "+wire.ClipWithEllipsis(why, 200))
		}
	}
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
