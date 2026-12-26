package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

const dataUsage = `usage:
  oversire data status [--json]
  oversire data refresh [--project KEY] [--repo org/name] [--wait SECONDS] [--json]
The home daemon reads the services when it is ready. status shows the reader, the
missing parts and each account. refresh reads again now: each project and repo, or only the named ones. Run refresh
on the home machine. --wait is 0 to 60 seconds (default 30).
Exit codes: 0 ok, 1 nobody reads or a read failed, 2 usage, 3 no daemon.`

const dataHelp = `  oversire data status [--json]                        show who reads the vendor data, what is missing and each account
  oversire data refresh [--project KEY] [--repo org/name] [--wait SECONDS] [--json]
                                                       let the daemon read again now (home machine)
`

func (c *cli) data(ctx context.Context, args []string) error {
	usage := &exitError{2, errors.New(dataUsage)}
	if len(args) == 0 || args[0] != "status" && args[0] != "refresh" {
		return usage
	}
	fs := flag.NewFlagSet("data "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	var project, repo *string
	var wait *int
	if args[0] == "refresh" {
		project, repo = fs.String("project", "", "a project key"), fs.String("repo", "", "org/name")
		wait = fs.Int("wait", 30, "seconds")
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 || wait != nil && (*wait < 0 || *wait > 60) {
		return usage
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if args[0] == "status" {
		return c.dataStatus(ctx, d, *asJSON)
	}
	req := vendors.VendorRefresh{Wait: *wait}
	if *project != "" {
		// The daemon finds the project of the key in its plan.
		req.Projects = []session.ProjectRef{{Key: *project}}
	}
	if *repo != "" {
		req.Repos = []string{*repo}
	}
	return c.dataRefresh(ctx, d, req, *asJSON)
}

func (c *cli) dataStatus(ctx context.Context, d daemonClient, asJSON bool) error {
	var s wire.VendorDataState
	if err := d.call(ctx, http.MethodGet, "/v1/vendor-data", nil, &s); err != nil {
		return dataError(err)
	}
	if asJSON {
		if err := json.NewEncoder(c.out).Encode(s); err != nil {
			return err
		}
	} else {
		c.printDataStatus(s)
	}
	if s.Reader == "none" {
		return &exitError{1, errSilent}
	}
	return nil
}

func (c *cli) dataRefresh(ctx context.Context, d daemonClient, req vendors.VendorRefresh, asJSON bool) error {
	d.http = &http.Client{Timeout: time.Duration(req.Wait+30) * time.Second}
	var a vendors.VendorRefreshAnswer
	if err := d.call(ctx, http.MethodPost, "/v1/vendor-data/refresh", req, &a); err != nil {
		return dataError(err)
	}
	if asJSON {
		if err := json.NewEncoder(c.out).Encode(a); err != nil {
			return err
		}
	} else {
		for _, f := range a.Failed {
			fmt.Fprintf(c.out, "✗ %s: %s\n", f.Place, f.Error)
		}
		if a.Done {
			fmt.Fprintln(c.out, "The reads ended.")
		} else {
			fmt.Fprintln(c.out, "The reads did not end in the wait time. The daemon goes on.")
		}
	}
	if len(a.Failed) > 0 {
		return &exitError{1, errSilent}
	}
	return nil
}

// dataError makes a daemon that does not answer exit 3.
func dataError(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == 0 {
		return &exitError{3, err}
	}
	return err
}

func (c *cli) printDataStatus(s wire.VendorDataState) {
	ready := "not ready"
	if s.Ready {
		ready = "ready"
	}
	fmt.Fprintf(c.out, "Reader: %s (the daemon is %s)\n", s.Reader, ready)
	for _, m := range s.Missing {
		fmt.Fprintln(c.out, "Missing: "+m)
	}
	if len(s.Accounts) == 0 {
		return
	}
	at := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.Local().Format(time.DateTime)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tLAST READ\tBLOCKED UNTIL\tERROR")
	for _, a := range s.Accounts {
		fmt.Fprintf(tw, "%s:%s\t%s\t%s\t%s\n", a.Account.Provider, a.Account.ID, at(a.PolledAt), at(a.BlockedUntil),
			strings.ReplaceAll(a.Error, "\n", " "))
	}
	_ = tw.Flush()
}
