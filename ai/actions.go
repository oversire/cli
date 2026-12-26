package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxKeyBody = 16 << 10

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

// Routes gives the route of the key. A key is not an action argument: action calls go to other machines.
func (c *Client) Routes() []server.Route {
	return []server.Route{{Pattern: "PUT /v1/ai/key", Access: server.HostOnly, Handle: c.putKey}}
}

func (c *Client) putKey(w http.ResponseWriter, r *http.Request) {
	// An address that comes with a key counts as the word of a person.
	if server.WhoCalls(r, c.o.Machine()).Type == wire.ActorAgent {
		server.WriteError(w, http.StatusForbidden, "An agent cannot set the AI key. Ask the user to do it.")
		return
	}
	// Not server.ReadJSON: its error can hold a part of the body, and the access log keeps the error text.
	var k wire.AIKeySet
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxKeyBody))
	if err == nil {
		err = wire.Decode(body, &k)
	}
	pair := (k.Format == "") == (k.BaseURL == "") && (k.Format == "" || k.Format == "openai" || k.Format == formatAnthropic)
	if err != nil || !pair {
		server.WriteError(w, http.StatusBadRequest, "The AI key is not valid.")
		return
	}
	if err := c.SetKey(r.Context(), k); err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Actions gives the operations of the AI engine for the table of the daemon.
func (c *Client) Actions() []action.Spec {
	return []action.Spec{
		{ID: "ai.status", Title: "AI status", Kind: action.Read, Command: "ai status", Run: c.statusAction,
			Help: "Gives the AI engine of the daemon: which engine is on, why one waits, and the use of today."},
		{ID: "ai.clis", Title: "AI CLIs", Kind: action.Read, Command: "ai clis", Run: c.clisAction,
			Help: "Lists the agent CLIs of the home machine, and which of them can do a short AI job.",
			Args: []action.Arg{{Name: "refresh", Type: action.Bool, Help: "Read the login of each CLI again."}}},
		{ID: "ai.test", Title: "Test AI", Kind: action.Settings, Command: "ai test", HumanOnly: true, Run: c.testAction,
			Help: "Sends a short call to an AI engine. A pass turns the engine on and tells the daemon to trust the address of the AI service.",
			Args: []action.Arg{{Name: "engine", Type: action.String, Enum: []string{engineKey, engineCLI}, Help: "The engine. Default the first one of the settings."}}},
	}
}

func (c *Client) statusAction(ctx context.Context, _ action.Call) (action.Answer, error) {
	s := c.State(ctx)
	text := "AI is off."
	switch {
	case s.Ready:
		text = "AI is on."
	case s.Enabled:
		text = "AI is on, but no engine can run."
	}
	return action.Answer{Summary: text, Data: s}, nil
}

func (c *Client) clisAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var args struct {
		Refresh bool `json:"refresh"`
	}
	if err := call.Decode(&args); err != nil {
		return action.Answer{}, err
	}
	var harnesses []agentwire.Harness
	for _, h := range agentwire.Harnesses() {
		if h != agentwire.Fake && h != agentwire.Native {
			harnesses = append(harnesses, h)
		}
	}
	list := make([]CLI, len(harnesses))
	var wg sync.WaitGroup
	for i, h := range harnesses {
		wg.Go(func() { list[i] = c.cli(ctx, h, args.Refresh) })
	}
	wg.Wait()
	return action.Answer{Summary: fmt.Sprintf("%d agent CLIs.", len(list)), Data: list}, nil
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

func (c *Client) testAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var args struct {
		Engine string `json:"engine"`
	}
	if err := call.Decode(&args); err != nil {
		return action.Answer{}, err
	}
	// The Test runs to its end when the call ends before it.
	var took time.Duration
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		took, err = c.Test(context.WithoutCancel(ctx), args.Engine)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return action.Answer{}, ctx.Err()
	}
	if errors.Is(err, ErrNotConfigured) {
		return action.Answer{}, action.NotAllowed("%s", err)
	}
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("The Test passed in %d ms.", took.Milliseconds()), Data: map[string]int64{"ms": took.Milliseconds()}}, nil
}
