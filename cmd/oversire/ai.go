package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"text/tabwriter"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/wire"
)

const aiUsage = `usage:
  oversire ai status [--json]
  oversire ai clis [--refresh] [--json]
  oversire ai test [--engine api-key|local-cli] [--json]
  oversire ai key set
  oversire ai key rm
status shows the AI engine of the home daemon: which engine is on, why one waits, and the use of today.
clis lists the agent CLIs of the home machine. Only a CLI that runs with its tools off can do a short job.
test sends a short call to an engine. A pass turns the engine on and tells the daemon to trust the address of the AI service.
key set reads the API key from stdin, never from the command line. A terminal gets a prompt with no echo. key rm deletes it. Both act on this machine.
Only a person runs test, key set and key rm. An agent cannot run them.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// ai runs `oversire ai status|clis|test|key`.
func (c *cli) ai(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(aiUsage)}
	}
	switch args[0] {
	case "status", "clis", "test":
		return c.aiAction(ctx, args[0], args[1:])
	case "key":
		return c.aiKey(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown ai command %q\n%s", args[0], aiUsage)}
}

func (c *cli) aiAction(ctx context.Context, word string, args []string) error {
	f := c.newAppFlags("ai " + word)
	call := map[string]any{}
	var refresh *bool
	var engine *string
	show := c.printAIStatus
	switch word {
	case "clis":
		refresh, show = f.fs.Bool("refresh", false, "read the login of each CLI again"), c.printAICLIs
	case "test":
		engine, show = f.fs.String("engine", "", "api-key or local-cli"), nil
	}
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(aiUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(aiUsage, nil)
	}
	if refresh != nil && *refresh {
		call["refresh"] = true
	}
	if engine != nil && *engine != "" {
		call["engine"] = *engine
	}
	return c.runAction(ctx, f, "ai."+word, call, show)
}

// aiKey sets or deletes the API key on the daemon of this machine. The key never goes in the command line, a
// log or the output.
func (c *cli) aiKey(ctx context.Context, args []string) error {
	f := c.newAppFlags("ai key")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(aiUsage, err)
	}
	if len(pos) == 0 || pos[0] != "set" && pos[0] != "rm" {
		return f.usage(aiUsage, nil)
	}
	word := pos[0]
	if len(pos) > 1 {
		return &exitError{2, errors.New("Do not put the key in the command line. Give it on stdin.")}
	}
	if f.agent() != "" {
		return &exitError{1, errors.New("An agent cannot run oversire ai key " + word + ". Ask the user to run it.")}
	}
	var key wire.AIKeySet
	if word == "set" {
		if key.Key, err = c.secretValue("the AI key"); err != nil {
			return err
		}
	}
	c.local = true // the daemon takes the key only from its own machine
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodPut, "/v1/ai/key", key, nil); err != nil {
		if errors.Is(err, ticket.ErrNoDaemon) {
			return &exitError{3, err}
		}
		return err
	}
	text := "The daemon has the AI key."
	if word == "rm" {
		text = "The daemon deleted the AI key."
	}
	if *f.json {
		return json.NewEncoder(c.out).Encode(wire.AppCallResult{Status: wire.AppCallOK, Summary: text})
	}
	fmt.Fprintln(c.out, text)
	return nil
}

func (c *cli) printAIStatus(data json.RawMessage) error {
	var s ai.State
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintf(tw, "Engine\t%s\n", dash(s.Engine))
	for _, e := range s.Engines {
		state := "ready"
		if !e.Ready {
			state = "waits: " + dash(e.Why)
		}
		fmt.Fprintf(tw, "%s\t%s\n", e.Label, state)
	}
	if s.KeyPrint != "" {
		fmt.Fprintf(tw, "Key\t%s\n", s.KeyPrint)
	}
	d := s.Today
	fmt.Fprintf(tw, "Calls today\t%d, %d automatic of %d\nTokens today\t%d in, %d out\n", d.Calls, d.Automatic, d.Limit, d.Input, d.Output)
	return tw.Flush()
}

func (c *cli) printAICLIs(data json.RawMessage) error {
	var rows []ai.CLI
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	yesNo := map[bool]string{true: "yes", false: "no"}
	fmt.Fprintln(tw, "HARNESS\tVERSION\tREADY\tLOGIN\tJOBS\tDETAIL")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Harness, dash(r.Version), yesNo[r.Ready], dash(r.Login), yesNo[r.Jobs], dash(r.Detail))
	}
	return tw.Flush()
}

const aiHelp = `  oversire ai status [--json]                          show the AI engine of the home daemon and its use of today
  oversire ai clis [--refresh] [--json]                list the agent CLIs and which can do a short AI job
  oversire ai test [--engine api-key|local-cli]        test an AI engine and trust the AI address (person only)
  oversire ai key set|rm                               keep or delete the AI API key; set reads stdin (person only)
`

func init() {
	addFamily(family{name: "ai", order: 378, usage: aiHelp, run: (*cli).ai})
}
