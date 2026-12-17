package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"text/tabwriter"

	"github.com/oversire/cli/artifact"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const artifactHelp = `  oversire artifact put <KEY> <dir> [--to T] [--name N] [--json]
                                                       store the folder as a new version of an artifact and publish it
  oversire artifact ls [<KEY> [<name>]] [--project P] [--json]
                                                       list the artifacts of a ticket or a project; a name adds the versions
  oversire artifact open <KEY> <name> [--local]       open the published copy, or the This Mac link, in the browser
  oversire artifact publish <KEY> <name> [--json]     publish the latest version again to its target
`

const artifactUsage = `usage:
  oversire artifact put <KEY> <dir> [--to mac|claude|claude:<name>|trebi] [--name N] [--json]
  oversire artifact ls <KEY> [<name>] [--project P] [--json]
  oversire artifact open <KEY> <name> [--local]
  oversire artifact publish <KEY> <name> [--json]
put stores the folder <dir> of this machine as a new version of the artifact <name> of the ticket <KEY>.
--to picks the target: mac (This Mac), claude, claude:<name> (a defined account of Claude) or trebi. Without --to the
daemon takes the target of the existing copy, the project setting, or This Mac. --name names the artifact; the default
is the name of the folder. The daemon keeps each version. A paired CLI cannot run put: the daemon reads the folder.
ls lists the artifacts of a ticket, or of a project with --project. A name lists the versions and the copies too.
open opens the published copy in the browser; --local opens the stable This Mac link.
Exit codes: 0 published, 4 saved but not published (the reason is on stderr), 2 usage, 3 no daemon.
`

func init() {
	addFamily(family{name: "artifact", order: 375, usage: artifactHelp, run: (*cli).artifact})
}

