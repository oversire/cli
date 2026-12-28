package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/orders"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/tracker/groom"
)

const ticketUsage = `Usage:
  oversire ticket skill [new|epic|plan|work|delegate|ship|run|done|groom|sweep|autopilot|spec]
                                                          print the body of the oversire agent skill
  oversire ticket skill --install|--refresh [--harness claude,codex]
                                                          install the skill file, or update the installed files
  oversire ticket new|work <KEY> [--session ID] [--harness H]
                                                          bind this session to a ticket (work prints the earlier sessions);
                                                          also give this Orca or OverSire session the start key work:<KEY> on the local daemon
  oversire ticket plan <KEY>... [--session ID] [--harness H]
                                                          bind this session to one ticket or a batch (at most 20);
                                                          one ticket also gives the start key work:<KEY> on the local daemon
  oversire ticket groom <PROJECT> [--session ID]
                                                          check the Groom key of the project and list the busy items
  oversire ticket applied groom|sweep --file F [--project P] [--session ID]
                                                          write the event rows of the applied changes
  oversire ticket sweep [KEY...] [--project P] [--root DIR] [--stale DAYS] [--json] [--session ID]
                                                          the facts of the started tickets: sessions, review, worktree group, base commits
  oversire ticket stop <SESSION> [--session ID] [--force]
                                                          end a daemon session of a finished ticket
  oversire ticket done [KEY] [--session ID] [--harness H] [--out DIR]
                                                          pack the transcript of this session for the ticket
`

// ticketCLI makes no config folder and runs no migration: the skill calls it each time it loads.
func ticketCLI() *cli {
	home, _ := os.UserHomeDir()
	wd, _ := os.Getwd()
	c := &cli{out: os.Stdout, home: home, wd: wd, local: true}
	if dir, err := config.Dir(); err == nil {
		c.paths = config.Paths{Dir: dir}
	}
	return c
}

func (c *cli) ledger() *sessionbook.Ledger { return ticketLedger(c.paths) }

// ticketLedger keeps the sessions that worked on each item.
func ticketLedger(paths config.Paths) *sessionbook.Ledger {
	return sessionbook.NewLedger(filepath.Join(paths.Dir, "tickets"))
}

func (c *cli) machine() string {
	if c.paths.Dir != "" {
		if cfg, ok, err := c.paths.LoadConfig(); err == nil && ok {
			return cfg.Machine()
		}
	}
	return config.ShortHost()
}

// ticketCall is the flags and the words of one `oversire ticket` command.
type ticketCall struct {
	sub                                        string
	fs                                         *flag.FlagSet
	session, harness, out, file, project, root string
	install, refresh, asJSON, force            bool
	stale                                      int
}

// ticketArgs parses the flags of each ticket command. With no --harness, only --install takes no harness.
func (c *cli) ticketArgs(args []string) (*ticketCall, error) {
	t := &ticketCall{sub: args[0], fs: flag.NewFlagSet("ticket "+args[0], flag.ContinueOnError)}
	t.fs.SetOutput(io.Discard)
	t.fs.StringVar(&t.session, "session", c.agentSession().id, "the harness session id")
	t.fs.StringVar(&t.harness, "harness", "", "the harness, or a comma-separated list for --install")
	t.fs.BoolVar(&t.install, "install", false, "install the skill file")
	t.fs.BoolVar(&t.refresh, "refresh", false, "update the installed skill files")
	t.fs.StringVar(&t.out, "out", "", "the folder for the transcript files")
	t.fs.StringVar(&t.file, "file", "", "the JSON file of the applied lines")
	t.fs.StringVar(&t.project, "project", "", "the project identifier")
	t.fs.StringVar(&t.root, "root", "", "the workspace root")
	t.fs.IntVar(&t.stale, "stale", 7, "the days with no work before a ticket is stalled")
	t.fs.BoolVar(&t.asJSON, "json", false, "print JSON")
	t.fs.BoolVar(&t.force, "force", false, "stop the session even when it is the session of the caller")
	if err := t.fs.Parse(interleave(args[1:])); err != nil {
		return nil, &exitError{2, fmt.Errorf("%w\n\n%s", err, ticketUsage)}
	}
	if t.harness == "" && !t.install {
		t.harness = cmp.Or(c.agentSession().harness, digest.Claude)
	}
	return t, nil
}

