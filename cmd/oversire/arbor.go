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
	"slices"
	"strconv"
	"strings"
	"syscall"

	arborhub "github.com/oversire/arbor/hub"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/session"
)

const arborUsage = `usage:
  oversire arbor [status] [--json]
  oversire arbor on|off [--json]
  oversire arbor sync [--json]
  oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--machine M] [--json]`

// arborHelp is the part of the main usage text for arbor.
const arborHelp = `  oversire arbor status                                show the Arbor hub of this machine: state, owner, version, addresses and folders
  oversire arbor on|off                                turn on or off the Arbor hub of the daemon (a daemon setting)
  oversire arbor sync                                  start the Arbor hub now when none runs, and add the review folders
  oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--machine M] [--json]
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
	if errors.Is(err, session.ErrNoDaemon) {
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
	var s arbor.ArborState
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
		return &exitError{1, errors.New("An agent cannot change this setting. Ask the user to run it.")}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s arbor.ArborState
	body := arbor.ArborSettings{Enabled: on, Via: "cli"}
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
	var s arbor.ArborState
	if err := d.call(ctx, http.MethodPost, "/v1/arbor/sync", nil, &s); err != nil {
		return arborErr(err)
	}
	return c.printArbor(f, s)
}

func (c *cli) printArbor(f *appFlags, s arbor.ArborState) error {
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
	if s.State == arbor.ArborOld {
		fmt.Fprintf(c.out, "Run arbor server restart to use Arbor %s or newer.\n", s.MinVersion)
	}
	if s.State == arbor.ArborUnsupported {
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

// arborLink runs `oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--machine M] [--json]`.
func (c *cli) arborLink(ctx context.Context, args []string) error {
	a, err := parseArborLink(args)
	if err != nil {
		return &exitError{2, errors.New(err.Error() + "\n" + arborUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var links review.ReviewLinks
	if err := a.get(ctx, d, "/links", &links); err != nil {
		return err
	}
	if links.Refusal != "" {
		return &exitError{1, errors.New(links.Refusal)}
	}
	if a.repo == "" {
		return c.printArborChanges(a, links)
	}
	return c.printArborFile(ctx, d, a, links)
}

// arborLinkArgs is what `oversire arbor link` asks for. repo is empty with no file.
type arborLinkArgs struct {
	key, item, machine, repo, path string
	line                           int
	old, asJSON                    bool
}

// parseArborLink reads the words of `oversire arbor link`.
func parseArborLink(args []string) (arborLinkArgs, error) {
	var a arborLinkArgs
	fs := flag.NewFlagSet("arbor link", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.item, "item", "", "the sub-item for a file that is in two parts")
	fs.BoolVar(&a.old, "old", false, "the old side of the diff for the line")
	fs.StringVar(&a.machine, "machine", "", "the machine of the group that has the review")
	fs.BoolVar(&a.asJSON, "json", false, "print JSON")
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return a, err
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	if len(pos) < 1 || len(pos) > 2 {
		return a, errors.New("Give a review key, and at most one REPO/PATH[:LINE].")
	}
	var err error
	if a.key, err = session.NormalKey(pos[0]); err != nil {
		return a, err
	}
	if len(pos) == 2 {
		a.repo, a.path, a.line, err = parseArborFileArg(pos[1])
		return a, err
	}
	if a.old {
		return a, errors.New("--old needs a file.")
	}
	return a, nil
}

// get reads one route of the review.
func (a arborLinkArgs) get(ctx context.Context, d daemonClient, more string, out any) error {
	q := url.Values{"kind": {"code"}, "fold": {"1"}}
	if a.machine != "" {
		q.Set("machine", a.machine)
	}
	err := d.call(ctx, http.MethodGet, "/v1/reviews/"+url.PathEscape(a.key)+more+"?"+q.Encode(), nil, out)
	if err == nil {
		return nil
	}
	if errors.Is(err, session.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return arborErr(err)
	}
	return &exitError{1, err}
}

// printArborChanges prints the addresses of the changes of a review, or of one part.
func (c *cli) printArborChanges(a arborLinkArgs, links review.ReviewLinks) error {
	part := strings.ToUpper(a.item)
	if part == a.key && !slices.ContainsFunc(links.Changes, func(l review.ReviewChangesLink) bool { return l.Part == part }) {
		part = "" // not a folded review: the item is the whole review
	}
	var out []review.ArborLink
	for _, l := range links.Changes {
		if l.Part == part {
			out = append(out, review.ArborLink{Title: l.Title, URL: l.URL})
		}
	}
	if len(out) == 0 {
		return &exitError{1, fmt.Errorf("%s has no changes in Arbor.", a.key)}
	}
	if a.asJSON {
		return c.printJSON(out)
	}
	for _, l := range out {
		fmt.Fprintln(c.out, l.URL)
	}
	return nil
}

// printArborFile prints the address of one file, at a line when the diff of the file has lines.
func (c *cli) printArborFile(ctx context.Context, d daemonClient, a arborLinkArgs, links review.ReviewLinks) error {
	part := strings.ToUpper(a.item)
	var matches []review.ReviewFileLink
	for _, f := range links.Files {
		if f.Repo == a.repo && f.Path == a.path && (part == "" || f.Item == part) {
			matches = append(matches, f)
		}
	}
	if len(matches) == 0 {
		return &exitError{1, fmt.Errorf("%s has no Arbor link for %s/%s.", a.key, a.repo, a.path)}
	}
	if len(matches) > 1 {
		return &exitError{1, fmt.Errorf("%s/%s is in more than one part of %s. Give --item SUB.", a.repo, a.path, a.key)}
	}
	// The line mark needs the state of the file.
	var det review.ReviewDetail
	if err := a.get(ctx, d, "", &det); err != nil {
		return err
	}
	link := a.atLine(matches[0], det)
	if a.asJSON {
		return c.printJSON(review.ArborLink{Title: a.path + " on " + det.Summary.Machine, URL: link})
	}
	fmt.Fprintln(c.out, link)
	return nil
}

// atLine adds the line mark to the address of a file. The view of a merged range has no lines.
func (a arborLinkArgs) atLine(match review.ReviewFileLink, det review.ReviewDetail) string {
	link := match.URL
	i := slices.IndexFunc(det.Files, func(f review.ReviewFile) bool { return f.Repo == a.repo && f.Path == a.path && f.Item == match.Item })
	if a.line <= 0 || i < 0 || det.Files[i].Binary || !strings.Contains(link, "/-/diff/") {
		return link
	}
	side := "#L"
	if a.old || det.Files[i].Status == code.FileDeleted {
		side = "#O"
	}
	return link + side + strconv.Itoa(a.line)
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

// arborWorker is the hidden `oversire arbor worker` command. The Arbor hub starts it as a child process for each
// workspace. It makes no config folder and starts fast.
func arborWorker(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return arborhub.RunWorker(ctx, args, arborhub.WorkerOptions{Stdin: os.Stdin})
}