// artifact runs `oversire artifact <put|ls|open|publish>`.
func (c *cli) artifact(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	switch args[0] {
	case "put":
		return c.artifactPut(ctx, args[1:])
	case "ls":
		return c.artifactLs(ctx, args[1:])
	case "open":
		return c.artifactOpen(ctx, args[1:])
	case "publish":
		return c.artifactPublish(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown artifact command %q\n%s", args[0], artifactUsage)}
}

// artifactErr maps a failed call: exit 3 without a daemon, exit 2 for a refused value, a hint for an old daemon.
func artifactErr(err error) error {
	var e *exitError
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	var de *daemonError
	if errors.As(err, &de) {
		switch {
		case de.Status == http.StatusNotFound && de.Plain:
			return &exitError{1, errors.New("Update the daemon: oversire update")}
		case de.Status == http.StatusBadRequest:
			return &exitError{2, err}
		}
	}
	return err
}

// artifactPut runs `oversire artifact put <KEY> <dir>`. The daemon reads the folder, so a paired client stops here.
func (c *cli) artifactPut(ctx context.Context, args []string) error {
	f := newAppFlags("artifact put")
	to := f.fs.String("to", "", "the target: mac, claude, claude:<name> or trebi")
	name := f.fs.String("name", "", "the name of the artifact; the default is the name of the folder")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	if *to != "" {
		if _, _, err := wire.ParseArtifactTarget(*to); err != nil {
			return f.usage(artifactUsage, err)
		}
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	dir := pos[1]
	if !filepath.IsAbs(dir) {
		wd, err := c.workdir()
		if err != nil {
			return err
		}
		dir = filepath.Join(wd, dir)
	}
	in := wire.ArtifactPut{Key: pos[0], Dir: dir, Name: *name, To: *to, Session: *f.session, Harness: *f.harness, Agent: f.agent()}
	if in.Session == "" {
		// Only Claude names the session of a nested agent in the env. A Codex thread id is not a session of a put.
		if s := c.env("CLAUDE_CODE_SESSION_ID"); s != "" {
			in.Session, in.Harness = s, "claude"
		}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactPut(ctx, in)
	if err != nil {
		return artifactErr(err)
	}
	return c.artifactAnswer(ans, *f.json, "Saved")
}

// artifactAnswer prints the saved or published line on stderr and the next object on stdout.
// Exit 4 when the daemon saved the version but did not publish it.
func (c *cli) artifactAnswer(ans wire.ArtifactAnswer, asJSON bool, verb string) error {
	if asJSON {
		return c.ciJSON(ans)
	}
	fmt.Fprintf(c.stderr(), "%s %s v%d of %s. Target: %s.\n", verb, ans.Artifact.Name, ans.Version, ans.Artifact.Key, artifact.TargetTitle(ans.Artifact.Target))
	if err := json.NewEncoder(c.out).Encode(ans.Next); err != nil {
		return err
	}
	if ans.Next.Next == "refused" {
		if ans.Next.Reason != "" {
			fmt.Fprintf(c.stderr(), "Not published: %s\n", ans.Next.Reason)
		}
		return &exitError{4, errSilent}
	}
	return nil
}

// artifactLs runs `oversire artifact ls [<KEY> [<name>]]`.
func (c *cli) artifactLs(ctx context.Context, args []string) error {
	f := newAppFlags("artifact ls")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 2 || (len(pos) == 2 && *f.project != "") {
		return f.usage(artifactUsage, err)
	}
	if len(pos) == 0 && *f.project == "" {
		return f.usage(artifactUsage, errors.New("give a ticket key or --project"))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if len(pos) == 2 {
		det, err := d.ArtifactDetail(ctx, pos[0], pos[1])
		if err != nil {
			return artifactErr(err)
		}
		if *f.json {
			return c.ciJSON(det)
		}
		c.printArtifactRows([]wire.ArtifactRow{det.Artifact})
		c.printArtifactVersions(det)
		return nil
	}
	item := ""
	if len(pos) == 1 {
		item = pos[0]
	}
	page, err := d.Artifacts(ctx, item, *f.project)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	fmt.Fprintf(c.out, "%d artifacts\n", len(page.Artifacts))
	c.printArtifactRows(page.Artifacts)
	return nil
}

func (c *cli) printArtifactRows(rows []wire.ArtifactRow) {
	if len(rows) == 0 {
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTARGET\tSTATE\tVERSION\tLINK")
	for _, r := range rows {
		link := r.Copy.URL
		if link == "" {
			link = r.Local
		}
		state := string(r.Copy.State)
		if r.Copy.Reason != "" {
			state += " (" + r.Copy.Reason + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", r.Name, artifact.TargetTitle(r.Target), state, r.Latest, link)
	}
	tw.Flush()
}

func (c *cli) printArtifactVersions(det wire.ArtifactDetail) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tAT\tBY\tFILES\tBYTES\tTIER\tLOCAL")
	for _, v := range det.Versions {
		fmt.Fprintf(tw, "v%d\t%s\t%s\t%d\t%d\t%s\t%s\n", v.N, v.At.Local().Format("2006-01-02 15:04"), v.By, v.Files, v.Bytes, v.Tier, v.Local)
	}
	tw.Flush()
}

// artifactOpen runs `oversire artifact open <KEY> <name> [--local]`.
func (c *cli) artifactOpen(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("artifact open", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	local := fs.Bool("local", false, "open the stable This Mac link")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) != 2 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	det, err := d.ArtifactDetail(ctx, pos[0], pos[1])
	if err != nil {
		return artifactErr(err)
	}
	target := det.Artifact.Copy.URL
	if *local || target == "" {
		target = det.Artifact.Local
	}
	if target == "" {
		return &exitError{1, fmt.Errorf("%s has no published copy of %s. Run: oversire artifact publish %s %s", pos[0], pos[1], pos[0], pos[1])}
	}
	browse := c.browse
	if browse == nil {
		browse = func(u string) error { return openBrowser(ctx, u) }
	}
	if err := browse(target); err != nil {
		return &exitError{1, err}
	}
	fmt.Fprintf(c.out, "Opened %s v%d of %s: %s\n", det.Artifact.Name, det.Artifact.Latest, det.Artifact.Key, target)
	return nil
}

// artifactPublish runs `oversire artifact publish <KEY> <name>`.
func (c *cli) artifactPublish(ctx context.Context, args []string) error {
	f := newAppFlags("artifact publish")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactPublish(ctx, pos[0], pos[1], f.agent())
	if err != nil {
		return artifactErr(err)
	}
	return c.artifactAnswer(ans, *f.json, "Published")
}

// ArtifactPut posts POST /v1/artifacts/put.
func (d daemonClient) ArtifactPut(ctx context.Context, in wire.ArtifactPut) (wire.ArtifactAnswer, error) {
	var ans wire.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/put", in, &ans)
	return ans, err
}

// Artifacts gets GET /v1/artifacts. item and project filter the rows; empty takes all.
func (d daemonClient) Artifacts(ctx context.Context, item, project string) (wire.ArtifactsPage, error) {
	q := url.Values{}
	if item != "" {
		q.Set("item", item)
	}
	if project != "" {
		q.Set("project", project)
	}
	path := "/v1/artifacts"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var page wire.ArtifactsPage
	err := d.call(ctx, http.MethodGet, path, nil, &page)
	return page, err
}

// ArtifactDetail gets GET /v1/artifacts/{key}/{name}.
func (d daemonClient) ArtifactDetail(ctx context.Context, key, name string) (wire.ArtifactDetail, error) {
	var det wire.ArtifactDetail
	err := d.call(ctx, http.MethodGet, "/v1/artifacts/"+url.PathEscape(key)+"/"+url.PathEscape(name), nil, &det)
	return det, err
}

// ArtifactPublish posts POST /v1/artifacts/{key}/{name}/publish.
func (d daemonClient) ArtifactPublish(ctx context.Context, key, name, agent string) (wire.ArtifactAnswer, error) {
	var ans wire.ArtifactAnswer
	d.agent = agent
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(key)+"/"+url.PathEscape(name)+"/publish", nil, &ans)
	return ans, err
}
