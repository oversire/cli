package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

const maxKeyBody = 16 << 10

type aiRoutes struct {
	ai   *ai.Client
	self func() string
}

// AIRoutes gives the route of the AI key. A key is not an action argument: action calls go to other machines.
// self is the machine of this daemon.
func AIRoutes(c *ai.Client, self func() string) []Route {
	r := aiRoutes{c, self}
	return []Route{{Pattern: "PUT /v1/ai/key", Access: HostOnly, Handle: r.putKey}}
}

func (rt aiRoutes) putKey(w http.ResponseWriter, r *http.Request) {
	// An address that comes with a key counts as the word of a person.
	if WhoCalls(r, rt.self()).Type == event.ActorAgent {
		WriteError(w, http.StatusForbidden, "An agent cannot set the AI key. Ask the user to do it.")
		return
	}
	// Not ReadJSON: its error can hold a part of the body, and the access log keeps the error text.
	var k ai.AIKeySet
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxKeyBody))
	if err == nil {
		err = app.Decode(body, &k)
	}
	pair := (k.Format == "") == (k.BaseURL == "") && (k.Format == "" || k.Format == "openai" || k.Format == "anthropic")
	if err != nil || !pair {
		WriteError(w, http.StatusBadRequest, "The AI key is not valid.")
		return
	}
	if err := rt.ai.SetKey(r.Context(), k); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type aiActions struct{ ai *ai.Client }

// AIActions gives the entries of the AI engine in the action table.
func AIActions(c *ai.Client) []Action {
	a := aiActions{c}
	return []Action{
		{ID: "ai.status", Title: "AI status", Kind: ActionRead, Command: "ai status", Run: a.status,
			Help: "Gives the AI engine of the daemon: which engine is on, why one waits, and the use of today."},
		{ID: "ai.clis", Title: "AI CLIs", Kind: ActionRead, Command: "ai clis", Run: a.clis,
			Help: "Lists the agent CLIs of the home machine, and which of them can do a short AI job.",
			Args: []ActionArg{{Name: "refresh", Type: ArgBool, Help: "Read the login of each CLI again."}}},
		{ID: "ai.test", Title: "Test AI", Kind: ActionSettings, Command: "ai test", HumanOnly: true, Run: a.test,
			Help: "Sends a short call to an AI engine. A pass turns the engine on and tells the daemon to trust the address of the AI service.",
			Args: []ActionArg{{Name: "engine", Type: ArgString, Enum: []string{ai.EngineKey, ai.EngineCLI}, Help: "The engine. Default the first one of the settings."}}},
	}
}

func (a aiActions) status(ctx context.Context, _ Call) (Answer, error) {
	s := a.ai.State(ctx)
	text := "AI is off."
	switch {
	case s.Ready:
		text = "AI is on."
	case s.Enabled:
		text = "AI is on, but no engine can run."
	}
	return Answer{Summary: text, Data: s}, nil
}

func (a aiActions) clis(ctx context.Context, call Call) (Answer, error) {
	var args struct {
		Refresh bool `json:"refresh"`
	}
	if err := call.Decode(&args); err != nil {
		return Answer{}, err
	}
	list := a.ai.CLIs(ctx, args.Refresh)
	return Answer{Summary: fmt.Sprintf("%d agent CLIs.", len(list)), Data: list}, nil
}

func (a aiActions) test(ctx context.Context, call Call) (Answer, error) {
	var args struct {
		Engine string `json:"engine"`
	}
	if err := call.Decode(&args); err != nil {
		return Answer{}, err
	}
	// The Test runs to its end when the call ends before it.
	var took time.Duration
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		took, err = a.ai.Test(context.WithoutCancel(ctx), args.Engine)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return Answer{}, ctx.Err()
	}
	if errors.Is(err, ai.ErrNotConfigured) {
		return Answer{}, NotAllowed("%s", err)
	}
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("The Test passed in %d ms.", took.Milliseconds()), Data: map[string]int64{"ms": took.Milliseconds()}}, nil
}
