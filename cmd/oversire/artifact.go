package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

const artifactHelp = `  oversire artifact new [--name N] [--title T] [--kind page|canvas|doc|design-system] [--no-system] [--ticket KEY]... [--project P] [--json]
                                                       make an artifact, its draft folder and its link; --kind writes the starter files
  oversire artifact guide [design|canvas|page|doc|system|all]
                                                       print the craft guide; with no topic, design. It needs no daemon
  oversire artifact system ls [--json]                 list the design systems of the daemon
  oversire artifact system default [<id|name>|none] [--json]
                                                       show the default design system, set it, or clear it with none
  oversire artifact system install <system> <id|name> [--json]
                                                       install the latest version of a design system into the draft
  oversire artifact put [<id|name>] <dir> [--name N] [--title T] [--ticket KEY]... [--project P] [--to T] [--json]
                                                       store the folder as a new version of an artifact and publish it; with no folder, save the draft
  oversire artifact snapshot <id|name> [--json]        save the newest state of the draft as a version with the label snapshot
  oversire artifact ls [<id|name>] [--ticket KEY] [--project P] [--state S] [--limit N] [--all] [--machine M] [--json]
                                                       list the newest artifacts; a filter or an id or name narrows the rows;
                                                       on the home, --all adds the artifacts of the other machines
  oversire artifact open <id|name> [--local|--live]   open the published copy, or the This Mac link (--live is an alias of --local)
  oversire artifact publish <id|name> [--machine M] [--json]
                                                       publish the latest version again to its target
  oversire artifact move --project P --to T [--machine M] [--json]
                                                       move each artifact of a project to another target
  oversire artifact move <id|name> --to T [--machine M] [--json]
                                                       move one artifact to another target
  oversire artifact link <id|name> --claude S --version V [--account A] [--bundle] [--json]
                                                       report the publish that the agent made on claude.ai
  oversire artifact pending [--json]                  list the artifacts that wait for this Claude session
  oversire artifact pull <link> [--ticket KEY]... [--name N] [--dir D] [--json]
                                                       import a Claude page into an artifact
  oversire artifact export <id|name> [--format pdf|png|html|md|docx] [--version N|--draft] [--board PATH] [--paper letter|a4] [-o FILE] [--json]
                                                       save the artifact as a file; the default format is the first of its kind (pdf)
  oversire artifact shared <id|name> [--machine M] [--json]
                                                       mark the Claude page as shared (a person confirms the share in claude.ai)
  oversire artifact share new <id|name> [--version N] [--label L] [--reuse] [--machine M] [--json]
                                                       make a tailnet share link of the artifact (read-only); print the link
  oversire artifact share ls <id|name> [--machine M] [--json]
                                                       list the share links of the artifact, with the revoked ones
  oversire artifact share revoke <id|name> <share> [--machine M] [--json]
                                                       revoke a share link; the link stops at the next load
  oversire artifact tickets <id|name> [--add KEY]... [--remove KEY]... [--json]
                                                       link an artifact to tickets, or remove the links
  oversire artifact session <id|name> [--here | --set S | --clear] [--machine M] [--json]
                                                       show the link of the artifact to an agent session, or change it
  oversire artifact comment ls <id|name> [--state pending|open|addressed|resolved] [--version N] [--in vN] [--json]
                                                       list the comment threads of an artifact with their replies, and where each anchor is in a newer version
  oversire artifact comment add <id|name> --oid O "<text>" [--version N] [--json]
                                                       add a comment on an element of a saved version: open from an agent, pending from a person
  oversire artifact comment reply <c> "<text>" [--addressed vN] [--json]
                                                       answer the thread c as the agent; --addressed names the version with the change
  oversire artifact comment resolve <c> [--json]        end the thread c; only a person resolves
  oversire artifact feedback wait <id|name> [--timeout 2h] [--session S] [--json]
                                                        block until a batch of comments comes for this session; print its message
  oversire artifact feedback show [<batch> | --open] [--crops] [--json]
                                                        print the message of one batch, or of each batch with open comments; --crops writes the PNG of each comment and prints its path
`

