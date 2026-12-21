package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	arborhub "github.com/oversire/arbor/hub"

	arborlinks "github.com/oversire/cli/arbor"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const arborUsage = `usage:
  oversire arbor [status] [--json]
  oversire arbor on|off [--json]
  oversire arbor sync [--json]
  oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--json]`

// arborHelp is the part of the main usage text for arbor.
const arborHelp = `  oversire arbor status                                show the Arbor hub of this machine: state, owner, version, addresses and folders
  oversire arbor on|off                                turn on or off the Arbor hub of the daemon (a daemon setting)
  oversire arbor sync                                  start the Arbor hub now when none runs, and add the review folders
  oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--json]
                                                       print the Arbor address of the changes of a review, or of one file at a line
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
	case "link":
		return c.arborLink(ctx, args[1:])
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
	f := c.newAppFlags("arbor status")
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
	f := c.newAppFlags("arbor " + word)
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
	f := c.newAppFlags("arbor sync")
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

// arborLink runs `oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--json]`.
func (c *cli) arborLink(ctx context.Context, args []string) error {
	fail := func(msg string) error { return &exitError{2, errors.New(msg + "\n" + arborUsage)} }
	fs := flag.NewFlagSet("arbor link", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	item := fs.String("item", "", "the sub-item for a file that is in two parts")
	old := fs.Bool("old", false, "the old side of the diff for the line")
	asJSON := fs.Bool("json", false, "print JSON")
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return fail(err.Error())
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	if len(pos) < 1 || len(pos) > 2 {
		return fail("Give a review key, and at most one REPO/PATH[:LINE].")
	}
	key, err := ticket.NormalKey(pos[0])
	if err != nil {
		return fail(err.Error())
	}
	var repo, path string
	var line int
	if len(pos) == 2 {
		repo, path, line, err = parseArborFileArg(pos[1])
		if err != nil {
			return fail(err.Error())
		}
	} else if *old {
		return fail("--old needs a file.")
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var det wire.ReviewDetail
	if err := d.call(ctx, http.MethodGet, "/v1/reviews/"+url.PathEscape(key)+"?kind=code&fold=1", nil, &det); err != nil {
		if errors.Is(err, ticket.ErrNoDaemon) {
			return &exitError{3, err}
		}
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
			return arborErr(err)
		}
		return &exitError{1, err}
	}
	local := c.machine()
	machine := det.Summary.Machine
	if machine == "" {
		machine = local
	}
	if det.Summary.Machine != "" && machine != local {
		return &exitError{1, fmt.Errorf("%s is on %s. Run oversire arbor link there.", key, machine)}
	}
	var st wire.ArborState
	if err := d.call(ctx, http.MethodGet, "/v1/arbor", nil, &st); err != nil {
		return arborErr(err)
	}
	base, refusal := arborLinkBase(st, machine)
	if refusal != "" {
		return &exitError{1, errors.New(refusal)}
	}
	if len(pos) == 2 {
		var matches []wire.ReviewFile
		for _, f := range det.Files {
			if f.Repo != repo || f.Path != path {
				continue
			}
			if *item != "" && !strings.EqualFold(f.Item, *item) {
				continue
			}
			matches = append(matches, f)
		}
		if len(matches) == 0 {
			return &exitError{1, fmt.Errorf("%s has no file %s/%s.", key, repo, path)}
		}
		if len(matches) > 1 {
			return &exitError{1, fmt.Errorf("%s/%s is in more than one part of %s. Give --item SUB.", repo, path, key)}
		}
		link, ok := arborlinks.File(base, det.Summary, matches[0], line, *old)
		if !ok {
			return &exitError{1, fmt.Errorf("%s has no Arbor link for %s/%s.", key, repo, path)}
		}
		if *asJSON {
			return c.printJSON(arborlinks.Link{Title: path + " on " + machine, URL: link})
		}
		fmt.Fprintln(c.out, link)
		return nil
	}
	links := arborlinks.Changes(base, det.Summary, strings.ToUpper(*item))
	if len(links) == 0 {
		return &exitError{1, fmt.Errorf("%s has no changes in Arbor.", key)}
	}
	if *asJSON {
		return c.printJSON(links)
	}
	for _, l := range links {
		fmt.Fprintln(c.out, l.URL)
	}
	return nil
}

// parseArborFileArg reads REPO/PATH[:LINE].
func parseArborFileArg(arg string) (repo, path string, line int, err error) {
	rest := arg
	if i := strings.LastIndexByte(rest, ':'); i > 0 {
		num := rest[i+1:]
		if num != "" && strings.IndexFunc(num, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
			n, convErr := strconv.Atoi(num)
			if convErr != nil || n <= 0 {
				return "", "", 0, errors.New("The line must be a positive number.")
			}
			line = n
			rest = rest[:i]
		}
	}
	repo, path, ok := strings.Cut(rest, "/")
	if !ok || repo == "" || path == "" {
		return "", "", 0, errors.New("Give the file as REPO/PATH[:LINE].")
	}
	return repo, path, line, nil
}

// arborLinkBase gives the loopback base of the Arbor hub of this machine, or the reason that there is none.
func arborLinkBase(st wire.ArborState, machine string) (base, refusal string) {
	switch st.State {
	case wire.ArborRunning, wire.ArborStarting:
		if st.Loopback == "" {
			return "", "Arbor does not run on " + machine + "."
		}
		return strings.TrimRight(st.Loopback, "/"), ""
	case wire.ArborOff:
		return "", "Arbor is off on " + machine + "."
	case wire.ArborOld:
		return "", "Arbor on " + machine + " is too old. Run arbor server restart there."
	case wire.ArborUnsupported:
		return "", "Arbor is not supported on " + machine + "."
	default:
		return "", "Arbor does not run on " + machine + "."
	}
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
