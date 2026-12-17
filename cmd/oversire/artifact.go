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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
  oversire artifact move --project P --to T [--json]
                                                       move each artifact of a project to another target
  oversire artifact move <KEY> <name> --to T [--json]  move one artifact to another target
  oversire artifact link <KEY> <name> --claude S --version V [--account A] [--bundle] [--json]
                                                       report the publish that the agent made on claude.ai
  oversire artifact pending [--json]                  list the artifacts that wait for this Claude session
  oversire artifact pull <link> <KEY> [--name N] [--dir D] [--json]
                                                       import a Claude page into a ticket
  oversire artifact shared <KEY> <name> [--json]      mark the Claude page as shared (a person confirms the share in claude.ai)
  oversire artifact trebi -- <command> [flags]        run the Trebi artifact CLI (for example share)
`

const artifactUsage = `usage:
  oversire artifact put <KEY> <dir> [--to mac|claude|claude:<name>|trebi] [--name N] [--json]
  oversire artifact ls <KEY> [<name>] [--project P] [--json]
  oversire artifact open <KEY> <name> [--local]
  oversire artifact publish <KEY> <name> [--json]
  oversire artifact move --project P --to T [--json]
  oversire artifact move <KEY> <name> --to T [--json]
  oversire artifact link <KEY> <name> --claude <slug|url> --version <v> [--account <org>] [--bundle] [--json]
  oversire artifact pending [--json]
  oversire artifact pull <link> <KEY> [--name N] [--dir D] [--json]
  oversire artifact shared <KEY> <name> [--json]
  oversire artifact trebi -- <command> [flags]