const artifactUsage = `usage:
  oversire artifact new [--name N] [--title T] [--kind page|canvas|doc|design-system] [--no-system] [--ticket KEY]... [--project P] [--json]
  oversire artifact guide [design|canvas|page|doc|system|all]
  oversire artifact system ls [--json]
  oversire artifact system default [<id|name>|none] [--json]
  oversire artifact system install <system> <id|name> [--json]
  oversire artifact put [<id|name>] <dir> [--to mac|claude|claude:<name>] [--name N] [--title T] [--ticket KEY]... [--project P] [--json]
  oversire artifact snapshot <id|name> [--json]
  oversire artifact ls [<id|name>] [--ticket KEY] [--project P] [--state S] [--limit N] [--all] [--machine M] [--json]
  oversire artifact open <id|name> [--local|--live]
  oversire artifact publish <id|name> [--machine M] [--json]
  oversire artifact move --project P --to T [--machine M] [--json]
  oversire artifact move <id|name> --to T [--machine M] [--json]
  oversire artifact link <id|name> --claude <slug|url> --version <v> [--account <org>] [--bundle] [--json]
  oversire artifact pending [--json]
  oversire artifact pull <link> [--ticket KEY]... [--name N] [--dir D] [--json]
  oversire artifact export <id|name> [--format pdf|png|html|md|docx] [--version N|--draft] [--board PATH] [--paper letter|a4] [-o FILE] [--json]
  oversire artifact shared <id|name> [--machine M] [--json]
  oversire artifact share new <id|name> [--version N] [--label L] [--reuse] [--machine M] [--json]
  oversire artifact share ls <id|name> [--machine M] [--json]
  oversire artifact share revoke <id|name> <share> [--machine M] [--json]
  oversire artifact tickets <id|name> [--add KEY]... [--remove KEY]... [--json]
  oversire artifact session <id|name> [--here | --set S | --clear] [--machine M] [--json]
  oversire artifact comment ls <id|name> [--state pending|open|addressed|resolved] [--version N] [--in vN] [--json]
  oversire artifact comment add <id|name> --oid O "<text>" [--version N] [--json]
  oversire artifact comment reply <c> "<text>" [--addressed vN] [--json]
  oversire artifact comment resolve <c> [--json]
  oversire artifact feedback wait <id|name> [--timeout 2h] [--session S] [--json]
  oversire artifact feedback show [<batch> | --open] [--crops] [--json]
An artifact has its own id (a slug and four characters, for example login-flow-7k2q) and a name that is unique on
the daemon. It links to zero or more tickets. Each command takes an id or a name in place of <id|name>.
new makes an artifact and its draft folder on the machine of the daemon, and prints the folder and the link.
The link shows the newest state and changes in place.
--kind page, canvas, doc or design-system makes the daemon write the starter files of that kind into the draft (a
page and a canvas get house.css, the house style). A page and a canvas also get the default design system of the
daemon, when there is one; --no-system leaves the draft without it. Write the files into the draft folder, one file
at a time; the link shows each file as it lands. For a canvas that starts empty, write trebi.json with
{"type":"canvas"} first, then the board entry in canvas.json, then the board file. A version is saved only by put.
guide prints the craft guide of a topic: design (the default), canvas, page, doc, system, or all. It needs no daemon.
Run "oversire artifact guide design" before the first page of a session, and "oversire artifact guide canvas" for a
canvas. A UI preview is a canvas: one board for each screen or state, at the real size of the UI, and "is_interactive":
true on each board with controls that work.
system ls lists the design systems of the daemon. system default shows the default design system; with an id or a
name it sets the default, and with none it clears it. The system must have one saved version, because each new page
or canvas gets a copy of its latest version. system install copies the three files of the latest version of <system>
into ds/<name>/ of the draft of <id|name>. A draft holds 8 systems at most. The install writes into a draft on the
machine of the daemon, so a paired CLI cannot run it.
put stores the folder <dir> of this machine as a new version of the artifact: the one that the id names, else the one
that has the name, else a new artifact. With no <dir>, it saves the draft of the artifact that the id or the name
names as the new version. --name names it; the default is the name of the folder, and a taken name gets
-2, -3, ... --ticket links the artifact to tickets; a ticket is optional. --to picks the target: mac (This Mac),
claude, claude:<name> (a defined account of Claude). Without --to the daemon takes the target of the existing copy,
the project setting, or This Mac. The daemon keeps each version. A put with no change makes no version: the answer
says unchanged, and the command prints No change: <name> stays at v<n>. A paired CLI cannot run put: the daemon
reads the folder. To a Claude account the daemon holds no token: put answers publish_with_mcp, the call that the agent
of a Claude session makes with the claude-artifacts MCP (the files are on this Mac), then the agent runs the command
in "then" (link) to report the page. Without a Claude session, put answers waiting; the next Claude session gets the
offer from pending. The session of the agent comes only from --session or $CLAUDE_CODE_SESSION_ID.
The old form stays: put <KEY> <dir> means put <dir> --ticket KEY --name <the base of dir>.
snapshot saves the newest state of the draft of <id|name> as a version with the label snapshot. It publishes nothing:
the copies stay on their versions. With no change, it prints No change: <name> stays at v<n>. A draft with no
content yet is refused (exit 2).
ls lists the artifacts, newest first. --ticket, --project and --state filter the rows; --limit caps the list (1-500).
--all adds the artifacts of the other machines of the group and a MACHINE column; only the home daemon does it, and a
machine that does not answer gets a line on stderr. --machine M takes an artifact of the machine M: ls <id>, publish,
move, shared, session and share go to its daemon. A write with --machine is for a person: an agent gets 403.
An id or a name lists the versions and the copies of that artifact. LABEL says how a version came: snapshot.
The old form stays: ls <KEY> [<name>] means ls --ticket KEY, or ls <name>.
open opens the published copy in the browser; --local opens the stable This Mac link, which shows the newest state;
--live is an alias of --local.
ls with an id or a name also prints a DRAFT line with the files, the bytes and the last change of the draft.
publish publishes the latest version again to its target; to a Claude account it makes a new offer.
move moves the artifacts of a project (--project), or one artifact (<id|name>), to another target: the daemon
publishes the latest version again there (mac at once, claude:<name> as an offer that
waits for the next Claude session), writes the link of the new target on the ticket, and keeps the old copies. A page
that the new target cannot serve stays on its old target: the line says kept with the reason, and the exit code is 4.
A bare claude is refused: a move has no session to name the account, so give claude:<name>.
link reports the publish of the offered version: --claude is the slug of the claude.ai artifact or its URL, --version
the version that the agent published (v3 or 3). --account names the Claude account that published; --bundle says that
the agent published one bundle file of a static copy. A session on another account answers wrong_account (exit 4).
pending lists the offers that wait for the Claude session (id, name, account, next); a paired CLI cannot read them.
pull imports a claude.ai page into an artifact. Without --dir it answers read_with_mcp: the claude-artifacts MCP call
that reads the page (the tool, the slug and save_to, the empty inbox folder of this Mac where the agent saves each
file of the page), then steps for a Claude Design canvas (list_files, read_file for each file, list_assets, read_asset
for each upload: read_artifact does not serve it), and then, the pull that imports them. With --dir the daemon checks
the folder: a plain HTML page (tier A), or a Claude Design canvas, which it maps into a canvas of This Mac (it moves
the files of project/, drops support.js and points each upload to its file). A page goes to its Claude account as its
published copy; a Design canvas stays on This Mac with the Claude link as its source, and a move to Claude is refused.
The link goes on the tickets. --ticket is optional. The session comes only from --session or $CLAUDE_CODE_SESSION_ID.
Exit 0 for read_with_mcp and done, exit 4 for refused.
export saves the artifact as a file. --format is pdf, png, html, md or docx; the default is the first format of its kind:
a doc gives pdf, docx, md and html; a page, a canvas or a React page gives pdf, png and html (a page that needs a host
gives pdf and png). --version takes one saved version and --draft the draft folder; with neither, the latest version.
--board is one board of a canvas, for png (else each board goes into one zip); --paper is letter (the default) or a4,
for a pdf. The file goes to -o, else to the current folder under the name of the export (<name>-v<n>.<format>, or
<name>-draft.<format>); -o - writes the bytes to stdout. PDF and PNG need Chrome or Chromium on the machine of the
daemon, and the daemon makes one file at a time: an export that waits a minute for it answers 503. --json prints
{"file", "bytes", "format"} with the path of the file. Each export writes artifact.exported.
Exit 2 for a bad flag, format or board (400), 4 for no browser or an export that runs (503), with the reason on stderr.
shared marks the Claude page as shared. A person confirms the share in claude.ai first; an agent gets 403.
share makes and ends the share links of an artifact on the tailnet of this Mac (share is not the Claude page mark
of shared). share new makes a read-only link: --version takes one saved version, else the latest; --label names
the share; --reuse gives the active share of the same scope and version in place of a new one. share ls lists the
shares with the revoked ones; share revoke ends one, and its link stops at the next load. An artifact with no
version answers "Save a version first" (exit 2); a scope that is off answers 503 (exit 4): the tailnet when
Tailscale is off on this Mac, and the public link until OverSire Cloud. Each new share writes
artifact.share_created and each revoke artifact.share_revoked.
tickets links the artifact to tickets (--add) or removes the links (--remove). A removed ticket keeps its tracker link:
OverSire has no unlink.
session shows the link of the artifact to one agent session: its state (live, queued, broken or none), the
session, the closed links before it, and the running sessions that a person can pick. --here links the artifact to
the agent session that runs the command. Run it to take an artifact of another session, or an artifact whose link
is broken: a live or queued link to another session stays, and the command says so. --set links the session of an
id of the session book, or of a harness session id; --clear removes the link. new, put and pull link the artifact to
the session of the caller when the artifact has no link, or its link is broken. Only Claude Code and OpenCode
sessions link. Exit 2 for two of these flags, or for --here out of an agent session.
comment reads and writes the review of an artifact. ls lists its threads: the id (c12), the state (pending, open,
addressed or resolved), the version (from v3), where its anchor is in a newer version, the place, the author and the
first line of the text, then each reply under its thread. --version keeps the threads that start at that version.
--in takes the version of the anchor status (v5 or 5); with no --in, it is the latest version. The status is same,
changed with its changes, not in v5, checking (a script builds the place, or the daemon has no row yet), or later
(the thread starts after that version). After each new version, the daemon looks for each thread that is not
resolved in the files of that version, one time, and keeps the result.
add puts a comment on the element with the data-oid O (--oid), or on a board of a canvas (--board), of a saved
version (--version, else the latest). An agent writes an open comment. A person writes a pending one, which Submit on
the page sends. reply answers the thread c as the agent: the answer shows in the tray of the page with no reload.
--addressed vN says that version N has the change: the thread becomes addressed. resolve ends a thread. Only a person
resolves: an agent gets 403 and exit 1. A comment goes on a saved version only: run snapshot first.
feedback gets the review of an artifact to its agent, and reads it. Submit on the page makes a batch of the comments.
The daemon gives the batch to the session of the artifact: to a session that runs wait, to a runtime, to the OpenCode
plugin, or to the hooks of Claude Code. wait blocks until a batch comes for the session of the caller, then prints the
message of the batch. Without --session, the session is the agent session that runs the command. When the wait takes a
batch, the artifact links to that session. Run wait in the background. --timeout is 2 h, and 24 h at most. At its end,
the command prints "No feedback on <id|name> in <timeout>." and exits 5. show prints the message of one batch, or of
each batch that has open comments (--open). The message holds the text of the comments, the command to read more and
the command to answer each comment. --crops also writes the PNG of each comment to the temp folder and prints its
path. Only a person resolves a comment. Exit 2 for a batch with --open, for neither of them, or for a bad timeout.
Exit codes: 0 published or ready for the MCP publish, 4 saved but not published (refused, waiting or wrong_account;
the reason is on stderr), 2 usage, 3 no daemon.
`

// ticketKeyRe matches a ticket key as a person types it: upper case.
var ticketKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// artifact runs `oversire artifact <new|guide|system|put|snapshot|ls|open|publish|move|link|pending|pull|export|shared|share|tickets|session|comment|feedback>`.
func (c *cli) artifact(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	run, ok := map[string]func(context.Context, []string) error{
		"new": c.artifactNew, "guide": c.artifactGuide, "system": c.artifactSystem, "put": c.artifactPut,
		"snapshot": c.artifactSnapshot, "ls": c.artifactLs, "open": c.artifactOpen, "publish": c.artifactPublish,
		"move": c.artifactMove, "link": c.artifactLink, "pending": c.artifactPending, "pull": c.artifactPull,
		"export": c.artifactExport, "shared": c.artifactShared, "share": c.artifactShare, "tickets": c.artifactTickets,
		"session": c.artifactSession, "comment": c.artifactComment, "feedback": c.artifactFeedback,
	}[args[0]]
	if !ok {
		return &exitError{2, fmt.Errorf("unknown artifact command %q\n%s", args[0], artifactUsage)}
	}
	return run(ctx, args[1:])
}

// artifactErr maps a failed call: exit 3 without a daemon, exit 2 for a refused value, exit 4 for a 503
// (no browser, an export that runs), a hint for an old daemon.
func artifactErr(err error) error {
	var e *exitError
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, sessionbook.ErrNoDaemon) {
		return &exitError{3, err}
	}
	var de *daemonError
	if errors.As(err, &de) {
		switch {
		case de.Status == http.StatusNotFound && de.Plain:
			return &exitError{1, errors.New("Update the daemon: oversire update")}
		case de.Status == http.StatusBadRequest:
			return &exitError{2, err}
		case de.Status == http.StatusServiceUnavailable:
			return &exitError{4, err}
		}
	}
	return err
}

