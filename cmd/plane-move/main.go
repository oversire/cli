// Command plane-move is the one-time tool that moves the tickets of Plane into OverSire. It only reads from Plane.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/oversire/cli/internal/core/config"
)

const (
	planeHost = "https://api.plane.so"
	usage     = `usage:
  plane-move pull --project P --dir D [--per-minute 20] [--changed [--skip-open]] [--events FILE] [--workspace ocral]
  plane-move pull --probe --project P --dir D
  plane-move copy --to HOME [--oversire PATH]
  plane-move check --project P[,P…] --dir D --data HOME
  plane-move load --project P[,P…] --dir D --data HOME [--user NAME] [--real]
  plane-move compare --project P[,P…] --dir D --data HOME [--json]
  plane-move refs --data HOME
  plane-move changes --project P --since T --data HOME
HOME is the folder of a daemon home. The Plane token of pull comes from PLANE_API_TOKEN.`
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv("PLANE_API_TOKEN"), os.Stdin, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "plane-move:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, token string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "copy":
		flags := flag.NewFlagSet("plane-move copy", flag.ContinueOnError)
		to := flags.String("to", "", "the folder of the new daemon home")
		oversire := flags.String("oversire", "", "the binary of the daemon of the copy (default: oversire on PATH)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() > 0 || *to == "" {
			return errors.New(usage)
		}
		return (&Copy{To: *to, Oversire: *oversire, Lookup: exec.LookPath, Out: out}).Run(ctx)
	case "check", "load":
		return load(ctx, args[0], args[1:], in, out)
	case "compare":
		return compare(ctx, args[1:], out)
	case "refs":
		flags := flag.NewFlagSet("plane-move refs", flag.ContinueOnError)
		data := flags.String("data", "", "the folder of the daemon home")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() > 0 || *data == "" {
			return errors.New(usage)
		}
		return (&Refs{Home: *data, Out: out}).Run(ctx)
	case "changes":
		return changes(ctx, args[1:], out)
	case "pull":
	default:
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("plane-move pull", flag.ContinueOnError)
	project := flags.String("project", "", "the identifier of the project, for example FRITZ")
	dir := flags.String("dir", "", "the folder of the copy")
	perMinute := flags.Int("per-minute", 20, "the most API calls in one minute")
	changed := flags.Bool("changed", false, "read the changes since the pull before")
	skipOpen := flags.Bool("skip-open", false, "with --changed: do not read an open item that shows no change")
	events := flags.String("events", "", "the core.db of the daemon, for --changed (default: in its data folder)")
	probe := flags.Bool("probe", false, "ask Plane which counts and archive routes it has")
	workspace := flags.String("workspace", "ocral", "the Plane workspace")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0 || *project == "" || *dir == "":
		return errors.New(usage)
	case !idRE.MatchString(*project):
		return fmt.Errorf("%q is not a project identifier", *project)
	case *perMinute < 1 || *perMinute > 60:
		return errors.New("--per-minute is from 1 to 60")
	case token == "":
		return errors.New("set PLANE_API_TOKEN")
	}
	pull := newPull(*project, *dir, newClient(planeHost, *workspace, token, *perMinute, wallClock{}), out)
	if *probe {
		return pull.Probe(ctx)
	}
	pull.changed, pull.skipOpen, pull.events = *changed, *skipOpen, *events
	if pull.events == "" {
		data, err := config.DataDir()
		if err != nil {
			return err
		}
		pull.events = filepath.Join(data, "core.db")
	}
	return pull.Run(ctx)
}

// load runs load, and check with the same flags.
func load(ctx context.Context, command string, args []string, in io.Reader, out io.Writer) error {
	l := &Load{In: in, Out: out}
	if f, ok := in.(*os.File); ok {
		l.Terminal = term.IsTerminal(int(f.Fd()))
	}
	flags := flag.NewFlagSet("plane-move "+command, flag.ContinueOnError)
	projectsVar(flags, &l.Projects)
	flags.StringVar(&l.Dir, "dir", "", "the folder of the pulls")
	flags.StringVar(&l.Home, "data", "", "the folder of the daemon home")
	flags.StringVar(&l.User, "user", "", "the member that is the user of the store (default: the one person)")
	flags.BoolVar(&l.Real, "real", false, "load into the data of the installed daemon")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || len(l.Projects) == 0 || l.Dir == "" || l.Home == "" {
		return errors.New(usage)
	}
	if command == "check" {
		return l.Check(ctx)
	}
	report, err := l.Run(ctx)
	if err != nil {
		return err
	}
	return report.print(out)
}

func changes(ctx context.Context, args []string, out io.Writer) error {
	c := &Changes{Out: out}
	flags := flag.NewFlagSet("plane-move changes", flag.ContinueOnError)
	flags.StringVar(&c.Project, "project", "", "the identifier of the project")
	flags.Func("since", "the time of the cut over, for example 2026-01-02T15:04:05Z or 2026-01-02", func(v string) error {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t, err = time.ParseInLocation(time.DateOnly, v, time.Local)
		}
		c.Since = t
		return err
	})
	flags.StringVar(&c.Home, "data", "", "the folder of the daemon home")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || !idRE.MatchString(c.Project) || c.Since.IsZero() || c.Home == "" {
		return errors.New(usage)
	}
	return c.Run(ctx)
}

// projectsVar is the --project flag of load and compare.
func projectsVar(flags *flag.FlagSet, into *[]string) {
	flags.Func("project", "the identifiers of the projects, for example FRITZ", func(v string) error {
		for name := range strings.SplitSeq(v, ",") {
			if !idRE.MatchString(name) {
				return fmt.Errorf("%q is not a project identifier", name)
			}
			*into = append(*into, name)
		}
		return nil
	})
}

func compare(ctx context.Context, args []string, out io.Writer) error {
	c := &Compare{}
	flags := flag.NewFlagSet("plane-move compare", flag.ContinueOnError)
	projectsVar(flags, &c.Projects)
	flags.StringVar(&c.Dir, "dir", "", "the folder of the pulls")
	flags.StringVar(&c.Home, "data", "", "the folder of the daemon home")
	asJSON := flags.Bool("json", false, "give the report as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || len(c.Projects) == 0 || c.Dir == "" || c.Home == "" {
		return errors.New(usage)
	}
	c.Show = func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "oversire", args...)
		// The installed daemon needs no override. An override gives oversire a data folder in the config folder.
		if dir, err := config.Dir(); err != nil || !sameFolder(c.Home, dir) {
			cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+c.Home)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		data, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return data, nil
	}
	report, err := c.Run(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		err = json.NewEncoder(out).Encode(report)
	} else {
		err = report.print(out)
	}
	if n := report.Differences(); err == nil && n > 0 {
		err = fmt.Errorf("%d differences", n)
	}
	return err
}