// ticket runs `oversire ticket <skill|new|plan|work|done>`.
func (c *cli) ticket(args []string) error {
	if len(args) == 0 {
		return &exitError{2, fmt.Errorf("a ticket command is missing\n\n%s", ticketUsage)}
	}
	t, err := c.ticketArgs(args)
	if err != nil {
		return err
	}
	switch t.sub {
	case "skill":
		return c.ticketSkillCommand(t)
	case "new", "plan", "work":
		return c.ticketKeys(t)
	case "groom":
		if t.fs.NArg() != 1 {
			return &exitError{2, fmt.Errorf("a project identifier is missing\n\n%s", ticketUsage)}
		}
		return c.ticketGroom(context.Background(), t.fs.Arg(0), t.session)
	case "applied":
		if t.fs.NArg() != 1 || t.file == "" {
			return &exitError{2, fmt.Errorf("give groom or sweep, and --file\n\n%s", ticketUsage)}
		}
		return c.ticketApplied(context.Background(), t.fs.Arg(0), t.file, t.project, t.harness, t.session)
	case "sweep":
		return c.ticketSweep(context.Background(), t.fs.Args(), t.project, t.root, t.stale, t.asJSON, t.session)
	case "stop":
		if t.fs.NArg() != 1 {
			return &exitError{2, fmt.Errorf("a session id is missing\n\n%s", ticketUsage)}
		}
		return c.ticketStop(context.Background(), t.fs.Arg(0), t.session, t.force)
	case "done":
		if t.fs.NArg() > 1 {
			return &exitError{2, errors.New(ticketUsage)}
		}
		return c.ticketDone(t.fs.Arg(0), t.harness, t.session, t.out)
	}
	return &exitError{2, fmt.Errorf("unknown ticket command %q\n\n%s", t.sub, ticketUsage)}
}

// ticketSkillCommand runs `oversire ticket skill`.
func (c *cli) ticketSkillCommand(t *ticketCall) error {
	switch {
	case t.install:
		return c.ticketInstall(t.harness)
	case t.refresh:
		return c.ticketRefresh(false)
	}
	if t.fs.NArg() > 1 {
		return &exitError{2, errors.New(ticketUsage)}
	}
	verb := t.fs.Arg(0)
	if verb == "" {
		_ = c.ticketRefresh(true)
	}
	return c.ticketSkill(context.Background(), verb, t.harness, t.session)
}

// ticketKeys runs `oversire ticket new|plan|work`.
func (c *cli) ticketKeys(t *ticketCall) error {
	if t.fs.NArg() == 0 {
		return &exitError{2, fmt.Errorf("a ticket key is missing\n\n%s", ticketUsage)}
	}
	if t.sub != "plan" && t.fs.NArg() != 1 {
		return &exitError{2, fmt.Errorf("%s takes exactly one ticket key\n\n%s", t.sub, ticketUsage)}
	}
	return c.ticketBind(context.Background(), t.sub, t.fs.Args(), t.harness, t.session)
}

// interleave moves the flags before the arguments, so that `work KEY --session X` parses.
func interleave(args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			rest = append(rest, a)
			continue
		}
		flags = append(flags, a)
		if !strings.Contains(a, "=") && i+1 < len(args) && takesValue(a) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return append(flags, rest...)
}

func takesValue(flag string) bool {
	switch strings.TrimLeft(flag, "-") {
	case "session", "harness", "out", "file", "project", "root", "stale", "timeout", "machine":
		return true
	}
	return false
}

func (c *cli) ticketSkill(ctx context.Context, verb, harness, session string) error {
	items, _ := c.ledger().Items(session)
	body, err := ticket.NewSkill().Body(verb, ticket.Context{
		Version: version, Machine: c.machine(), Cwd: c.wd, Session: session, Harness: harness, Items: items,
		Review: c.skillReview(ctx, items),
	})
	if err != nil {
		return &exitError{2, err}
	}
	_, err = fmt.Fprint(c.out, body)
	return err
}