// linkCaller names the agent session of the caller for the link of an artifact: the harness and
// its session id from the env, the OverSire session and the Orca pane. The pane key is safe here:
// the daemon takes it only when its pane holds that harness session. Nil for a plain terminal.
func (c *cli) linkCaller() *sessionbook.MergeCaller {
	as := c.agentSession()
	m := sessionbook.MergeCaller{Session: c.env("OVERSIRE_SESSION"), PaneKey: c.env("ORCA_PANE_KEY"), HarnessSession: as.id, Harness: as.harness}
	if m.Empty() {
		return nil
	}
	return &m
}

// artifactNew runs `oversire artifact new`. The daemon makes the draft folder on its machine, so
// a paired client stops here.
func (c *cli) artifactNew(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact new")
	name := f.fs.String("name", "", "the name of the artifact")
	title := f.fs.String("title", "", "the title of the artifact")
	kind := f.fs.String("kind", "", "write the starter files of a kind into the draft: page, canvas, doc or design-system")
	noSystem := f.fs.Bool("no-system", false, "make a page or a canvas with no default design system")
	tickets := &keyList{}
	f.fs.Var(tickets, "ticket", "a ticket to link; use the flag once for each ticket")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 0 {
		return f.usage(artifactUsage, err)
	}
	if *kind != "" && !slices.Contains(artifact.ScaffoldKinds(), *kind) {
		return f.usage(artifactUsage, fmt.Errorf("unknown kind %q", *kind))
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	out, err := d.ArtifactNew(ctx, artifact.ArtifactNew{
		Name: *name, Title: *title, Tickets: tickets.keys, Project: *f.project, Kind: *kind, NoSystem: *noSystem,
		Session: *f.session, Harness: *f.harness, Agent: f.agent(), Caller: c.linkCaller(),
	})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(out)
	}
	fmt.Fprintf(c.out, "Created %s (%s).\n", out.Artifact.Name, out.Artifact.ID)
	fmt.Fprintf(c.out, "Draft: %s\n", out.Draft)
	fmt.Fprintf(c.out, "Link: %s\n", out.Live)
	c.printLinkNote(out.SessionLink, out.Artifact.ID)
	return nil
}

// artifactSnapshot runs `oversire artifact snapshot <id|name> [--json]`: it saves the newest
// state of the draft as a version with the label snapshot.
func (c *cli) artifactSnapshot(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact snapshot")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactSnapshot(ctx, pos[0], f.agent())
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(ans)
	}
	if ans.Unchanged {
		fmt.Fprintf(c.out, "No change: %s stays at v%d.\n", ans.Artifact.Name, ans.Version)
		return nil
	}
	fmt.Fprintf(c.out, "Saved %s v%d (snapshot).\n", ans.Artifact.Name, ans.Version)
	return nil
}

// artifactGuide runs `oversire artifact guide [design|canvas|page|doc|all]`. With no topic it prints design.
// The guide is in the binary, so the command needs no daemon.
func (c *cli) artifactGuide(_ context.Context, args []string) error {
	topic := "design"
	if len(args) > 0 {
		if len(args) != 1 {
			return &exitError{2, errors.New(artifactUsage)}
		}
		topic = args[0]
	}
	text, err := artifact.Guide(topic)
	if err != nil {
		return &exitError{2, fmt.Errorf("%v\nusage:\n  oversire artifact guide [design|canvas|page|doc|all]", err)}
	}
	_, err = io.WriteString(c.out, text)
	return err
}

// artifactSystem runs `oversire artifact system <ls|default|install>`.
func (c *cli) artifactSystem(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	switch args[0] {
	case "ls":
		return c.artifactSystemLs(ctx, args[1:])
	case "default":
		return c.artifactSystemDefault(ctx, args[1:])
	case "install":
		return c.artifactSystemInstall(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown artifact system command %q\n%s", args[0], artifactUsage)}
}

// artifactSystemLs runs `oversire artifact system ls`: the artifacts of the kind design-system.
func (c *cli) artifactSystemLs(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact system ls")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 0 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	page, err := d.Artifacts(ctx, nil, "", "", "design-system", 0, false)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	fmt.Fprintf(c.out, "%d design system%s\n", len(page.Artifacts), plural(len(page.Artifacts)))
	c.printArtifactRows(page.Artifacts, false)
	return nil
}

// artifactSystemDefault runs `oversire artifact system default [<id|name>|none]`. With no positional it shows the
// default; none clears it; an id or a name sets it.
func (c *cli) artifactSystemDefault(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact system default")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		cur, err := d.ArtifactSettings(ctx)
		if err != nil {
			return artifactErr(err)
		}
		if *f.json {
			return c.ciJSON(cur)
		}
		c.printArtifactSettings(cur)
		return nil
	}
	d.agent = f.agent()
	in := artifact.ArtifactSettings{}
	if pos[0] != "none" {
		if in.DesignSystem, err = c.artifactRefID(ctx, d, pos[0]); err != nil {
			return err
		}
	}
	out, err := d.SetArtifactSettings(ctx, in)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(out)
	}
	c.printArtifactSettings(out)
	return nil
}

func (c *cli) printArtifactSettings(s artifact.ArtifactSettings) {
	if s.DesignSystem == "" {
		fmt.Fprintln(c.out, "No default design system.")
		return
	}
	fmt.Fprintf(c.out, "Default design system: %s\n", s.DesignSystem)
}

// artifactRefID resolves an id or a name to the id of the artifact. The contract fields hold an id, and a name can
// match the pattern of an id, so the route of the detail (which takes a name) does the resolution.
func machineFlag(f *appFlags) *string {
	return f.fs.String("machine", "", "the machine of the artifact, on the home")
}

// memberClient gives the daemon client of an artifact command with --machine. Such a call names the
// agent of the caller, because the home refuses a forwarded write of an agent.
func (c *cli) memberClient(f *appFlags, machine string) (daemonClient, error) {
	d, err := c.daemonClient()
	if d.machine = machine; machine != "" {
		d.agent = f.agent()
	}
	return d, err
}

// on adds ?machine= to the path of an artifact call for an artifact of another machine.
func (d daemonClient) on(path string) string {
	if d.machine == "" {
		return path
	}
	return path + "?machine=" + url.QueryEscape(d.machine)
}

func (c *cli) artifactRefID(ctx context.Context, d daemonClient, ref string) (string, error) {
	det, err := d.ArtifactDetail(ctx, ref)
	if err != nil {
		return "", artifactErr(err)
	}
	return det.Artifact.ID, nil
}

// artifactSystemInstall runs `oversire artifact system install <system> <id|name>`. The install writes into a draft
// on the machine of the daemon and sends no folder, so a paired CLI stops here with its own text.
func (c *cli) artifactSystemInstall(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact system install")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	if t := c.clientTarget(); t != "" {
		return fmt.Errorf("The install writes into a draft on %s. Run it on %s.", t, t)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.agent = f.agent()
	system, err := c.artifactRefID(ctx, d, pos[0])
	if err != nil {
		return err
	}
	id, err := c.artifactRefID(ctx, d, pos[1])
	if err != nil {
		return err
	}
	row, err := d.ArtifactInstall(ctx, id, artifact.ArtifactInstall{System: system})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(row)
	}
	fmt.Fprintf(c.out, "Installed %s into %s.\n", pos[0], row.Name)
	return nil
}

