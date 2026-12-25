// Command plane-move is the one-time tool that moves the tickets of Plane into OverSire. It only reads from Plane.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/oversire/cli/config"
)

const (
	planeHost = "https://api.plane.so"
	usage     = `usage:
  plane-move pull --project P --dir D [--per-minute 20] [--changed] [--events FILE] [--workspace ocral]
  plane-move pull --probe --project P --dir D
The Plane token comes from PLANE_API_TOKEN.`
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv("PLANE_API_TOKEN"), os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "plane-move:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, token string, out io.Writer) error {
	if len(args) == 0 || args[0] != "pull" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("plane-move pull", flag.ContinueOnError)
	project := flags.String("project", "", "the identifier of the project, for example FRITZ")
	dir := flags.String("dir", "", "the folder of the copy")
	perMinute := flags.Int("per-minute", 20, "the most API calls in one minute")
	changed := flags.Bool("changed", false, "read the changes since the pull before")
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
	pull.changed, pull.events = *changed, *events
	if pull.events == "" {
		data, err := config.DataDir()
		if err != nil {
			return err
		}
		pull.events = filepath.Join(data, "core.db")
	}
	return pull.Run(ctx)
}
