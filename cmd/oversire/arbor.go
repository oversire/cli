package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	arborhub "github.com/oversire/arbor/hub"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const arborUsage = `usage:
  oversire arbor [status] [--json]
  oversire arbor on|off [--json]
  oversire arbor sync [--json]`

// arborHelp is the part of the main usage text for arbor.
const arborHelp = `  oversire arbor status                                show the Arbor hub of this machine: state, owner, version, addresses and folders
  oversire arbor on|off                                turn on or off the Arbor hub of the daemon (a daemon setting)
  oversire arbor sync                                  start the Arbor hub now when none runs, and add the review folders
`

// arbor runs `oversire arbor [status|on|off|sync]`.
func (c *cli) arbor(ctx context.Context, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return c.arborStatus(ctx, args)
	}
	switch args[0] {
	case "status":
		return c.arborStatus(ctx, args[1:])
	case "on":
		return c.arborSet(ctx, true, args[1:])
	case "off":
		return c.arborSet(ctx, false, args[1:])
	case "sync":
		return c.arborSync(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown arbor command %q\n%s", args[0], arborUsage)}
}

// arborErr gives exit 3 when no daemon answers or an old daemon has no Arbor route.
func arborErr(err error) error {
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
		if de.Plain {
			return &exitError{3, errors.New("The daemon has no Arbor. Update it: oversire update")}
		}
		return &exitError{3, err}
	}
	return err
}

func (c *cli) arborStatus(ctx context.Context, args []string) error {
	f := newAppFlags("arbor status")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(arborUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s wire.ArborState
	if err := d.call(ctx, http.MethodGet, "/v1/arbor", nil, &s); err != nil {
		return arborErr(err)
	}
	return c.printArbor(f, s)
}

func (c *cli) arborSet(ctx context.Context, on bool, args []string) error {
	word := "off"
	if on {
		word = "on"
	}
	f := newAppFlags("arbor " + word)
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(arborUsage, err)
	}
	if f.agent() != "" {
		return &exitError{1, errors.New(msgAgentAutoOpen)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s wire.ArborState
	body := wire.ArborSettings{Enabled: on, Via: "cli"}
	if err := d.call(ctx, http.MethodPut, "/v1/arbor/settings", body, &s); err != nil {
		return arborErr(err)
	}
	if *f.json {
		return c.printJSON(s)
	}
	fmt.Fprintf(c.out, "Arbor: %s.\n", onOff(on))
	return nil
}

func (c *cli) arborSync(ctx context.Context, args []string) error {
	f := newAppFlags("arbor sync")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(arborUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s wire.ArborState
	if err := d.call(ctx, http.MethodPost, "/v1/arbor/sync", nil, &s); err != nil {
		return arborErr(err)
	}
	return c.printArbor(f, s)
}

func (c *cli) printArbor(f *appFlags, s wire.ArborState) error {
	if *f.json {
		return c.printJSON(s)
	}
	fmt.Fprintf(c.out, "state:     %s\n", s.State)
	if s.Owner != "" {
		fmt.Fprintf(c.out, "owner:     %s\n", s.Owner)
	}
	if s.Version != "" {
		fmt.Fprintf(c.out, "version:   %s\n", s.Version)
	}
	if s.Loopback != "" {
		fmt.Fprintf(c.out, "loopback:  %s\n", s.Loopback)
	}
	if s.Tailnet != "" {
		fmt.Fprintf(c.out, "tailnet:   %s\n", s.Tailnet)
	}
	if s.Error != "" {
		fmt.Fprintf(c.out, "error:     %s\n", s.Error)
	}
	if s.State == wire.ArborOld {
		fmt.Fprintf(c.out, "Run arbor server restart to use Arbor %s or newer.\n", s.MinVersion)
	}
	if s.State == wire.ArborUnsupported {
		fmt.Fprintln(c.out, "Arbor does not run on Windows.")
	}
	if len(s.Folders) > 0 {
		fmt.Fprintln(c.out, "folders:")
		for _, p := range s.Folders {
			fmt.Fprintf(c.out, "  %s\n", p)
		}
	}
	return nil
}

// arborWorker is the hidden `oversire arbor worker` command. The Arbor hub starts it as a child process for each
// workspace. It makes no config folder and starts fast.
func arborWorker(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return arborhub.RunWorker(ctx, args, arborhub.WorkerOptions{Stdin: os.Stdin})
}

func init() {
	addFamily(family{name: "arbor", order: 376, usage: arborHelp, run: (*cli).arbor, local: true})
}