// artifactPut runs `oversire artifact put [<id|name>] <dir>`. With no folder, it saves the
// draft of the artifact. The daemon reads the folder, so a paired client stops here.
func (c *cli) artifactPut(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact put")
	to := f.fs.String("to", "", "the target: mac, claude, claude:<name>")
	name := f.fs.String("name", "", "the name of the artifact; the default is the name of the folder")
	title := f.fs.String("title", "", "the title of the artifact")
	tickets := &keyList{}
	f.fs.Var(tickets, "ticket", "a ticket to link; use the flag once for each ticket")
	pos, err := f.parse(args)
	if err != nil || len(pos) < 1 || len(pos) > 2 {
		return f.usage(artifactUsage, err)
	}
	if *to != "" {
		if _, _, err := settings.ParseArtifactTarget(*to); err != nil {
			return f.usage(artifactUsage, err)
		}
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	// One positional is a folder, or the id or the name of an artifact with a draft.
	ref, dir := "", ""
	switch {
	case len(pos) == 2:
		ref, dir = pos[0], pos[1]
	case isDir(pos[0]):
		dir = pos[0]
	default:
		ref = pos[0]
	}
	in := artifact.ArtifactPut{Dir: dir, Name: *name, Title: *title, Tickets: tickets.keys, To: *to, Session: *f.session, Harness: *f.harness, Agent: f.agent(), Caller: c.linkCaller()}
	if err := c.completePut(&in, ref); err != nil {
		return err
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

// completePut reads ref into the request, makes the folder absolute and takes the session from the env.
func (c *cli) completePut(in *artifact.ArtifactPut, ref string) error {
	switch {
	case ref == "":
	case ticketKeyRe.MatchString(ref):
		// The old form: put <KEY> <dir>.
		in.Tickets = append(in.Tickets, ref)
		if in.Name == "" {
			in.Name = strings.TrimSuffix(filepath.Base(in.Dir), filepath.Ext(in.Dir))
		}
	case artifactIDRe.MatchString(ref):
		in.ID = ref
	default:
		in.Name = ref
	}
	if in.Dir != "" && !filepath.IsAbs(in.Dir) {
		wd, err := c.workdir()
		if err != nil {
			return err
		}
		in.Dir = filepath.Join(wd, in.Dir)
	}
	if in.Session == "" {
		// Only Claude names the session of a nested agent in the env. A Codex thread id is not a session of a put.
		if s := c.env("CLAUDE_CODE_SESSION_ID"); s != "" {
			in.Session, in.Harness = s, "claude"
		}
	}
	return nil
}

// artifactIDRe matches the id of an artifact: a slug and four characters.
var artifactIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}-[0-9a-z]{4}$`)

// keyList is a flag that takes a ticket key once for each --ticket.
type keyList struct{ keys []string }

func (k *keyList) String() string { return strings.Join(k.keys, ",") }
func (k *keyList) Set(v string) error {
	k.keys = append(k.keys, v)
	return nil
}

// artifactAnswer prints the saved or published line on stderr and the next object on stdout.
// Exit 0 when the artifact is published or the agent has an MCP publish to make; exit 4 when
// the daemon saved the version but did not publish it. A put with no change prints that.
func (c *cli) artifactAnswer(ans artifact.ArtifactAnswer, asJSON bool, verb string) error {
	if asJSON {
		return c.ciJSON(ans)
	}
	if ans.Unchanged {
		fmt.Fprintf(c.stderr(), "No change: %s stays at v%d.\n", ans.Artifact.Name, ans.Version)
	} else {
		fmt.Fprintf(c.stderr(), "%s %s v%d of %s. Target: %s.\n", verb, ans.Artifact.Name, ans.Version, artifactOf(ans.Artifact), artifact.TargetTitle(ans.Artifact.Target))
	}
	c.printLinkNote(ans.SessionLink, ans.Artifact.ID)
	if err := json.NewEncoder(c.out).Encode(ans.Next); err != nil {
		return err
	}
	// The warnings of the check do not stop the save. The agent reads each one and puts again.
	for _, w := range ans.Warnings {
		fmt.Fprintf(c.stderr(), "Warning: %s\n", w)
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

// artifactOf gives the tickets of a row, or its id when it has none.
func artifactOf(r artifact.ArtifactRow) string {
	if len(r.Tickets) == 0 {
		return r.ID
	}
	return strings.Join(r.Tickets, ", ")
}

// printLinkNote says on stderr what a new, a put or a pull did to the link of an artifact id: a
// new link, or a link that another live or queued session holds. Nothing for the same session
// and for no link.
func (c *cli) printLinkNote(n *artifact.ArtifactLinkNote, id string) {
	if n == nil {
		return
	}
	switch n.Result {
	case artifact.ArtifactLinkLinked:
		fmt.Fprintln(c.stderr(), "Linked to this session.")
	case artifact.ArtifactLinkOther:
		who := string(n.Link.State)
		if s := n.Link.Session; s != nil {
			who = fmt.Sprintf("%s (%s)", sessionLabel(*s), n.Link.State)
		}
		fmt.Fprintf(c.stderr(), "Linked to another session: %s. To take it, run: oversire artifact session %s --here\n", who, id)
	}
}

// artifactLs runs `oversire artifact ls [<id|name>]` or `ls <KEY> [<name>]`.
func (c *cli) artifactLs(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact ls")
	var l artifactList
	f.fs.Var(&l.tickets, "ticket", "a ticket to filter; use the flag once for each ticket")
	f.fs.StringVar(&l.state, "state", "", "the state of the copy: published, waiting, refused or failed")
	f.fs.IntVar(&l.limit, "limit", 0, "the number of rows, 1 to 500")
	f.fs.BoolVar(&l.all, "all", false, "add the artifacts of the other machines, on the home")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) > 2 {
		return f.usage(artifactUsage, err)
	}
	if err := l.words(pos, *f.project, *machine); err != nil {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	if l.ref != "" {
		return c.showArtifact(ctx, d, f, l.ref)
	}
	return c.listArtifacts(ctx, d, f, l)
}

// artifactList is what `oversire artifact ls` asks for. ref is one artifact; with no ref it is a list.
type artifactList struct {
	ref, state string
	tickets    keyList
	limit      int
	all        bool
}

// words reads an id or a name, or a ticket key and a name, and refuses flags that do not go with them.
func (l *artifactList) words(pos []string, project, machine string) error {
	if len(pos) == 2 {
		if !ticketKeyRe.MatchString(pos[0]) {
			return errors.New("give a ticket key and a name, or one id or name")
		}
		l.tickets.keys = append(l.tickets.keys, pos[0])
		l.ref = pos[1]
	} else if len(pos) == 1 {
		if ticketKeyRe.MatchString(pos[0]) {
			l.tickets.keys = append(l.tickets.keys, pos[0])
		} else {
			l.ref = pos[0]
		}
	}
	if l.ref == "" && len(l.tickets.keys) == 0 && project == "" && l.state == "" && l.limit == 0 {
		// No filter: the daemon gives the 20 newest.
		l.limit = 20
	}
	if (l.ref == "" && machine != "") || (l.ref != "" && l.all) {
		return errors.New("--all lists the artifacts; --machine reads one artifact")
	}
	return nil
}

// showArtifact prints one artifact with its versions.
func (c *cli) showArtifact(ctx context.Context, d daemonClient, f *appFlags, ref string) error {
	det, err := d.ArtifactDetail(ctx, ref)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(det)
	}
	c.printArtifactRows([]artifact.ArtifactRow{det.Artifact}, false)
	if d := det.Artifact.Draft; d != nil {
		fmt.Fprintf(c.out, "DRAFT\t%s\t%d files\t%d bytes\t%s\n", det.Artifact.Name, d.Files, d.Bytes, d.At.Local().Format("2006-01-02 15:04"))
	}
	c.printArtifactVersions(det)
	return nil
}

// listArtifacts prints the artifacts that the filter keeps.
func (c *cli) listArtifacts(ctx context.Context, d daemonClient, f *appFlags, l artifactList) error {
	page, err := d.Artifacts(ctx, l.tickets.keys, *f.project, l.state, "", l.limit, l.all)
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	for _, m := range page.Machines {
		if m.Error != "" {
			fmt.Fprintf(c.stderr(), "%s: %s\n", m.Machine, m.Error)
		}
	}
	fmt.Fprintf(c.out, "%d artifacts\n", len(page.Artifacts))
	c.printArtifactRows(page.Artifacts, l.all)
	return nil
}

func (c *cli) printArtifactRows(rows []artifact.ArtifactRow, machines bool) {
	if len(rows) == 0 {
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	head := "ID\tNAME\tTICKETS\tTARGET\tSTATE\tVERSION\tUPDATED"
	if machines {
		head += "\tMACHINE"
	}
	fmt.Fprintln(tw, head)
	for _, r := range rows {
		state, version := "-", "-"
		if r.Copy != nil {
			state = string(r.Copy.State)
			if r.Copy.Reason != "" {
				state += " (" + r.Copy.Reason + ")"
			}
			version = strconv.Itoa(r.Copy.Version)
		}
		updated := r.UpdatedAt.Local().Format("2006-01-02 15:04")
		if machines {
			updated += "\t" + r.Machine
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Name, strings.Join(r.Tickets, ","), artifact.TargetTitle(r.Target), state, version, updated)
	}
	tw.Flush()
}

func (c *cli) printArtifactVersions(det artifact.ArtifactDetail) {
	if s := det.Artifact.Session; s != nil {
		fmt.Fprintln(c.out, sessionLine(*s))
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tAT\tBY\tFILES\tBYTES\tTIER\tLABEL\tLOCAL")
	for _, v := range det.Versions {
		label := cmp.Or(v.Label, "-")
		_, _ = fmt.Fprintf(tw, "v%d\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", v.N, v.At.Local().Format("2006-01-02 15:04"), v.By, v.Files, v.Bytes, v.Tier, label, v.Local)
	}
	tw.Flush()
}

// artifactOpen runs `oversire artifact open <id|name> [--local|--live]`. --live is an alias of
// --local: the stable link shows the newest state.
func (c *cli) artifactOpen(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("artifact open", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	local := fs.Bool("local", false, "open the stable This Mac link, which shows the newest state")
	live := fs.Bool("live", false, "an alias of --local")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) != 1 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	det, err := d.ArtifactDetail(ctx, pos[0])
	if err != nil {
		return artifactErr(err)
	}
	target := det.Artifact.Local
	if !*local && !*live && det.Artifact.Copy != nil && det.Artifact.Copy.URL != "" {
		target = det.Artifact.Copy.URL
	}
	if target == "" {
		return &exitError{1, fmt.Errorf("%s has no published copy of %s. Run: oversire artifact publish %s", artifactOf(det.Artifact), det.Artifact.Name, det.Artifact.ID)}
	}
	browse := c.browse
	if browse == nil {
		browse = func(u string) error { return openBrowser(ctx, u) }
	}
	if err := browse(target); err != nil {
		return &exitError{1, err}
	}
	fmt.Fprintf(c.out, "Opened %s v%d of %s: %s\n", det.Artifact.Name, det.Artifact.Latest, artifactOf(det.Artifact), target)
	return nil
}

// artifactPublish runs `oversire artifact publish <id|name>`.
func (c *cli) artifactPublish(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact publish")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	ans, err := d.ArtifactPublish(ctx, pos[0], f.agent())
	if err != nil {
		return artifactErr(err)
	}
	return c.artifactAnswer(ans, *f.json, "Published")
}

// artifactMove runs `oversire artifact move --project P --to T` or `oversire artifact move <id|name> --to T`.
func (c *cli) artifactMove(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact move")
	to := f.fs.String("to", "", "the new target: mac, claude:<name>")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || *to == "" || (len(pos) == 0) == (*f.project == "") || len(pos) > 1 {
		return f.usage(artifactUsage, err)
	}
	if _, _, err := settings.ParseArtifactTarget(*to); err != nil {
		return f.usage(artifactUsage, err)
	}
	in := artifact.ArtifactMove{To: *to, Project: *f.project}
	if len(pos) == 1 {
		in.ID = pos[0]
	}
	d, err := c.memberClient(f, *machine)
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
			_, _ = fmt.Fprintf(c.out, "moved %s v%d of %s to %s\n", a.Artifact.Name, a.Version, artifactOf(a.Artifact), artifact.TargetTitle(a.Artifact.Target))
		}
		for _, a := range res.Kept {
			_, _ = fmt.Fprintf(c.out, "kept %s v%d of %s: %s\n", a.Artifact.Name, a.Version, artifactOf(a.Artifact), a.Next.Reason)
		}
		_, _ = fmt.Fprintf(c.out, "%d moved, %d kept\n", len(res.Moved), len(res.Kept))
	}
	if len(res.Kept) > 0 {
		return &exitError{4, errSilent}
	}
	return nil
}

// artifactLink runs `oversire artifact link <id|name> --claude <slug|url> --version <v>`.
func (c *cli) artifactLink(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact link")
	claude := f.fs.String("claude", "", "the slug of the claude.ai artifact, or its URL")
	version := f.fs.String("version", "", "the version of the bundle that the publish used: v3 or 3")
	account := f.fs.String("account", "", "the name of the Claude account that published")
	bundle := f.fs.Bool("bundle", false, "the publish was one bundle file of a static copy")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || *version == "" {
		return f.usage(artifactUsage, err)
	}
	n, err := artifactVersion(*version)
	if err != nil {
		return f.usage(artifactUsage, err)
	}
	in := artifact.ArtifactLink{Claude: *claude, Version: n, Account: *account, Bundle: *bundle, Session: *f.session, Harness: *f.harness}
	if in.Session == "" {
		if s := c.env("CLAUDE_CODE_SESSION_ID"); s != "" {
			in.Session, in.Harness = s, "claude"
		}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	ans, err := d.ArtifactLink(ctx, pos[0], in)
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
	_, _ = fmt.Fprintf(c.out, "Linked %s v%d of %s: %s\n", ans.Artifact.Name, ans.Version, artifactOf(ans.Artifact), ans.Next.Link)
	return nil
}

// exportFormats are the formats of the --format flag of `oversire artifact export`.
var exportFormats = []string{"pdf", "png", "html", "md", "docx"} //nolint:gochecknoglobals // a constant table

// artifactExport runs `oversire artifact export <id|name> [--format F] [--version N|--draft] [--board PATH]
// [--paper letter|a4] [-o FILE] [--json]`. The daemon makes the file; the command writes it to -o, else to the
// current folder under the name of the answer.
func (c *cli) artifactExport(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact export")
	var in artifact.ArtifactExport
	format := f.fs.String("format", "", "the format of the file: pdf, png, html, md or docx; the default is the first format of the kind")
	f.fs.IntVar(&in.Version, "version", 0, "the saved version to export; the default is the latest")
	f.fs.BoolVar(&in.Draft, "draft", false, "export the draft folder")
	f.fs.StringVar(&in.Board, "board", "", "one board of a canvas, for png")
	f.fs.StringVar(&in.Paper, "paper", "", "the paper of a pdf: letter (the default) or a4")
	file := f.fs.String("o", "", "the file to write; the default is the name of the export in the current folder. - writes to stdout")
	pos, err := f.parse(args)
	in.Format = artifact.ArtifactExportFormat(*format)
	if err != nil || len(pos) != 1 || !goodExport(in) || (*file == "-" && *f.json) {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if in.Format == "" {
		if in.Format, err = d.exportFormat(ctx, pos[0]); err != nil {
			return err
		}
	}
	name, body, err := d.ArtifactExport(ctx, pos[0], in)
	if err != nil {
		return artifactErr(err)
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if *file == "-" {
		_, err = c.out.Write(data)
		return err
	}
	return c.saveExport(f, cmp.Or(*file, name, "artifact."+cmp.Or(*format, "pdf")), string(in.Format), data)
}

// goodExport says if the flags of an export go together.
func goodExport(in artifact.ArtifactExport) bool {
	switch {
	case in.Version != 0 && in.Draft:
		return false
	case in.Paper != "" && in.Paper != "letter" && in.Paper != "a4":
		return false
	}
	return in.Format == "" || slices.Contains(exportFormats, string(in.Format))
}

// exportFormat gives the first format of the kind of an artifact, as the Export control of the page takes it.
func (d daemonClient) exportFormat(ctx context.Context, ref string) (artifact.ArtifactExportFormat, error) {
	det, err := d.ArtifactDetail(ctx, ref)
	if err != nil {
		return "", artifactErr(err)
	}
	if len(det.ExportFormats) == 0 {
		return "", &exitError{2, fmt.Errorf("%s has no format of export.", artifactOf(det.Artifact))}
	}
	return det.ExportFormats[0], nil
}

// saveExport writes the file of an export and says where it is.
func (c *cli) saveExport(f *appFlags, path, format string, data []byte) error {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	shown := path
	if abs, err := filepath.Abs(path); err == nil {
		shown = abs
	}
	if *f.json {
		return c.ciJSON(struct {
			File   string `json:"file"`
			Bytes  int    `json:"bytes"`
			Format string `json:"format"`
		}{File: shown, Bytes: len(data), Format: format})
	}
	_, err := fmt.Fprintf(c.out, "Saved %s (%s, %d bytes)\n", shown, format, len(data))
	return err
}

// artifactVersion reads a version as a person gives it: v3 or 3.
func artifactVersion(s string) (int, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("the version %q is not a version: give v3 or 3", s)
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
	f := c.newAppFlags("artifact pending")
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
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.ID, it.Name, account, it.Next)
	}
	return tw.Flush()
}

// artifactPull runs `oversire artifact pull <link> [--ticket KEY]... [--name N] [--dir D]`.
func (c *cli) artifactPull(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact pull")
	name := f.fs.String("name", "", "the name of the artifact; the default is the slug of the page")
	dir := f.fs.String("dir", "", "the inbox folder where the agent saved the files of the page")
	tickets := &keyList{}
	f.fs.Var(tickets, "ticket", "a ticket to link; use the flag once for each ticket")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || (*dir != "" && !filepath.IsAbs(*dir)) {
		return f.usage(artifactUsage, err)
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	in := artifact.ArtifactPull{Link: pos[0], Name: *name, Tickets: tickets.keys, Dir: *dir, Caller: c.linkCaller()}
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
		_, _ = fmt.Fprintf(c.stderr(), "Pulled %s v%d of %s. Target: %s.\n", ans.Artifact.Name, ans.Version, artifactOf(ans.Artifact), artifact.TargetTitle(ans.Artifact.Target))
	}
	c.printLinkNote(ans.SessionLink, ans.Artifact.ID)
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

// artifactShared runs `oversire artifact shared <id|name>`. A person runs it; the daemon
// answers 403 to an agent.
func (c *cli) artifactShared(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact shared")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	row, err := d.ArtifactShared(ctx, pos[0], f.agent())
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(row)
	}
	version := 0
	if row.Copy != nil {
		version = row.Copy.Version
	}
	_, _ = fmt.Fprintf(c.out, "Shared %s v%d of %s on %s.\n", row.Name, version, artifactOf(row), artifact.TargetTitle(row.Target))
	return nil
}

// artifactShare runs `oversire artifact share <new|ls|revoke>`: the share links of an artifact
// on the tailnet of this Mac. share is not the Claude page mark of shared.
func (c *cli) artifactShare(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	switch args[0] {
	case "new":
		return c.artifactShareNew(ctx, args[1:])
	case "ls":
		return c.artifactShareLs(ctx, args[1:])
	case "revoke":
		return c.artifactShareRevoke(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown artifact share command %q\n%s", args[0], artifactUsage)}
}

// artifactShareNew runs `oversire artifact share new <id|name> [--version N] [--label L] [--reuse] [--machine M] [--json]`.
// It prints the link of the share.
func (c *cli) artifactShareNew(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact share new")
	version := f.fs.Int("version", 0, "the saved version to share; the default is the latest")
	label := f.fs.String("label", "", "a name for the share")
	reuse := f.fs.Bool("reuse", false, "give the active share of the same scope and version in place of a new one")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || *version < 0 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	share, err := d.ArtifactShareNew(ctx, pos[0], artifact.ArtifactShareNew{Version: *version, Label: *label, Reuse: *reuse})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(share)
	}
	_, err = fmt.Fprintln(c.out, share.URL)
	return err
}

// artifactShareLs runs `oversire artifact share ls <id|name> [--machine M] [--json]`: the shares of the
// artifact with the revoked ones, in a table.
func (c *cli) artifactShareLs(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact share ls")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	page, err := d.ArtifactShares(ctx, pos[0])
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	fmt.Fprintf(c.out, "%d share(s) of %s\n", len(page.Shares), pos[0])
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSCOPE\tVERSION\tSTATE\tURL")
	for _, s := range page.Shares {
		state, version := "active", "latest"
		if s.RevokedAt != nil {
			state = "revoked"
		}
		if s.Version != 0 {
			version = "v" + strconv.Itoa(s.Version)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.ID, s.Scope, version, state, s.URL)
	}
	return tw.Flush()
}

// artifactShareRevoke runs `oversire artifact share revoke <id|name> <share> [--machine M] [--json]`: the
// share ends, and its link stops at the next load.
func (c *cli) artifactShareRevoke(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact share revoke")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	share, err := d.ArtifactShareRevoke(ctx, pos[0], pos[1])
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(share)
	}
	_, err = fmt.Fprintf(c.out, "Revoked %s (%s).\n", share.ID, share.URL)
	return err
}

// artifactTickets runs `oversire artifact tickets <id|name> [--add KEY]... [--remove KEY]...`.
func (c *cli) artifactTickets(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact tickets")
	add := &keyList{}
	remove := &keyList{}
	f.fs.Var(add, "add", "a ticket to link; use the flag once for each ticket")
	f.fs.Var(remove, "remove", "a ticket to unlink; use the flag once for each ticket")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || (len(add.keys) == 0 && len(remove.keys) == 0) {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	row, err := d.ArtifactTickets(ctx, pos[0], artifact.ArtifactTickets{Add: add.keys, Remove: remove.keys})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(row)
	}
	fmt.Fprintf(c.out, "%s now links to %s\n", row.Name, strings.Join(row.Tickets, ", "))
	return nil
}

// artifactComment runs `oversire artifact comment <ls|add|reply|resolve>`.
func (c *cli) artifactComment(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	switch args[0] {
	case "ls":
		return c.artifactCommentLs(ctx, args[1:])
	case "add":
		return c.artifactCommentAdd(ctx, args[1:])
	case "reply":
		return c.artifactCommentReply(ctx, args[1:])
	case "resolve":
		return c.artifactCommentResolve(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown artifact comment command %q\n%s", args[0], artifactUsage)}
}

// commentStates are the states that `comment ls --state` takes.
var commentStates = []string{"pending", "open", "addressed", "resolved"} //nolint:gochecknoglobals // a constant table

// artifactCommentLs runs `oversire artifact comment ls <id|name> [--state S] [--version N] [--in vN] [--json]`: each thread
// of the artifact on a line, and each reply under its thread. --version keeps the threads that start at that version.
// --in takes the version of the anchor status; with no --in, it is the latest version.
func (c *cli) artifactCommentLs(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact comment ls")
	state := f.fs.String("state", "", "the state of the comments: pending, open, addressed or resolved")
	version := f.fs.Int("version", 0, "one saved version; the default is each version")
	in := f.fs.String("in", "", "the saved version of the anchor status of each thread: v5 or 5; the default is the latest")
	pos, err := f.parse(args)
	n := 0
	if err == nil && *in != "" {
		n, err = artifactVersion(*in)
	}
	if err != nil || len(pos) != 1 || (*state != "" && !slices.Contains(commentStates, *state)) || *version < 0 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	page, err := d.ArtifactComments(ctx, pos[0], *state, *version, n)
	if err != nil {
		return artifactErr(err)
	}
	// With no --in, the daemon used the latest version. Each match names that version.
	for _, com := range page.Comments {
		if m := com.Match; m != nil && m.Version > n {
			n = m.Version
		}
	}
	if *f.json {
		return c.ciJSON(page)
	}
	return c.printComments(page.Comments, n)
}

// printComments prints each thread with its replies. in is the version of the anchor status.
func (c *cli) printComments(comments []artifacts.Comment, in int) error {
	if len(comments) == 0 {
		_, err := fmt.Fprintln(c.out, "No comments.")
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tVERSION\tANCHOR\tPLACE\tAUTHOR\tTEXT")
	for _, root := range comments {
		if root.ParentID == "" {
			fmt.Fprintf(tw, "%s\t%s\tfrom v%d\t%s\t%s\t%s\t%s\n", root.ID, root.State, root.Version, anchorStatus(root, in), commentPlace(root.Anchor), root.Author, commentLine(root.Text))
		}
		for _, reply := range comments {
			if reply.ParentID == root.ID {
				fmt.Fprintf(tw, "  %s\t%s\t\t\t\t%s\t%s\n", reply.ID, reply.State, reply.Author, commentLine(reply.Text))
			}
		}
	}
	return tw.Flush()
}

// anchorStatus says where the anchor of a thread is in version in, from the match that the daemon stored: same,
// changed with its changes, not in vN, or checking while a page must find the place. A thread with no match is same
// at its own version, checking before in, and later after in. With no match and no version, it says nothing.
func anchorStatus(com artifacts.Comment, in int) string {
	if m := com.Match; m != nil {
		in = m.Version
		switch m.Status {
		case artifacts.AnchorChanged:
			return string(m.Status) + " (" + strings.Join(m.Changes, ", ") + ")"
		case artifacts.AnchorMissing:
			return fmt.Sprintf("not in v%d", in)
		case artifacts.AnchorPending:
			return "checking"
		}
		return "same"
	}
	switch {
	case in == 0:
		return ""
	case com.Version > in:
		return "later"
	case com.Version < in:
		return "checking"
	}
	return "same"
}

// commentLine gives the first line of the text of a comment, cut at 80 characters.
func commentLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return app.ClipWithEllipsis(line, 80)
}

// commentPlace names the place of an anchor for a person, as the tray does.
func commentPlace(a artifacts.Anchor) string {
	switch {
	case a.Quote != "":
		return "Text · “" + a.Quote + "”"
	case a.Element != nil:
		if a.Element.Text != "" {
			return fmt.Sprintf("Element · %s “%s”", cmp.Or(a.Element.Tag, a.Element.OID), a.Element.Text)
		}
		return "Element · " + cmp.Or(a.Element.Tag, a.Element.OID, a.Element.ID)
	case a.Block != "":
		return "Block · " + a.Block
	case a.Board != "":
		return "Board · " + a.Board
	}
	return "Comment"
}

// artifactCommentAdd runs `oversire artifact comment add <id|name> --oid O "<text>" [--version N] [--json]`. An
// agent writes an open comment; a person writes a pending one.
func (c *cli) artifactCommentAdd(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact comment add")
	version := f.fs.Int("version", 0, "the saved version of the comment; the default is the latest")
	oid := f.fs.String("oid", "", "the data-oid of the element that the comment is on")
	board := f.fs.String("board", "", "a board of a canvas, in place of --oid")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 || *version < 0 || (*oid == "") == (*board == "") {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.agent = f.agent()
	com, err := d.ArtifactCommentAdd(ctx, pos[0], artifact.ArtifactCommentNew{Version: *version, Board: *board, OID: *oid, Text: pos[1]})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(com)
	}
	_, err = fmt.Fprintf(c.out, "Added %s (%s) on %s v%d.\n", com.ID, com.State, com.ArtifactID, com.Version)
	return err
}

// artifactCommentReply runs `oversire artifact comment reply <c> "<text>" [--addressed vN] [--json]`: the answer of
// the agent to the thread c. --addressed takes v5 or 5.
func (c *cli) artifactCommentReply(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact comment reply")
	addressed := f.fs.String("addressed", "", "the version with the change that the answer names: v5 or 5")
	pos, err := f.parse(args)
	n := 0
	if err == nil && *addressed != "" {
		n, err = artifactVersion(*addressed)
	}
	if err != nil || len(pos) != 2 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.agent = f.agent()
	com, err := d.ArtifactCommentReply(ctx, pos[0], artifact.ArtifactCommentReply{Text: pos[1], Addressed: n})
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(com)
	}
	line := fmt.Sprintf("Answered %s with %s", com.ParentID, com.ID)
	if n > 0 {
		line += fmt.Sprintf(" (addressed in v%d)", n)
	}
	_, err = fmt.Fprintln(c.out, line+".")
	return err
}

// artifactCommentResolve runs `oversire artifact comment resolve <c> [--json]`. Only a person resolves a thread: the
// daemon answers 403 to an agent, and the command exits 1.
func (c *cli) artifactCommentResolve(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact comment resolve")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.agent = f.agent()
	com, err := d.ArtifactCommentResolve(ctx, pos[0])
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(com)
	}
	_, err = fmt.Fprintf(c.out, "Resolved %s on %s v%d.\n", com.ID, com.ArtifactID, com.Version)
	return err
}

// artifactSession runs `oversire artifact session <id|name> [--here | --set S | --clear] [--machine M] [--json]`.
// With no flag it shows the link of the artifact. --here links the agent session that runs the
// command, --set the session of an id, and --clear removes the link.
func (c *cli) artifactSession(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact session")
	here := f.fs.Bool("here", false, "link the agent session that runs this command")
	set := f.fs.String("set", "", "the id of the session to link: an id of the session book, or a harness session id")
	clear := f.fs.Bool("clear", false, "remove the link")
	machine := machineFlag(f)
	pos, err := f.parse(args)
	targets := 0
	for _, on := range []bool{*here, *set != "", *clear} {
		if on {
			targets++
		}
	}
	if err != nil || len(pos) != 1 || targets > 1 {
		return f.usage(artifactUsage, err)
	}
	in := artifact.ArtifactSessionSet{Session: *set, Clear: *clear}
	if *here {
		if in.Here = c.linkCaller(); in.Here == nil {
			return &exitError{2, errors.New("Run --here in an agent session, or use --set.")}
		}
	}
	d, err := c.memberClient(f, *machine)
	if err != nil {
		return err
	}
	d.agent = f.agent()
	var page artifact.ArtifactSessionPage
	if targets == 1 {
		page, err = d.SetArtifactSession(ctx, pos[0], in)
	} else {
		page, err = d.ArtifactSession(ctx, pos[0])
	}
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	c.printSessionPage(page)
	return nil
}

// printSessionPage prints the link of an artifact, the closed links before it, and the running
// sessions that a person can pick.
func (c *cli) printSessionPage(page artifact.ArtifactSessionPage) {
	fmt.Fprintln(c.out, sessionLine(page.Link))
	if len(page.History) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "LINKED AT\tUNTIL\tBY\tCAUSE\tVERSION\tSESSION")
		for _, h := range page.History {
			until := "-"
			if h.Until != nil {
				until = h.Until.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\tv%d\t%s\n", h.LinkedAt.Local().Format("2006-01-02 15:04"), until, h.By, h.Cause, h.Version, sessionLabel(h.Session))
		}
		tw.Flush()
	}
	if len(page.Sessions) == 0 {
		return
	}
	fmt.Fprintf(c.out, "%d running session(s); link one with --set <id>\n", len(page.Sessions))
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tHARNESS\tTITLE\tFOLDER")
	for _, s := range page.Sessions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.ID, s.Harness, s.Title, s.Folder)
	}
	tw.Flush()
}