// skillReviewWait is the longest wait for the app when the skill loads.
const skillReviewWait = 5 * time.Second

// skillReview asks the app how the project of this folder reviews code. A failure gives the unknown line.
func (c *cli) skillReview(ctx context.Context, items []string) ticket.SkillReview {
	wd, err := c.workdir()
	if err != nil {
		return ticket.SkillReview{Mode: "unknown", Line: ticket.UnknownReviewLine}
	}
	key := ""
	if len(items) > 0 {
		key = items[0]
	}
	ctx, cancel := context.WithTimeout(ctx, skillReviewWait)
	defer cancel()
	r := c.reviewMode(ctx, c.newAppFlags("ticket skill"), key, wd)
	if r.Effective == "unknown" {
		return ticket.SkillReview{Mode: "unknown", Line: ticket.UnknownReviewLine}
	}
	sr := ticket.SkillReview{Mode: r.Effective, Line: r.Line, Merge: r.Merge, ShipMerges: r.ShipMerges, Cleanup: r.Cleanup}
	if len(r.Repos) == 1 {
		sr.Base = r.Repos[0].Base
		if sr.Base == "" {
			sr.Base = r.Repos[0].GithubDefault
		}
	}
	return sr
}

func (c *cli) ticketInstall(harnesses string) error {
	var names []string
	for _, n := range strings.Split(harnesses, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	done, err := ticket.NewInstaller(c.home).Install(names...)
	c.printInstalled(done)
	return err
}

// ticketRefresh updates old skill files. Quiet: the skill body must stay clean, so it prints nothing.
func (c *cli) ticketRefresh(quiet bool) error {
	done, err := ticket.NewInstaller(c.home).Refresh()
	if !quiet {
		c.printInstalled(done)
	}
	return err
}

func (c *cli) printInstalled(done []ticket.Installed) {
	for _, d := range done {
		state := "up to date"
		if d.Changed {
			state = "written"
		}
		fmt.Fprintf(c.out, "%-7s %s (%s)\n", d.Harness, d.Path, state)
	}
}

// maxPlanKeys caps a batch plan.
const maxPlanKeys = 20

func (c *cli) ticketBind(ctx context.Context, role string, keys []string, harness, session string) error {
	var norm []string
	for _, k := range keys {
		k, err := sessionbook.NormalKey(k)
		if err != nil {
			return &exitError{2, err}
		}
		if !slices.Contains(norm, k) {
			norm = append(norm, k)
		}
	}
	if len(norm) > maxPlanKeys {
		return &exitError{2, fmt.Errorf("Plan at most %d tickets in one batch.", maxPlanKeys)}
	}
	l := c.ledger()
	earlier := make([][]sessionbook.TicketSession, len(norm))
	for i, k := range norm {
		var err error
		if earlier[i], err = l.Sessions(k); err != nil {
			return err
		}
	}
	for _, key := range norm {
		if session == "" {
			fmt.Fprintf(c.out, "%s: no session id (set --session), so this session is not bound.\n", key)
			continue
		}
		r := sessionbook.TicketSession{Key: key, Harness: harness, Session: session, Machine: c.machine(), Cwd: c.wd,
			Role: role, At: time.Now().UTC()}
		if err := l.Add(r); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s: this session (%s %s) is bound (%s).\n", key, harness, session, role)
	}
	if startKey, ok := sessionbook.StartKeyFor(role, norm); ok {
		c.claimSession(ctx, norm[0], startKey, role, session)
	}
	if role != "new" {
		c.printEarlier(norm, earlier, session)
	}
	return nil
}

// printEarlier prints the earlier sessions of the keys: one line for each key of a batch, else the list and a digest.
func (c *cli) printEarlier(keys []string, earlier [][]sessionbook.TicketSession, session string) {
	if len(keys) > 1 {
		fmt.Fprintln(c.out)
		for i, key := range keys {
			others := otherSessions(earlier[i], session)
			if len(others) == 0 {
				fmt.Fprintf(c.out, "%s: no earlier sessions on this machine\n", key)
				continue
			}
			s := others[len(others)-1]
			fmt.Fprintf(c.out, "%s: %d earlier sessions, last %s %s %s on %s %s\n", key, len(others), s.Role, s.Harness,
				s.Session, s.Machine, s.At.Local().Format("2006-01-02 15:04"))
		}
		return
	}
	others := otherSessions(earlier[0], session)
	if len(others) == 0 {
		fmt.Fprintln(c.out, "No earlier sessions on this machine.")
		return
	}
	fmt.Fprintln(c.out, "\nEarlier sessions:")
	for _, s := range others {
		fmt.Fprintf(c.out, "- %s  %-4s  %s %s  on %s  in %s\n", s.At.Local().Format("2006-01-02 15:04"), s.Role,
			s.Harness, s.Session, s.Machine, s.Cwd)
	}
	c.printDigest(others[len(others)-1])
}

// claimSession gives the start key to the Orca or OverSire session of this terminal, so that Work in OverSire reuses it.
// It never fails the bind: it prints one line.
func (c *cli) claimSession(ctx context.Context, item, startKey, role, session string) {
	pane, visor := c.orcaEnv("ORCA_PANE_KEY"), c.env("OVERSIRE_SESSION")
	if h := c.agentSession().harness; visor == "" && (h == (hooks.OpenCode{}).Name() || h == (hooks.OpenCode{Agent: "opencode2"}).Name()) {
		fmt.Fprintf(c.out, "%s: OpenCode does not give its Orca pane, so Work in OverSire starts a new session.\n", item)
		return
	}
	if pane == "" && visor == "" {
		fmt.Fprintf(c.out, "%s: this terminal is not an Orca or OverSire session, so Work in OverSire starts a new session.\n", item)
		return
	}
	if env := c.agentSession().id; env != "" && session != "" && env != session {
		fmt.Fprintf(c.out, "%s: the session id is not the id of this terminal, so OverSire does not link it.\n", item)
		return
	}
	d, err := c.daemonClient()
	if err != nil {
		fmt.Fprintf(c.out, "%s: OverSire does not link this session: %v\n", item, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	claim, err := d.Claim(ctx, orders.ClaimRequest{Key: startKey, PaneKey: pane, Session: visor, HarnessSession: session, Role: role})
	c.printClaim(item, startKey, claim, err)
}

// printClaim prints the result of the claim of the start key.
func (c *cli) printClaim(item, startKey string, claim sessionbook.Claim, err error) {
	var de *daemonError
	switch {
	case err == nil:
		fmt.Fprintf(c.out, "%s: Work in OverSire uses this session (key %s).", item, startKey)
		if len(claim.Freed) > 0 {
			fmt.Fprintf(c.out, " The key moved from %s.", strings.Join(claim.Freed, ", "))
		}
		fmt.Fprintln(c.out)
	case !errors.As(err, &de):
		fmt.Fprintf(c.out, "%s: OverSire does not link this session: %v\n", item, err)
	case de.Status == 0:
		fmt.Fprintf(c.out, "%s: no daemon answers, so OverSire does not link this session.\n", item)
	// An old daemon has GET /v1/sessions/{id} only, so this POST gets 405.
	case de.Status == http.StatusMethodNotAllowed, de.Status == http.StatusNotFound && de.Plain:
		fmt.Fprintf(c.out, "%s: the daemon is too old to link this session. Run: oversire update\n", item)
	case de.Status == http.StatusNotFound:
		fmt.Fprintf(c.out, "%s: the daemon does not know this session yet, so OverSire does not link it.\n", item)
	default:
		fmt.Fprintf(c.out, "%s: OverSire does not link this session: %s\n", item, de.Msg)
	}
}

func otherSessions(rs []sessionbook.TicketSession, session string) []sessionbook.TicketSession {
	var out []sessionbook.TicketSession
	for _, r := range rs {
		if r.Session != session {
			out = append(out, r)
		}
	}
	return out
}

// printDigest prints the digest of a session as text, or how to get it when its transcript is not here.
func (c *cli) printDigest(s sessionbook.TicketSession) {
	b := sessionbook.NewHistoryBudget(sessionbook.DefaultEarlier, sessionbook.DefaultFull, sessionbook.DefaultMaxChars)
	r, err := digest.ForHarness(s.Harness, c.home)
	var d sessionbook.SessionDigest
	if err == nil {
		d, err = r.Digest(s.Session, &b, sessionbook.DigestFromFile)
	}
	if err != nil {
		fmt.Fprintf(c.out, "\nNo digest of session %s here: %v\n", s.Session, err)
		if s.Machine != c.machine() {
			fmt.Fprintf(c.out, "Its transcript is on %s. Get it with: ssh %s oversire digest --harness %s --session %s\n",
				s.Machine, s.Machine, s.Harness, s.Session)
		}
		return
	}
	fmt.Fprintf(c.out, "\nDigest of session %s (%d turns):\n", s.Session, d.Turns)
	if len(d.Earlier) > 0 {
		fmt.Fprintln(c.out, "\nEarlier turns:")
		for _, t := range d.Earlier {
			fmt.Fprintf(c.out, "- %s\n  → %s\n", oneLine(t.Prompt, 300), oneLine(t.Closing, 300))
		}
	}
	for _, t := range d.Last {
		fmt.Fprintf(c.out, "\n### Prompt\n%s\n\n### Answer (%d tools)\n%s\n", t.Prompt, t.Tools, t.Text)
	}
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (c *cli) ticketDone(key, harness, session, out string) error {
	l := c.ledger()
	if key == "" {
		items, err := l.Items(session)
		if err != nil {
			return err
		}
		if len(items) != 1 {
			return &exitError{2, fmt.Errorf("give the ticket key: this session has %d open tickets (%s)", len(items),
				strings.Join(items, ", "))}
		}
		key = items[0]
	}
	key, err := sessionbook.NormalKey(key)
	if err != nil {
		return &exitError{2, err}
	}
	if session == "" {
		return &exitError{2, errors.New("no session id: set --session")}
	}
	r, err := digest.ForHarness(harness, c.home)
	if err != nil {
		return err
	}
	finder, ok := r.(interface{ Find(string) (string, error) })
	if !ok {
		return fmt.Errorf("no transcript file for harness %s", harness)
	}
	src, err := finder.Find(session)
	if err != nil {
		return err
	}
	if out == "" {
		out = filepath.Join(os.TempDir(), "oversire-ticket", key)
	}
	paths, err := ticket.Packer{Max: ticket.MaxAttachment}.Pack(src, out, harness+"-session-"+session)
	if err != nil {
		return err
	}
	for _, p := range paths {
		fmt.Fprintf(c.out, "%s\t%s\n", p, filepath.Base(p))
	}
	if err := c.packWorkerTurns(context.Background(), key, out); err != nil {
		return err
	}
	return l.Close(key, session)
}

// turnsPage is the page size of the worker turns. A page stays below the 1 MiB answer limit of daemonClient.
const turnsPage = 200

// packWorkerTurns packs the turns of the worker of key as <key>-worker-turns. Without a daemon or a worker,
// it prints one line and goes on: the key of a stopped worker stays in the worker record.
func (c *cli) packWorkerTurns(ctx context.Context, key, out string) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	rec, err := d.Worker(ctx, key)
	if err != nil {
		return c.noWorker(key, err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for after := 0; ; {
		page, err := d.Turns(ctx, rec.Session, after, turnsPage)
		if err != nil {
			return c.noWorker(key, err)
		}
		for _, t := range page.Turns {
			if err := enc.Encode(t); err != nil {
				return err
			}
			after = max(after, t.Seq)
		}
		if !page.More || len(page.Turns) == 0 {
			break
		}
	}
	paths, err := ticket.Packer{Max: ticket.MaxAttachment}.PackFrom(&buf, out, key+"-worker-turns")
	if err != nil {
		return err
	}
	for _, p := range paths {
		fmt.Fprintf(c.out, "%s\t%s\n", p, filepath.Base(p))
	}
	return nil
}

// noWorker turns a missing daemon or a missing worker into one line. Another error stays an error.
func (c *cli) noWorker(key string, err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && (de.Status == 0 || de.Status == http.StatusNotFound) {
		fmt.Fprintf(c.out, "No worker turns for %s: %s\n", key, de.Msg)
		return nil
	}
	return err
}

func (c *cli) ticketGroom(ctx context.Context, project, session string) error {
	p, err := groom.NormalProject(project)
	if err != nil {
		return &exitError{2, err}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	g, err := groom.CheckGroom(ctx, d, p, session)
	if err != nil {
		return err
	}
	if !g.Daemon {
		fmt.Fprintln(c.out, "No daemon answers: the Groom check did not run.")
		return nil
	}
	if h := g.Holder; h != nil {
		return &exitError{1, fmt.Errorf("A Groom session of %s runs on %s: %s (%s, %s since %s). Finish it in OverSire, or stop it first.",
			p, h.Machine, h.ID, h.Runtime, h.State, h.StateSince.Local().Format("2006-01-02 15:04"))}
	}
	fmt.Fprintf(c.out, "%s: no live Groom session (key %s is free).\n", p, g.Key)
	if len(g.Busy) == 0 {
		fmt.Fprintln(c.out, "Items with a live session: none.")
		return nil
	}
	keys := slices.Sorted(maps.Keys(g.Busy))
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		s := g.Busy[k][0]
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", k, sessionRole(s), s.State))
	}
	fmt.Fprintf(c.out, "Items with a live session (skip them): %s\n", strings.Join(parts, ", "))
	return nil
}

// sessionRole is the start key prefix of a session, else its runtime.
func sessionRole(s sessionbook.DaemonSession) string {
	if r, _, ok := strings.Cut(s.Key, ":"); ok {
		return r
	}
	return s.Runtime
}

func (c *cli) ticketApplied(ctx context.Context, verb, file, project, harness, session string) error {
	if verb != "groom" && verb != "sweep" {
		return &exitError{2, fmt.Errorf("%q: give groom or sweep", verb)}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return &exitError{2, err}
	}
	var lines []groom.AppliedLine
	if err := json.Unmarshal(data, &lines); err != nil {
		return &exitError{2, fmt.Errorf("%s: %w", file, err)}
	}
	rows, err := groom.AppliedDrafts(verb+".applied", project, lines,
		groom.Actor{Harness: harness, Session: session, Machine: c.machine()}, time.Now())
	if err != nil {
		return &exitError{2, err}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if _, err := d.AppendEvents(ctx, rows); err != nil {
		if errors.Is(err, sessionbook.ErrNoDaemon) {
			cfg, _, werr := c.paths.LoadConfig()
			var data string
			if werr == nil {
				data, werr = cfg.Data()
			}
			if werr == nil {
				werr = event.NewSpool(event.SpoolPath(data)).Write(rows)
			}
			if werr != nil {
				fmt.Fprintf(c.out, "No daemon answers: the event rows are not written (%v).\n", werr)
				return nil
			}
			fmt.Fprintf(c.out, "No daemon answers: %d event rows wait in the spool. The daemon writes them when it starts.\n", len(rows))
			return nil
		}
		return err
	}
	fmt.Fprintf(c.out, "%d event rows written\n", len(rows))
	return nil
}

func (c *cli) ticketSweep(ctx context.Context, keys []string, project, root string, staleDays int, asJSON bool, session string) error {
	if project != "" {
		p, err := groom.NormalProject(project)
		if err != nil {
			return &exitError{2, err}
		}
		project = p
	}
	if root == "" {
		root = c.sweepRoot()
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if staleDays < 1 {
		return &exitError{2, errors.New("--stale must be 1 or more days")}
	}
	s := ticket.Sweeper{Daemon: d, Git: review.NewGit(proc.Local{}), Ledger: c.ledger(), Root: root,
		Stale: time.Duration(staleDays) * 24 * time.Hour, Caller: c.ticketCaller(session)}
	rep, err := s.Sweep(ctx, keys, project)
	if err != nil {
		return &exitError{2, err}
	}
	if asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tSIGNAL\tREVIEW\tPR\tSESSIONS\tSELF\tGROUP\tBASE\tLAST")
	for _, r := range rep.Rows {
		live, self := 0, "-"
		for _, s := range r.Sessions {
			if s.Live {
				live++
			}
			if s.Self {
				self = "yes"
			}
		}
		group, last := "-", "-"
		if r.Group != "" {
			group = "yes"
		}
		if r.LastWork != nil {
			last = r.LastWork.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%s\t%s\t%d\t%s\n", r.Key, r.Signal, cmp.Or(string(r.Review), "-"), prCell(r.PRs), live, len(r.Sessions),
			self, group, len(r.OnBase), last)
	}
	tw.Flush()
	for _, w := range rep.Warnings {
		fmt.Fprintf(c.out, "warning: %s\n", w)
	}
	return nil
}

// prCell tells the PRs of a row for the sweep table, for example "#12 merged, #13 open".
func prCell(prs []review.ReviewPR) string {
	if len(prs) == 0 {
		return "-"
	}
	parts := make([]string, len(prs))
	for i, p := range prs {
		parts[i] = fmt.Sprintf("#%d %s", p.Number, p.State)
	}
	return strings.Join(parts, ", ")
}

// sweepRoot is the root of the group of the folder, else the first parent with a .wt folder, else the folder.
func (c *cli) sweepRoot() string {
	wd, err := c.workdir()
	if err != nil {
		return ""
	}
	if root, _, ok := sessionbook.GroupOf(wd); ok {
		return root
	}
	for d := filepath.Clean(wd); ; d = filepath.Dir(d) {
		if isDir(filepath.Join(d, ".wt")) {
			return d
		}
		if filepath.Dir(d) == d {
			return wd
		}
	}
}

func (c *cli) ticketCaller(session string) sessionbook.Caller {
	return sessionbook.Caller{PaneKey: c.orcaEnv("ORCA_PANE_KEY"), Terminal: c.orcaEnv("ORCA_TERMINAL_HANDLE"), Session: c.env("OVERSIRE_SESSION"),
		HarnessSession: session}
}

func (c *cli) ticketStop(ctx context.Context, ref, session string, force bool) error {
	caller := c.ticketCaller(session)
	if !force && caller.Is(ref) {
		return &exitError{2, fmt.Errorf("The session %s is the session of the caller. Do not stop it. Run oversire review ready to hand off.", ref)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	list, err := d.Sessions(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(s sessionbook.DaemonSession) bool {
		return s.ID == ref || s.HarnessSession != "" && s.HarnessSession == ref || s.Terminal != "" && s.Terminal == ref
	})
	if i < 0 {
		return &exitError{2, fmt.Errorf("The daemon has no session %s.", ref)}
	}
	s := list[i]
	switch {
	case !force && caller.Self(s):
		return &exitError{2, fmt.Errorf("The session %s is the session of the caller. Do not stop it. Run oversire review ready to hand off.", s.ID)}
	case s.Runtime == agent.RuntimeCLI:
		return &exitError{2, errors.New("The daemon does not own this terminal session. Close it there.")}
	}
	if err := d.Stop(ctx, s); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s: stopped\n", s.ID)
	return nil
}

// ticketHelp is the part of the main usage text for ticket.
const ticketHelp = `  oversire ticket skill [new|epic|plan|work|delegate|ship|run|done|groom|sweep|autopilot|spec] [--install|--refresh] [--harness claude,codex]
                                                       print the body of the oversire agent skill, or install it
  oversire ticket new|work <KEY> [--session ID]        bind this session to a ticket (the agent runs it)
  oversire ticket plan <KEY>... [--session ID]         bind this session to one ticket or a batch (the agent runs it)
  oversire ticket groom <PROJECT> [--session ID]       check the Groom key of the project and list the busy items
  oversire ticket applied groom|sweep --file F [--project P]
                                                       write the event rows of the applied changes (the agent runs it)
  oversire ticket sweep [KEY...] [--project P] [--root DIR] [--stale DAYS] [--json] [--session ID]
                                                       the facts of the started tickets: sessions, review, worktree group, base commits
  oversire ticket stop <SESSION> [--session ID] [--force]  end a daemon session of a finished ticket
  oversire ticket done [KEY] [--session ID] [--out DIR]  pack the session transcript for the ticket
`