put stores the folder <dir> of this machine as a new version of the artifact <name> of the ticket <KEY>.
--to picks the target: mac (This Mac), claude, claude:<name> (a defined account of Claude) or trebi. Without --to the
daemon takes the target of the existing copy, the project setting, or This Mac. --name names the artifact; the default
is the name of the folder. The daemon keeps each version. A paired CLI cannot run put: the daemon reads the folder.
To a Claude account the daemon holds no token: put answers publish_with_mcp, the call that the agent of a Claude
session makes with the claude-artifacts MCP (the files are on this Mac), then the agent runs the command in "then"
(link) to report the page. Without a Claude session, put answers waiting; the next Claude session gets the offer from
pending. The session of the agent comes only from --session or $CLAUDE_CODE_SESSION_ID.
ls lists the artifacts of a ticket, or of a project with --project. A name lists the versions and the copies too.
open opens the published copy in the browser; --local opens the stable This Mac link.
publish publishes the latest version again to its target; to a Claude account it makes a new offer.
move moves the artifacts of a project (--project), or one artifact (<KEY> <name>), to another target: the daemon
publishes the latest version again there (mac at once, trebi through the trebi CLI, claude:<name> as an offer that
waits for the next Claude session), writes the link of the new target on the ticket, and keeps the old copies. A page
that the new target cannot serve stays on its old target: the line says kept with the reason, and the exit code is 4.
A bare claude is refused: a move has no session to name the account, so give claude:<name>.
link reports the publish of the offered version: --claude is the slug of the claude.ai artifact or its URL, --version
the version that the agent published (v3 or 3). --account names the Claude account that published; --bundle says that
the agent published one bundle file of a static copy. A session on another account answers wrong_account (exit 4).
pending lists the offers that wait for the Claude session (key, name, account, next); a paired CLI cannot read them.
pull imports a claude.ai page into a ticket. Without --dir it answers read_with_mcp: the claude-artifacts MCP call
that reads the page (the tool, the slug and save_to, the empty inbox folder of this Mac where the agent saves each
file of the page), and then, the pull that imports them. With --dir the daemon checks the folder (a plain HTML page,
tier A, only), stores it as a new version of the artifact, records the Claude page as its published copy, and writes
the link on the ticket. The session comes only from --session or $CLAUDE_CODE_SESSION_ID. Exit 0 for read_with_mcp
and done, exit 4 for refused.
shared marks the Claude page as shared. A person confirms the share in claude.ai first; an agent gets 403.
trebi runs the Trebi artifact CLI of this machine after "--", for the commands that OverSire does not wrap, for
example share. put stops here: use oversire artifact put <KEY> <dir> --to trebi, so OverSire keeps the bundle.
Exit codes: 0 published or ready for the MCP publish, 4 saved but not published (refused, waiting or wrong_account;
the reason is on stderr), 2 usage, 3 no daemon.
`

func init() {
	addFamily(family{name: "artifact", order: 375, usage: artifactHelp, run: (*cli).artifact})
}

// artifact runs `oversire artifact <put|ls|open|publish|link|pending|shared>`.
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
	case "move":
		return c.artifactMove(ctx, args[1:])
	case "link":
		return c.artifactLink(ctx, args[1:])
	case "pending":
		return c.artifactPending(ctx, args[1:])
	case "pull":
		return c.artifactPull(ctx, args[1:])
	case "shared":
		return c.artifactShared(ctx, args[1:])
	case "trebi":
		return c.artifactTrebi(ctx, args[1:])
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
// Exit 0 when the artifact is published or the agent has an MCP publish to make; exit 4 when
// the daemon saved the version but did not publish it.
func (c *cli) artifactAnswer(ans wire.ArtifactAnswer, asJSON bool, verb string) error {
	if asJSON {
		return c.ciJSON(ans)
	}
	fmt.Fprintf(c.stderr(), "%s %s v%d of %s. Target: %s.\n", verb, ans.Artifact.Name, ans.Version, ans.Artifact.Key, artifact.TargetTitle(ans.Artifact.Target))
	if err := json.NewEncoder(c.out).Encode(ans.Next); err != nil {
		return err
	}
	switch ans.Next.Next {
	case "refused", "waiting", "wrong_account":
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
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", r.Name, artifact.TargetTitle(r.Target), state, r.Latest, link)
	}
	tw.Flush()
}

func (c *cli) printArtifactVersions(det wire.ArtifactDetail) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tAT\tBY\tFILES\tBYTES\tTIER\tLOCAL")
	for _, v := range det.Versions {
		_, _ = fmt.Fprintf(tw, "v%d\t%s\t%s\t%d\t%d\t%s\t%s\n", v.N, v.At.Local().Format("2006-01-02 15:04"), v.By, v.Files, v.Bytes, v.Tier, v.Local)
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

// artifactMove runs `oversire artifact move --project P --to T` or `oversire artifact move <KEY> <name> --to T`.
// The daemon publishes the latest version of each artifact on the new target. Exit 4 when at
// least one artifact stays on its old target.
func (c *cli) artifactMove(ctx context.Context, args []string) error {
	f := newAppFlags("artifact move")
	to := f.fs.String("to", "", "the new target: mac, claude:<name> or trebi")
	pos, err := f.parse(args)
	if err != nil || *to == "" || (len(pos) == 0) == (*f.project == "") || len(pos) == 1 || len(pos) > 2 {
		return f.usage(artifactUsage, err)
	}
	if _, _, err := wire.ParseArtifactTarget(*to); err != nil {
		return f.usage(artifactUsage, err)
	}
	in := wire.ArtifactMove{To: *to, Project: *f.project}
	if len(pos) == 2 {
		in.Key, in.Name = pos[0], pos[1]
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	res, err := d.ArtifactMove(ctx, in)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		if err := c.ciJSON(res); err != nil {
			return err
		}
	} else {
		for _, a := range res.Moved {
			_, _ = fmt.Fprintf(c.out, "moved %s v%d of %s to %s\n", a.Artifact.Name, a.Version, a.Artifact.Key, artifact.TargetTitle(a.Artifact.Target))
		}
		for _, a := range res.Kept {
			_, _ = fmt.Fprintf(c.out, "kept %s v%d of %s: %s\n", a.Artifact.Name, a.Version, a.Artifact.Key, a.Next.Reason)
		}
		_, _ = fmt.Fprintf(c.out, "%d moved, %d kept\n", len(res.Moved), len(res.Kept))
	}
	if len(res.Kept) > 0 {
		return &exitError{4, errSilent}
	}
	return nil
}

// artifactLink runs `oversire artifact link <KEY> <name> --claude <slug|url> --version <v>`.
// The session comes from --session or $CLAUDE_CODE_SESSION_ID only: a Codex thread is not a
// Claude session. Exit 4 when the session runs another account than the target.
func (c *cli) artifactLink(ctx context.Context, args []string) error {
	f := newAppFlags("artifact link")
	claude := f.fs.String("claude", "", "the slug of the claude.ai artifact, or its URL")
	version := f.fs.String("version", "", "the version of the bundle that the publish used: v3 or 3")
	account := f.fs.String("account", "", "the name of the Claude account that published")
	bundle := f.fs.Bool("bundle", false, "the publish was one bundle file of a static copy")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 || *version == "" {
		return f.usage(artifactUsage, err)
	}
	n, err := artifactVersion(*version)
	if err != nil {
		return f.usage(artifactUsage, err)
	}
	in := wire.ArtifactLink{Claude: *claude, Version: n, Account: *account, Bundle: *bundle, Session: *f.session, Harness: *f.harness}
	if in.Session == "" {
		if s := c.env("CLAUDE_CODE_SESSION_ID"); s != "" {
			in.Session, in.Harness = s, "claude"
		}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactLink(ctx, pos[0], pos[1], in)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(ans)
	}
	if ans.Next.Next == "wrong_account" {
		if ans.Next.Reason != "" {
			_, _ = fmt.Fprintln(c.stderr(), ans.Next.Reason)
		}
		return &exitError{4, errSilent}
	}
	_, _ = fmt.Fprintf(c.out, "Linked %s v%d of %s: %s\n", ans.Artifact.Name, ans.Version, ans.Artifact.Key, ans.Next.Link)
	return nil
}

// artifactVersion reads the version of a link: v3 or 3.
func artifactVersion(s string) (int, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("the version %q is not a version of the bundle: give v3 or 3", s)
	}
	return n, nil
}

// pendingError says that the offers live on the daemon of this Mac, so a paired CLI
// cannot read them.
type pendingError struct{ target string }

func (e pendingError) Error() string {
	return fmt.Sprintf("Pending reads the offers kept on the daemon of this Mac. %s cannot read them. Run it on %s.", e.target, e.target)
}

// artifactPending runs `oversire artifact pending`. The offers are on the daemon of this Mac,
// so a paired CLI stops here.
func (c *cli) artifactPending(ctx context.Context, args []string) error {
	f := newAppFlags("artifact pending")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 0 {
		return f.usage(artifactUsage, err)
	}
	if t := c.clientTarget(); t != "" {
		return pendingError{t}
	}
	session := *f.session
	if session == "" {
		session = c.env("CLAUDE_CODE_SESSION_ID")
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	p, err := d.ArtifactPending(ctx, session)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(p)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, it := range p.Items {
		account := it.Account
		if account == "" {
			account = "-"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.Key, it.Name, account, it.Next)
	}
	return tw.Flush()
}

// artifactPull runs `oversire artifact pull <link> <KEY> [--name N] [--dir D]`. Without --dir the
// daemon answers the MCP read of the page; with --dir it imports the files that the agent saved.
// The session comes only from $CLAUDE_CODE_SESSION_ID: a Codex thread is not a Claude session.
func (c *cli) artifactPull(ctx context.Context, args []string) error {
	f := newAppFlags("artifact pull")
	name := f.fs.String("name", "", "the name of the artifact; the default is the slug of the page")
	dir := f.fs.String("dir", "", "the inbox folder where the agent saved the files of the page")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 || (*dir != "" && !filepath.IsAbs(*dir)) {
		return f.usage(artifactUsage, err)
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	in := wire.ArtifactPull{Link: pos[0], Key: pos[1], Name: *name, Dir: *dir}
	if s := c.env("CLAUDE_CODE_SESSION_ID"); s != "" {
		in.Session, in.Harness = s, "claude"
	}
	if *f.harness != "" {
		in.Harness = *f.harness
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactPull(ctx, in)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(ans)
	}
	if ans.Version > 0 {
		_, _ = fmt.Fprintf(c.stderr(), "Pulled %s v%d of %s. Target: %s.\n", ans.Artifact.Name, ans.Version, ans.Artifact.Key, artifact.TargetTitle(ans.Artifact.Target))
	}
	if err := json.NewEncoder(c.out).Encode(ans.Next); err != nil {
		return err
	}
	if ans.Next.Next == "refused" {
		if ans.Next.Reason != "" {
			_, _ = fmt.Fprintf(c.stderr(), "Not imported: %s\n", ans.Next.Reason)
		}
		return &exitError{4, errSilent}
	}
	return nil
}

// artifactShared runs `oversire artifact shared <KEY> <name>`. A person runs it; the daemon
// answers 403 to an agent.
func (c *cli) artifactShared(ctx context.Context, args []string) error {
	f := newAppFlags("artifact shared")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	row, err := d.ArtifactShared(ctx, pos[0], pos[1], f.agent())
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(row)
	}
	_, _ = fmt.Fprintf(c.out, "Shared %s v%d of %s on %s.\n", row.Name, row.Copy.Version, row.Key, artifact.TargetTitle(row.Target))
	return nil
}

// artifactTrebi runs `oversire artifact trebi -- <command> [flags]`: the Trebi artifact CLI of this
// machine, for the commands that OverSire does not wrap. put stops here: OverSire keeps the bundle.
func (c *cli) artifactTrebi(ctx context.Context, args []string) error {
	flags, rest, ok := splitDash(args)
	if !ok || len(flags) > 0 || len(rest) == 0 {
		return &exitError{2, errors.New("usage: oversire artifact trebi -- <command> [flags]")}
	}
	if rest[0] == "put" {
		return &exitError{2, trebiPutRefused{}}
	}
	run := c.runProgram
	if run == nil {
		run = runProgram
	}
	err := run(ctx, "trebi", append([]string{"artifact"}, rest...), c.in, c.out, c.stderr())
	if err == nil {
		return nil
	}
	var e *exitError
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, exec.ErrNotFound) {
		return &exitError{1, trebiNotInstalled{}}
	}
	return err
}

// trebiPutRefused is the answer of the raw put through the pass-through: OverSire keeps the bundle.
type trebiPutRefused struct{}

func (trebiPutRefused) Error() string {
	return "Use oversire artifact put <KEY> <dir> --to trebi. OverSire keeps the bundle."
}

// trebiNotInstalled is the answer when the trebi CLI is not on the PATH of this machine.
type trebiNotInstalled struct{}

func (trebiNotInstalled) Error() string { return "The trebi CLI is not installed." }

// runProgram runs a program of this machine with the streams of the CLI. The exit code of the
// program is the exit code of the command; a signal or a missing program is an error.
func runProgram(ctx context.Context, exe string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return &exitError{exit.ExitCode(), errSilent}
	}
	return err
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

// ArtifactMove posts POST /v1/artifacts/move.
func (d daemonClient) ArtifactMove(ctx context.Context, in wire.ArtifactMove) (wire.ArtifactMoveResult, error) {
	var res wire.ArtifactMoveResult
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/move", in, &res)
	return res, err
}

// ArtifactLink posts POST /v1/artifacts/{key}/{name}/link.
func (d daemonClient) ArtifactLink(ctx context.Context, key, name string, in wire.ArtifactLink) (wire.ArtifactAnswer, error) {
	var ans wire.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(key)+"/"+url.PathEscape(name)+"/link", in, &ans)
	return ans, err
}

// ArtifactPending gets GET /v1/artifacts/pending?session=<session>.
func (d daemonClient) ArtifactPending(ctx context.Context, session string) (wire.ArtifactPending, error) {
	var p wire.ArtifactPending
	path := "/v1/artifacts/pending"
	if session != "" {
		path += "?session=" + url.QueryEscape(session)
	}
	err := d.call(ctx, http.MethodGet, path, nil, &p)
	return p, err
}

// ArtifactPull posts POST /v1/artifacts/pull.
func (d daemonClient) ArtifactPull(ctx context.Context, in wire.ArtifactPull) (wire.ArtifactAnswer, error) {
	var ans wire.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/pull", in, &ans)
	return ans, err
}

// ArtifactShared posts POST /v1/artifacts/{key}/{name}/shared.
func (d daemonClient) ArtifactShared(ctx context.Context, key, name, agent string) (wire.ArtifactRow, error) {
	var row wire.ArtifactRow
	d.agent = agent
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(key)+"/"+url.PathEscape(name)+"/shared", nil, &row)
	return row, err
}