// sessionLine gives the line of the link of an artifact: the state words of the chip, the
// session, and the reason when the link is not live.
func sessionLine(l artifact.ArtifactSessionLink) string {
	line := "Not linked"
	if l.State == artifact.ArtifactSessionBroken {
		line = "Link broken"
	} else if l.State != artifact.ArtifactSessionNone {
		line = "Linked · " + string(l.State)
	}
	if l.Session != nil {
		line += " · " + sessionLabel(*l.Session)
	}
	if l.Reason != "" {
		line += " · " + l.Reason
	}
	return "SESSION " + line
}

// sessionLabel names a session for a person: its harness and its title, else its id.
func sessionLabel(s artifact.ArtifactSession) string {
	if s.Title == "" {
		return cmp.Or(s.Harness, s.Runtime, "session") + " " + s.ID
	}
	return s.Harness + " “" + s.Title + "”"
}

// ArtifactNew posts POST /v1/artifacts.
func (d daemonClient) ArtifactNew(ctx context.Context, in artifact.ArtifactNew) (artifact.ArtifactCreated, error) {
	var out artifact.ArtifactCreated
	err := d.call(ctx, http.MethodPost, "/v1/artifacts", in, &out)
	return out, err
}

// ArtifactPut posts POST /v1/artifacts/put.
func (d daemonClient) ArtifactPut(ctx context.Context, in artifact.ArtifactPut) (artifact.ArtifactAnswer, error) {
	var ans artifact.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/put", in, &ans)
	return ans, err
}

// Artifacts gets GET /v1/artifacts. A ticket, a project, a state and a kind filter the rows; empty takes
// all. limit 0 takes the default of the daemon.
func (d daemonClient) Artifacts(ctx context.Context, tickets []string, project, state, kind string, limit int, all bool) (artifact.ArtifactsPage, error) {
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	for _, k := range tickets {
		q.Add("ticket", k)
	}
	if project != "" {
		q.Set("project", project)
	}
	if state != "" {
		q.Set("state", state)
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/artifacts"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var page artifact.ArtifactsPage
	err := d.call(ctx, http.MethodGet, path, nil, &page)
	return page, err
}

// ArtifactDetail gets GET /v1/artifacts/{id}. ref is an id or a unique name.
func (d daemonClient) ArtifactDetail(ctx context.Context, ref string) (artifact.ArtifactDetail, error) {
	var det artifact.ArtifactDetail
	err := d.call(ctx, http.MethodGet, d.on("/v1/artifacts/"+url.PathEscape(ref)), nil, &det)
	return det, err
}

// ArtifactPublish posts POST /v1/artifacts/{id}/publish.
func (d daemonClient) ArtifactPublish(ctx context.Context, ref, agent string) (artifact.ArtifactAnswer, error) {
	var ans artifact.ArtifactAnswer
	d.agent = agent
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/publish"), nil, &ans)
	return ans, err
}

// ArtifactSnapshot posts POST /v1/artifacts/{id}/snapshot.
func (d daemonClient) ArtifactSnapshot(ctx context.Context, ref, agent string) (artifact.ArtifactAnswer, error) {
	var ans artifact.ArtifactAnswer
	d.agent = agent
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/snapshot", nil, &ans)
	return ans, err
}

// ArtifactMove posts POST /v1/artifacts/move.
func (d daemonClient) ArtifactMove(ctx context.Context, in artifact.ArtifactMove) (artifact.ArtifactMoveResult, error) {
	var res artifact.ArtifactMoveResult
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/move"), in, &res)
	return res, err
}

// ArtifactLink posts POST /v1/artifacts/{id}/link.
func (d daemonClient) ArtifactLink(ctx context.Context, ref string, in artifact.ArtifactLink) (artifact.ArtifactAnswer, error) {
	var ans artifact.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/link", in, &ans)
	return ans, err
}

// ArtifactPending gets GET /v1/artifacts/pending?session=<session>.
func (d daemonClient) ArtifactPending(ctx context.Context, session string) (artifact.ArtifactPending, error) {
	var p artifact.ArtifactPending
	path := "/v1/artifacts/pending"
	if session != "" {
		path += "?session=" + url.QueryEscape(session)
	}
	err := d.call(ctx, http.MethodGet, path, nil, &p)
	return p, err
}

// ArtifactPull posts POST /v1/artifacts/pull.
func (d daemonClient) ArtifactPull(ctx context.Context, in artifact.ArtifactPull) (artifact.ArtifactAnswer, error) {
	var ans artifact.ArtifactAnswer
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/pull", in, &ans)
	return ans, err
}

// ArtifactExport posts POST /v1/artifacts/{id}/export. It gives the name of the file from the answer and its
// bytes; the caller closes the body. The daemon renders the file, so the call has more time than a call of the API.
func (d daemonClient) ArtifactExport(ctx context.Context, ref string, in artifact.ArtifactExport) (string, io.ReadCloser, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return "", nil, err
	}
	resp, err := d.held(3*time.Minute).do(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/export", b)
	if err != nil {
		return "", nil, d.noAnswer()
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return "", nil, d.statusError(resp, data)
	}
	return exportFileName(resp.Header.Get("Content-Disposition")), resp.Body, nil
}

// held gives the client with a longer timeout, for a call that the daemon holds: a render, or the wait of a crop.
func (d daemonClient) held(timeout time.Duration) daemonClient {
	if d.http != nil {
		hc := *d.http
		hc.Timeout = timeout
		d.http = &hc
	}
	return d
}

// exportFileName reads the file name of the Content-Disposition of an export: attachment; filename="<name>".
func exportFileName(h string) string {
	_, params, err := mime.ParseMediaType(h)
	if err != nil {
		return ""
	}
	return params["filename"]
}

// ArtifactShared posts POST /v1/artifacts/{id}/shared.
func (d daemonClient) ArtifactShared(ctx context.Context, ref, agent string) (artifact.ArtifactRow, error) {
	var row artifact.ArtifactRow
	d.agent = agent
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/shared"), nil, &row)
	return row, err
}

// ArtifactTickets posts POST /v1/artifacts/{id}/tickets.
func (d daemonClient) ArtifactTickets(ctx context.Context, ref string, in artifact.ArtifactTickets) (artifact.ArtifactRow, error) {
	var row artifact.ArtifactRow
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/tickets", in, &row)
	return row, err
}

// ArtifactSession gets GET /v1/artifacts/{id}/session: the link of the artifact, its history
// and the sessions that a person can pick.
func (d daemonClient) ArtifactSession(ctx context.Context, ref string) (artifact.ArtifactSessionPage, error) {
	var page artifact.ArtifactSessionPage
	err := d.call(ctx, http.MethodGet, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/session"), nil, &page)
	return page, err
}

// SetArtifactSession posts POST /v1/artifacts/{id}/session: it links the artifact to a session,
// or clears the link.
func (d daemonClient) SetArtifactSession(ctx context.Context, ref string, in artifact.ArtifactSessionSet) (artifact.ArtifactSessionPage, error) {
	var page artifact.ArtifactSessionPage
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/session"), in, &page)
	return page, err
}

// ArtifactComments gets GET /v1/artifacts/{id}/comments. A state and a version filter the comments; empty takes all.
// in names the version of the anchor status of each thread; 0 is the latest version on the daemon.
func (d daemonClient) ArtifactComments(ctx context.Context, ref, state string, version, in int) (artifacts.CommentsListResult, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	if in > 0 {
		q.Set("in", strconv.Itoa(in))
	}
	path := "/v1/artifacts/" + url.PathEscape(ref) + "/comments"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out artifacts.CommentsListResult
	err := d.call(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// ArtifactCommentAdd posts POST /v1/artifacts/{id}/comments.
func (d daemonClient) ArtifactCommentAdd(ctx context.Context, ref string, in artifact.ArtifactCommentNew) (artifacts.Comment, error) {
	var com artifacts.Comment
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/comments", in, &com)
	return com, err
}

// ArtifactCommentReply posts POST /v1/artifact-comments/{comment}/reply.
func (d daemonClient) ArtifactCommentReply(ctx context.Context, comment string, in artifact.ArtifactCommentReply) (artifacts.Comment, error) {
	var com artifacts.Comment
	err := d.call(ctx, http.MethodPost, "/v1/artifact-comments/"+url.PathEscape(comment)+"/reply", in, &com)
	return com, err
}

// ArtifactCommentResolve posts POST /v1/artifact-comments/{comment}/resolve.
func (d daemonClient) ArtifactCommentResolve(ctx context.Context, comment string) (artifacts.Comment, error) {
	var com artifacts.Comment
	err := d.call(ctx, http.MethodPost, "/v1/artifact-comments/"+url.PathEscape(comment)+"/resolve", nil, &com)
	return com, err
}

// ArtifactInstall posts POST /v1/artifacts/{id}/systems. id and in.System are ids.
func (d daemonClient) ArtifactInstall(ctx context.Context, id string, in artifact.ArtifactInstall) (artifact.ArtifactRow, error) {
	var row artifact.ArtifactRow
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(id)+"/systems", in, &row)
	return row, err
}

// ArtifactShareNew posts POST /v1/artifacts/{id}/shares: a new share link, or the active one
// that reuse gives.
func (d daemonClient) ArtifactShareNew(ctx context.Context, ref string, in artifact.ArtifactShareNew) (artifact.ArtifactShare, error) {
	var out artifact.ArtifactShare
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/shares"), in, &out)
	return out, err
}

// ArtifactShares gets GET /v1/artifacts/{id}/shares.
func (d daemonClient) ArtifactShares(ctx context.Context, ref string) (artifact.ArtifactSharesPage, error) {
	var out artifact.ArtifactSharesPage
	err := d.call(ctx, http.MethodGet, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/shares"), nil, &out)
	return out, err
}

// ArtifactShareRevoke posts POST /v1/artifacts/{id}/shares/{share}/revoke.
func (d daemonClient) ArtifactShareRevoke(ctx context.Context, ref, id string) (artifact.ArtifactShare, error) {
	var out artifact.ArtifactShare
	err := d.call(ctx, http.MethodPost, d.on("/v1/artifacts/"+url.PathEscape(ref)+"/shares/"+url.PathEscape(id)+"/revoke"), nil, &out)
	return out, err
}

// ArtifactSettings gets GET /v1/artifact-settings.
func (d daemonClient) ArtifactSettings(ctx context.Context) (artifact.ArtifactSettings, error) {
	var out artifact.ArtifactSettings
	err := d.call(ctx, http.MethodGet, "/v1/artifact-settings", nil, &out)
	return out, err
}

// SetArtifactSettings puts PUT /v1/artifact-settings.
func (d daemonClient) SetArtifactSettings(ctx context.Context, in artifact.ArtifactSettings) (artifact.ArtifactSettings, error) {
	var out artifact.ArtifactSettings
	err := d.call(ctx, http.MethodPut, "/v1/artifact-settings", in, &out)
	return out, err
}

// ArtifactFeedbackWait posts POST /v1/artifacts/{id}/feedback/wait. The daemon holds the call for the max of in,
// 25 s at most.
func (d daemonClient) ArtifactFeedbackWait(ctx context.Context, ref string, in artifact.ArtifactFeedbackWait) (artifact.ArtifactFeedbackPage, error) {
	var page artifact.ArtifactFeedbackPage
	err := d.call(ctx, http.MethodPost, "/v1/artifacts/"+url.PathEscape(ref)+"/feedback/wait", in, &page)
	return page, err
}

// ArtifactFeedbackShow gets GET /v1/artifact-feedback/{batch}: one batch with its message and the ids of its
// comments.
func (d daemonClient) ArtifactFeedbackShow(ctx context.Context, batch string) (artifact.ArtifactFeedbackPage, error) {
	var page artifact.ArtifactFeedbackPage
	err := d.call(ctx, http.MethodGet, "/v1/artifact-feedback/"+url.PathEscape(batch), nil, &page)
	return page, err
}

// ArtifactCrop gets GET /v1/artifact-comments/{comment}/crop?wait=<wait>: the PNG of the crop of the comment. The
// daemon holds the call while the crop is in the queue, for the wait at most. A 503 says that the crop is still in
// the queue. A 404 says that the comment has no crop.
func (d daemonClient) ArtifactCrop(ctx context.Context, comment, wait string) ([]byte, error) {
	resp, err := d.held(2*time.Minute).do(ctx, http.MethodGet, "/v1/artifact-comments/"+url.PathEscape(comment)+"/crop?wait="+wait, nil)
	if err != nil {
		return nil, d.noAnswer()
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, d.statusError(resp, data)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// ArtifactFeedbackOpen gets GET /v1/artifact-feedback?open=1: each batch that has open comments, oldest first.
func (d daemonClient) ArtifactFeedbackOpen(ctx context.Context) (artifact.ArtifactFeedbackPage, error) {
	var page artifact.ArtifactFeedbackPage
	err := d.call(ctx, http.MethodGet, "/v1/artifact-feedback?open=1", nil, &page)
	return page, err
}
