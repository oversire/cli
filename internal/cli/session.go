package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

const sessionUsage = `usage:
  oversire session ls [--machine M] [--json]
  oversire session show <id|KEY> [--json]
  oversire session ask <id|KEY> "<text>" [--timeout 3m] [--write] [--json]
  oversire session turns <id|KEY> [--machine M] [--after N] [--limit N] [--json]
  oversire session watch <id|KEY> [--view chat|terminal] [--after N] [--machine M]
  oversire session handover <id|KEY> --view chat|terminal [--machine M]
  oversire session answer <id> --permission P --allow|--deny
  oversire session answer <id> --question Q --item I ("<text>" | --choice LABEL...) [--note N]
  oversire session start KEY [--root DIR] [--agent A] [--model M] [--in tab|workspace] [--note TEXT]
  oversire session plan KEY [KEY...] [--why TEXT]
  oversire session options [--json]
  oversire session new --project P [--title T] [--agent A] [--machine M] [--intake] [--file PATH]... ["<prompt>"]
  oversire session send KEY "<text>"
  oversire session send --id <session> [--machine M] "<text>"
  oversire session reveal KEY
  oversire session history KEY [--json]
  oversire session tail KEY [--lines N]
  oversire session result approve|ask|hold|blocked|snooze KEY
  oversire session stop <id|KEY> [--machine M]
  oversire session summary <id|KEY> [--new] [--machine M]
  oversire session about <id|KEY> "<question>" [--machine M]
  oversire session refresh KEY... | --all
  oversire session keep-going <id|KEY> [on|off] [--machine M] [--json]
  oversire session resume <id|KEY> [--at <HH:MM|RFC 3339>] [--machine M] [--json]
  oversire session account <id> [<name>]
<id|KEY> is a session id, or the key of an item. A key finds the live session of that item.
ask is read-only by default: the agent answers and changes no file. --write lifts that. The timeout is 10 min at most.
watch prints the turns (chat) or the screen (terminal) of the session until you press Ctrl-C.
ls takes the local daemon. With --machine M for another machine, it asks each machine of the group.
new starts a session with no item (a human only). options gives the projects, agents and machines that new takes.
turns, watch, handover, keep-going and resume take --machine M for a session of another machine of the group.
start, plan, send, reveal, history, tail and result need no app: the daemon runs them. start, send and plan run only
when a human runs the command.
refresh reads the sessions again with AI and writes their status, also while a session works. --all reads the open
session of each item that is not done.
plan starts one Plan session for many items of one project, in the given order (1 to 20 keys). Only a human runs it.
keep-going turns Keep going on or off for one session. With no on or off, it prints the state and the counts.
resume resumes a limited session now, or plans a resume at a time.
stop stops the agent of a session. The worktree and the turns stay. Only a human runs it.
summary shows the AI summary of a session, and --new writes a new one. about answers a question from the transcript.
Both use the AI engine of the machine of the session.
account records the Claude account of a session that no OverSire launch recorded, or shows it. The name is the
part after claude:, for example btd.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// sessionClient calls the session routes of the local daemon. A missing daemon gives exit code 3.
type sessionClient struct{ d DaemonClient }

func (s sessionClient) call(ctx context.Context, method, path string, body, out any) error {
	err := s.d.call(ctx, method, path, body, out)
	if errors.Is(err, session.ErrNoDaemon) {
		return &ExitError{3, err}
	}
	return err
}

// lookup finds a session by id. A 404 for an item key gives the live session of that item, else the newest one.
func (s sessionClient) lookup(ctx context.Context, ref string) (session.DaemonSession, error) {
	var ses session.DaemonSession
	err := s.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(ref)+"?schema=3", nil, &ses)
	if de, ok := errors.AsType[*daemonError](err); !ok || de.Status != http.StatusNotFound {
		return ses, err
	}
	key, kerr := session.NormalKey(ref)
	if kerr != nil {
		return ses, err
	}
	var page session.DaemonSessionsPage
	if err := s.call(ctx, http.MethodGet, "/v1/sessions?schema=3", nil, &page); err != nil {
		return ses, err
	}
	found := false
	for _, c := range page.Sessions {
		if !session.HasItem(c, key) {
			continue
		}
		live, was := c.State != session.PhaseDone && c.State != session.PhaseFailed, ses.State != session.PhaseDone && ses.State != session.PhaseFailed
		if !found || (live && !was) || (live == was && c.UpdatedAt.After(ses.UpdatedAt)) {
			ses, found = c, true
		}
	}
	if !found {
		return ses, fmt.Errorf("There is no session for %s.", key)
	}
	return ses, nil
}

// at gives the session ref of machine, and the query that passes a call to that machine. With no machine, or with
// this machine, it is lookup and no query. For another machine, ref is a session id or the key of an item, and
// session.list gives the session.
func (s sessionClient) at(ctx context.Context, ref, machine, self string) (session.DaemonSession, url.Values, error) {
	q := url.Values{}
	if machine == "" || strings.EqualFold(machine, self) {
		x, err := s.lookup(ctx, ref)
		return x, q, err
	}
	var res app.AppCallResult
	if err := s.call(ctx, http.MethodGet, "/v1/actions/session.list", nil, &res); err != nil {
		return session.DaemonSession{}, q, err
	}
	var data session.MachineSessions
	if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &data) != nil {
		return session.DaemonSession{}, q, fmt.Errorf("The sessions of the group cannot be read: %s", res.Summary)
	}
	key, kerr := session.NormalKey(ref)
	var found *session.SessionRow
	for i, x := range data.Sessions {
		ended := x.State == string(session.PhaseDone) || x.State == string(session.PhaseFailed)
		if strings.EqualFold(x.Machine, machine) && (x.ID == ref || kerr == nil && x.Key == key && (found == nil || !ended)) {
			found = &data.Sessions[i]
		}
	}
	if found == nil {
		return session.DaemonSession{}, q, fmt.Errorf("There is no session %s on %s.", ref, machine)
	}
	q.Set("machine", found.Machine)
	x := session.DaemonSession{ID: found.ID, Machine: found.Machine, Runtime: found.Runtime, Harness: found.Agent, View: found.View,
		Auto: found.Auto, State: session.SessionPhase(found.State)}
	return x, q, nil
}

// sessionPath is the route of a session, with the query of at.
func sessionPath(id, rest string, q url.Values) string {
	path := "/v1/sessions/" + url.PathEscape(id) + rest
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

// ask posts the ask and reads the reply for each status: an error status has a reply with a code and a message.
func (s sessionClient) ask(ctx context.Context, id string, a session.SessionAsk) (session.SessionAskReply, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return session.SessionAskReply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.d.base+"/v1/sessions/"+url.PathEscape(id)+"/ask", strings.NewReader(string(b)))
	if err != nil {
		return session.SessionAskReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	s.d.authorize(req)
	resp, err := (&http.Client{Timeout: a.Timeout() + 30*time.Second}).Do(req)
	if err != nil {
		return session.SessionAskReply{}, &ExitError{3, s.d.noAnswer()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var r session.SessionAskReply
	if json.Unmarshal(data, &r) != nil || (resp.StatusCode/100 != 2 && r.Error == "") {
		return r, &daemonError{Status: resp.StatusCode, Msg: fmt.Sprintf("The daemon answered %s: %s", resp.Status, strings.TrimSpace(string(data))), Plain: true}
	}
	if resp.StatusCode/100 != 2 {
		msg := r.Message
		if msg == "" {
			msg = r.Error
		}
		if r.ScreenTail != "" {
			msg += "\nThe screen of the session:\n" + r.ScreenTail
		}
		return r, errors.New(msg)
	}
	return r, nil
}

// session runs `oversire session <ls|show|ask|turns|watch|handover|answer|start|plan|send|reveal|history|tail|result>`.
func (c *CLI) session(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{2, errors.New(sessionUsage)}
	}
	commands := map[string]func(context.Context, []string) error{
		"ls": c.sessionLs, "show": c.sessionShow, "ask": c.sessionAsk, "turns": c.sessionTurns, "watch": c.sessionWatch,
		"handover": c.sessionHandover, "answer": c.sessionAnswer, "plan": c.sessionPlan, "options": c.sessionOptions,
		"new": c.sessionNew, "result": c.sessionResult, "refresh": c.sessionRefresh, "keep-going": c.sessionKeepGoing,
		"resume": c.sessionResume, "account": c.sessionAccount,
	}
	if run, ok := commands[args[0]]; ok {
		return run(ctx, args[1:])
	}
	switch args[0] {
	case "start", "send", "reveal", "history", "tail":
		return c.sessionApp(ctx, args[0], args[1:])
	case "stop", "summary", "about":
		return c.sessionAct(ctx, args[0], args[1:])
	}
	return &ExitError{2, fmt.Errorf("unknown session command %q\n%s", args[0], sessionUsage)}
}

const machineFlagHelp = "the machine of the session; the default is this machine"

// sessionAct runs an action on one session of this machine or of another machine of the group.
func (c *CLI) sessionAct(ctx context.Context, sub string, args []string) error {
	f := c.newAppFlags("session " + sub)
	machine := f.fs.String("machine", "", machineFlagHelp)
	var fresh *bool
	if sub == "summary" {
		fresh = f.fs.Bool("new", false, "write a new summary")
	}
	pos, err := f.parse(args)
	if err != nil {
		return sessionUsageErr(err)
	}
	want := 1
	if sub == "about" {
		want = 2
	}
	if len(pos) != want {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	in := map[string]any{"id": x.ID}
	if m := q.Get("machine"); m != "" {
		in["machine"] = m
	}
	switch {
	case sub == "stop":
		return c.runAction(ctx, f, "session.stop", in, nil)
	case sub == "about":
		in["question"] = pos[1]
		return c.runAction(ctx, f, "session.about", in, nil)
	case *fresh:
		return c.runAction(ctx, f, "session.summarize", in, c.printSummary)
	}
	return c.runAction(ctx, f, "session.summary", in, c.printSummary)
}

// printSummary prints the AI summary of a session. A session with no summary has no data.
func (c *CLI) printSummary(data json.RawMessage) error {
	var s session.SessionSummary
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	for _, part := range []struct {
		title string
		list  []string
	}{{"Done", s.Done}, {"Files", s.Files}, {"Decisions", s.Decisions}, {"Open questions", s.Questions}} {
		if len(part.list) > 0 {
			fmt.Fprintf(c.out, "%s:\n- %s\n", part.title, strings.Join(part.list, "\n- "))
		}
	}
	return nil
}

// sessionFlags makes a flag set that prints nothing; a parse error is a usage error.
func sessionFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("session "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func sessionUsageErr(err error) error {
	if err == nil {
		return &ExitError{2, errors.New(sessionUsage)}
	}
	return &ExitError{2, fmt.Errorf("%w\n%s", err, sessionUsage)}
}

// sessionClient gives the client of the local daemon.
func (c *CLI) sessionClient() (sessionClient, error) {
	d, err := c.daemonClient()
	return sessionClient{d}, err
}

// sessionLs lists the sessions of the daemon. For another machine it runs session.list, which reads the group.
func (c *CLI) sessionLs(ctx context.Context, args []string) error {
	fs := sessionFlags("ls")
	machine := fs.String("machine", "", "the machine to list; the default is this machine")
	asJSON := fs.Bool("json", false, "print the raw result as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) > 0 {
		return sessionUsageErr(nil)
	}
	if *machine != "" && !strings.EqualFold(*machine, c.machine()) {
		return c.sessionLsRemote(ctx, *machine, *asJSON)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	var page session.DaemonSessionsPage
	if err := s.call(ctx, http.MethodGet, "/v1/sessions?schema=3", nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(page)
	}
	if len(page.Sessions) == 0 {
		fmt.Fprintln(c.out, "No sessions.")
		return nil
	}
	sort.SliceStable(page.Sessions, func(i, j int) bool { return page.Sessions[i].UpdatedAt.After(page.Sessions[j].UpdatedAt) })
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tITEM\tHARNESS\tRUNTIME\tSTATE\tREPO\tBRANCH")
	for _, x := range page.Sessions {
		item, _ := session.ItemOf(x)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", x.ID, dash(item), x.Harness, x.Runtime, sessionState(x), dash(x.Repo), dash(x.Branch))
	}
	return tw.Flush()
}

func sessionState(s session.DaemonSession) string {
	if s.State == session.PhaseLimited {
		if l := s.Limit; l != nil && l.Provider == session.LimitProviderPace {
			if l.Resume == session.LimitStopped {
				return "parked by pace (needs you)"
			}
			if l.ResumeAt != nil {
				return "parked by pace (wake " + l.ResumeAt.Local().Format("15:04") + ")"
			}
			return "parked by pace (wake unknown)"
		}
		if l := s.Limit; l != nil && l.ResetsAt != nil {
			out := "limited (resets " + l.ResetsAt.Local().Format("15:04")
			if l.Resume == session.LimitPlanned && l.ResumeAt != nil {
				out += ", resumes " + l.ResumeAt.Local().Format("15:04")
			}
			return out + ")"
		}
		return "limited (reset unknown)"
	}
	if s.Reason != "" {
		return string(s.State) + " (" + string(s.Reason) + ")"
	}
	return string(s.State)
}

// sessionLsRemote lists the sessions of another machine of the group with session.list.
func (c *CLI) sessionLsRemote(ctx context.Context, machine string, asJSON bool) error {
	f := c.newAppFlags("session ls")
	*f.json = asJSON
	res, err := c.callAction(ctx, f, "session.list", map[string]any{})
	if err != nil {
		return err
	}
	var data struct {
		Sessions []struct {
			Machine, Key, Agent, State, Repo, Branch, Message string
		}
	}
	if res.Status == app.AppCallOK && !asJSON {
		if err := json.Unmarshal(res.Data, &data); err != nil {
			return fmt.Errorf("The answer is not valid: %w", err)
		}
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "MACHINE\tITEM\tAGENT\tSTATE\tREPO\tBRANCH")
		n := 0
		for _, x := range data.Sessions {
			if strings.EqualFold(x.Machine, machine) {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", x.Machine, dash(x.Key), x.Agent, x.State, dash(x.Repo), dash(x.Branch))
				n++
			}
		}
		if n == 0 {
			fmt.Fprintf(c.out, "No sessions on %s.\n", machine)
			return nil
		}
		return tw.Flush()
	}
	return c.showAction(f, res, nil)
}

// sessionShow prints one session.
func (c *CLI) sessionShow(ctx context.Context, args []string) error {
	fs := sessionFlags("show")
	asJSON := fs.Bool("json", false, "print the raw session as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, err := s.lookup(ctx, pos[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(x)
	}
	item, _ := session.ItemOf(x)
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(tw, "%s\t%s\n", k, v)
		}
	}
	row("Id:", x.ID)
	row("Item:", item)
	row("Machine:", x.Machine)
	row("Runtime:", x.Runtime)
	row("Harness:", strings.TrimSpace(x.Harness+" "+x.Model))
	row("State:", sessionState(x)+" since "+x.StateSince.Local().Format("2006-01-02 15:04"))
	if x.Limit != nil {
		row("Limit:", limitText(x.Limit))
	}
	row("View:", string(x.View))
	row("Folder:", x.Cwd)
	row("Repo:", x.Repo)
	row("Branch:", x.Branch)
	row("Workspace:", x.Workspace)
	row("Terminal:", x.Terminal)
	row("Prompt:", oneLineText(x.Prompt))
	row("Question:", oneLineText(x.Question))
	row("Last message:", oneLineText(x.LastMessage))
	return tw.Flush()
}

func oneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }

// limitText gives the limit block of `session show`.
func limitText(l *session.SessionLimit) string {
	var parts []string
	if l.Provider != "" {
		parts = append(parts, "provider "+l.Provider)
	}
	if l.Code != "" {
		parts = append(parts, "code "+l.Code)
	}
	if l.ResetsAt != nil {
		parts = append(parts, "resets "+l.ResetsAt.Local().Format("2006-01-02 15:04:05"))
	}
	parts = append(parts, "resume "+string(l.Resume))
	if l.ResumeAt != nil {
		parts = append(parts, "resumes "+l.ResumeAt.Local().Format("2006-01-02 15:04:05"))
	}
	parts = append(parts, fmt.Sprintf("in a row %d of %d", l.InRow, l.Cap))
	if l.Message != "" {
		parts = append(parts, "message: "+oneLineText(l.Message))
	}
	return strings.Join(parts, ", ")
}

// sessionAsk sends a text to a session and prints the reply of its turn.
func (c *CLI) sessionAsk(ctx context.Context, args []string) error {
	fs := sessionFlags("ask")
	timeout := fs.Duration("timeout", session.DefaultAskTimeout*time.Second, "the longest wait for the end of the turn, 10 min at most")
	write := fs.Bool("write", false, "let the agent change files; the default is a read-only answer")
	asJSON := fs.Bool("json", false, "print the raw reply as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" || *timeout < time.Second || *timeout > session.MaxAskTimeout*time.Second {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, err := s.lookup(ctx, pos[0])
	if err != nil {
		return err
	}
	a := session.SessionAsk{Text: pos[1], TimeoutSec: int(*timeout / time.Second)}
	if *write {
		ro := false
		a.ReadOnly = &ro
	}
	r, err := s.ask(ctx, x.ID, a)
	if err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(r)
	}
	fmt.Fprintln(c.out, strings.TrimRight(r.Reply, "\n"))
	return nil
}

// sessionTurns prints one page of the turns of a session.
func (c *CLI) sessionTurns(ctx context.Context, args []string) error {
	fs := sessionFlags("turns")
	after := fs.Int("after", 0, "show the turns after this seq")
	limit := fs.Int("limit", 0, "the most turns to show; 0 is the daemon default")
	machine := fs.String("machine", "", machineFlagHelp)
	asJSON := fs.Bool("json", false, "print the raw page as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 || *after < 0 || *limit < 0 {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	q.Set("after", strconv.Itoa(*after))
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var page session.SessionTurnsPage
	if err := s.call(ctx, http.MethodGet, sessionPath(x.ID, "/turns", q), nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(page)
	}
	if len(page.Turns) == 0 {
		fmt.Fprintln(c.out, "No turns.")
		return nil
	}
	h := worker.Header{Session: x.ID, Key: x.Key, Harness: x.Harness, State: x.State, First: page.Turns[0].Seq, Last: page.Turns[len(page.Turns)-1].Seq}
	if err := (worker.Fold{}).Write(c.out, worker.Read{Header: h, Turns: page.Turns}); err != nil {
		return err
	}
	if page.More {
		fmt.Fprintf(c.out, "More turns follow. Run again with --after %d.\n", h.Last)
	}
	return nil
}

// sessionWatch prints the live stream of a session until Ctrl-C, or until the session ends.
func (c *CLI) sessionWatch(ctx context.Context, args []string) error {
	fs := sessionFlags("watch")
	view := fs.String("view", "", "chat or terminal; the default is the view of the session")
	after := fs.Int("after", 0, "chat view: start after this seq")
	machine := fs.String("machine", "", machineFlagHelp)
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 || *after < 0 || (*view != "" && *view != string(session.ViewChat) && *view != string(session.ViewTerminal)) {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	at := session.StreamAttach{View: session.StreamView(*view), Cols: 120, Rows: 40}
	if at.View == "" {
		at.View = session.ViewTerminal
		if x.View == session.SessionViewChat || (x.View == "" && x.Runtime == agent.RuntimeOversire) {
			at.View = session.ViewChat
		}
	}
	if at.View == session.ViewChat {
		at.After = after
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, err := s.attach(ctx, sessionPath(x.ID, "/stream", q), at)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	return c.sessionFollow(ctx, conn)
}

// attach opens the live stream at path and attaches with at. The caller closes the connection.
func (s sessionClient) attach(ctx context.Context, path string, at session.StreamAttach) (*websocket.Conn, error) {
	var opts *websocket.DialOptions
	if s.d.token != "" {
		opts = &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + s.d.token}}}
	}
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.d.base, "http")+path, opts)
	if err != nil {
		return nil, &ExitError{3, s.d.noAnswer()}
	}
	conn.SetReadLimit(4 << 20)
	frame, err := session.Encode(at)
	if err == nil {
		err = conn.Write(ctx, websocket.MessageText, frame)
	}
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	return conn, nil
}

// sessionFollow prints each frame of the stream until the session ends, the daemon closes it or ctx ends.
func (c *CLI) sessionFollow(ctx context.Context, conn *websocket.Conn) error {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil || websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return err
		}
		if typ == websocket.MessageBinary {
			if err := c.sessionOutput(ctx, conn, data); err != nil {
				return err
			}
			continue
		}
		m, err := session.DecodeDaemonFrame(data)
		if err != nil {
			return err
		}
		switch f := m.(type) {
		case session.StreamTurns:
			if err := (worker.Fold{}).WriteTurns(c.out, f.Turns); err != nil {
				return err
			}
		case session.StreamEnded:
			fmt.Fprintf(c.out, "\nThe session ended: %s.\n", f.Reason)
			return nil
		case session.StreamError:
			return &ExitError{1, fmt.Errorf("%s: %s", f.Code, f.Message)}
		}
	}
}

// sessionOutput writes the terminal output of a binary frame and acknowledges it.
func (c *CLI) sessionOutput(ctx context.Context, conn *websocket.Conn, data []byte) error {
	_, seq, out, err := session.DecodeBinary(data)
	if err != nil {
		return err
	}
	if _, err := c.out.Write(out); err != nil {
		return err
	}
	if ack, err := session.Encode(session.StreamAck{Seq: seq}); err == nil {
		_ = conn.Write(ctx, websocket.MessageText, ack)
	}
	return nil
}

// sessionHandover moves the view of a session to chat or terminal.
func (c *CLI) sessionHandover(ctx context.Context, args []string) error {
	fs := sessionFlags("handover")
	view := fs.String("view", "", "chat or terminal")
	machine := fs.String("machine", "", machineFlagHelp)
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 || (*view != string(session.SessionViewChat) && *view != string(session.SessionViewTerminal)) {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	if err := s.call(ctx, http.MethodPost, sessionPath(x.ID, "/handover", q), session.SessionHandover{View: session.SessionView(*view)}, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Handed the session %s to the %s view.\n", x.ID, *view)
	return nil
}

// sessionReply is the answer of one call of session answer: to a permission or to a question.
type sessionReply struct {
	permission, question, item, note string
	allow, deny                      bool
	choices                          stringList
	pos                              []string // the session id, then the text of an answer
}

// request gives the route below the session and the body of the answer.
func (a sessionReply) request() (string, any, error) {
	if a.permission != "" {
		if len(a.pos) != 1 || a.allow == a.deny || a.item != "" || len(a.choices) > 0 || a.note != "" {
			return "", nil, sessionUsageErr(nil)
		}
		return "/permission", map[string]any{"permission": a.permission, "allow": a.allow}, nil
	}
	text := ""
	if len(a.pos) == 2 {
		text = a.pos[1]
	}
	if len(a.pos) > 2 || a.item == "" || a.allow || a.deny || (strings.TrimSpace(text) == "") == (len(a.choices) == 0) {
		return "", nil, sessionUsageErr(errors.New("give the item and an answer: a text or a --choice"))
	}
	it := session.QuestionAnswerItem{ID: a.item, Choices: []string(a.choices), Other: text}
	if it.Choices == nil {
		it.Choices = []string{}
	}
	return "/answer", session.QuestionAnswer{ID: a.question, Items: []session.QuestionAnswerItem{it}, Note: a.note}, nil
}

// sessionAnswer answers the open permission or question of a session of a direct order.
func (c *CLI) sessionAnswer(ctx context.Context, args []string) error {
	fs := sessionFlags("answer")
	var a sessionReply
	fs.StringVar(&a.permission, "permission", "", "the id of the permission to answer")
	fs.BoolVar(&a.allow, "allow", false, "allow the permission")
	fs.BoolVar(&a.deny, "deny", false, "deny the permission")
	fs.StringVar(&a.question, "question", "", "the id of the question to answer")
	fs.StringVar(&a.item, "item", "", "the id of the question item to answer")
	fs.StringVar(&a.note, "note", "", "a note for the agent")
	fs.Var(&a.choices, "choice", "an option label of the item; repeat it for more")
	var err error
	if a.pos, err = workerParse(fs, args); err != nil {
		return sessionUsageErr(err)
	}
	if len(a.pos) < 1 || (a.permission == "") == (a.question == "") {
		return sessionUsageErr(nil)
	}
	rest, body, err := a.request()
	if err != nil {
		return err
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	if err := s.call(ctx, http.MethodPost, "/v1/runner-sessions/"+url.PathEscape(a.pos[0])+rest, body, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Answered the session.")
	return nil
}

// sessionAppCall is one call of a session action on an item. Only send takes a session id in place of the key.
type sessionAppCall struct {
	key, id, machine, root, agent, model, note, place string
	lines                                             int
	pos                                               []string
}

func parseSessionApp(f *appFlags, sub string, args []string) (sessionAppCall, error) {
	var a sessionAppCall
	switch sub {
	case "start":
		f.fs.StringVar(&a.root, "root", "", "the Orca workspace folder; the default is the saved workspace of the project")
		f.fs.StringVar(&a.agent, "agent", "", "the agent: a CLI such as claude, or orca:<id> for an agent kind of Orca; the default is the project default")
		f.fs.StringVar(&a.model, "model", "", "the model of the agent, for example a model of an Orca agent; the default is the model of the agent")
		f.fs.StringVar(&a.place, "in", "", "where the session opens: tab or workspace; the default is the setting of the project")
		f.fs.StringVar(&a.note, "note", "", "text that the prompt of the agent gets at its end")
	case "send":
		f.fs.StringVar(&a.id, "id", "", "the session id from session ls, in place of a key")
		f.fs.StringVar(&a.machine, "machine", "", machineFlagHelp)
	case "tail":
		f.fs.IntVar(&a.lines, "lines", 0, "the number of lines, 200 at most")
	}
	var err error
	if a.pos, err = f.parse(args); err != nil {
		return a, sessionUsageErr(err)
	}
	want := 1
	if sub == "send" && a.id == "" {
		want = 2
	}
	if len(a.pos) != want || a.lines < 0 || a.lines > 200 || a.machine != "" && a.id == "" {
		return a, sessionUsageErr(nil)
	}
	if a.id != "" {
		return a, nil
	}
	if a.key, err = session.NormalKey(a.pos[0]); err != nil {
		return a, sessionUsageErr(err)
	}
	return a, nil
}

// start adds the flags of session start that have a value to args.
func (a sessionAppCall) start(args map[string]any) error {
	if a.root != "" {
		args["root"] = a.root
	}
	if a.agent != "" {
		args["agent"] = a.agent
	}
	if a.model != "" {
		args["model"] = a.model
	}
	if a.note != "" {
		args["note"] = a.note
	}
	if a.place != "" {
		if a.place != "tab" && a.place != "workspace" {
			return sessionUsageErr(errors.New("--in takes tab or workspace"))
		}
		args["in"] = a.place
	}
	return nil
}

// sessionApp runs the session actions that take an item key: start, send, reveal, history and tail.
func (c *CLI) sessionApp(ctx context.Context, sub string, args []string) error {
	f := c.newAppFlags("session " + sub)
	call, err := parseSessionApp(f, sub, args)
	if err != nil {
		return err
	}
	a := map[string]any{"key": call.key}
	if call.id != "" {
		a = map[string]any{"session": call.id}
	}
	if call.machine != "" {
		a["machine"] = call.machine
	}
	var show func(json.RawMessage) error
	switch sub {
	case "start":
		if err := call.start(a); err != nil {
			return err
		}
	case "send":
		text := call.pos[len(call.pos)-1]
		if strings.TrimSpace(text) == "" {
			return sessionUsageErr(errors.New("the text is empty"))
		}
		a["text"] = text
	case "history":
		show = c.printData
	case "tail":
		if call.lines > 0 {
			a["lines"] = call.lines
		}
	}
	return c.runAction(ctx, f, "session."+sub, a, show)
}

// sessionPlan starts one Plan session for many items of one project, in the given order (OVERSIRE-1088).
// It runs the action session.plan, so only a human can run it.
func (c *CLI) sessionPlan(ctx context.Context, args []string) error {
	f := c.newAppFlags("session plan")
	why := f.fs.String("why", "", "one sentence in the prompt, for example why the items are one chain")
	pos, err := f.parse(args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) == 0 || len(pos) > 20 {
		return sessionUsageErr(errors.New("plan takes 1 to 20 keys"))
	}
	keys := make([]string, 0, len(pos))
	for _, p := range pos {
		key, err := session.NormalKey(p)
		if err != nil {
			return sessionUsageErr(err)
		}
		keys = append(keys, key)
	}
	a := map[string]any{"keys": keys}
	if s := strings.TrimSpace(*why); s != "" {
		a["why"] = s
	}
	return c.runAction(ctx, f, "session.plan", a, nil)
}

// sessionResult acts on the end-of-turn result of the session of an item.
func (c *CLI) sessionResult(ctx context.Context, args []string) error {
	actions := map[string]string{"approve": "status.approve", "ask": "status.ask", "hold": "status.hold",
		"blocked": "status.markBlocked", "snooze": "status.snooze"}
	if len(args) == 0 || actions[args[0]] == "" {
		return sessionUsageErr(nil)
	}
	f := c.newAppFlags("session result " + args[0])
	pos, err := f.parse(args[1:])
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 {
		return sessionUsageErr(nil)
	}
	key, err := session.NormalKey(pos[0])
	if err != nil {
		return sessionUsageErr(err)
	}
	return c.runAction(ctx, f, actions[args[0]], map[string]any{"key": key}, nil)
}

// sessionRefresh reads the status of sessions again (status.refresh).
func (c *CLI) sessionRefresh(ctx context.Context, args []string) error {
	f := c.newAppFlags("session refresh")
	all := f.fs.Bool("all", false, "read the open session of each item that is not done")
	pos, err := f.parse(args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if *all == (len(pos) > 0) {
		return sessionUsageErr(nil)
	}
	keys := make([]string, len(pos))
	for i, p := range pos {
		if keys[i], err = session.NormalKey(p); err != nil {
			return sessionUsageErr(err)
		}
	}
	return c.runAction(ctx, f, "status.refresh", map[string]any{"keys": keys, "all": *all}, func(data json.RawMessage) error {
		var records []aijobs.Record
		if err := json.Unmarshal(data, &records); err != nil {
			return err
		}
		for _, r := range records {
			fmt.Fprintf(c.out, "%s: %s: %s\n", r.Key, r.Reply.State, r.Reply.Headline)
		}
		return nil
	})
}

// sessionKeepGoing turns Keep going on or off for a session, or prints its state.
func (c *CLI) sessionKeepGoing(ctx context.Context, args []string) error {
	fs := sessionFlags("keep-going")
	machine := fs.String("machine", "", machineFlagHelp)
	asJSON := fs.Bool("json", false, "print the raw counts as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) < 1 || len(pos) > 2 || (len(pos) == 2 && pos[1] != "on" && pos[1] != "off") {
		return sessionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	auto := session.SessionAuto{KeepGoing: true}
	if x.Auto != nil {
		auto = *x.Auto
	}
	if len(pos) == 2 {
		if err := s.call(ctx, http.MethodPut, sessionPath(x.ID, "/keep-going", q), session.KeepGoingSwitch{On: pos[1] == "on"}, &auto); err != nil {
			return err
		}
	}
	if *asJSON {
		return c.printJSON(auto)
	}
	state := "off"
	if auto.KeepGoing {
		state = "on"
	}
	fmt.Fprintf(c.out, "Keep going is %s for %s.\nAllowed: %d\nAnswered: %d\nIn a row: %d\n", state, x.ID, auto.Allowed, auto.Answered, auto.InRow)
	return nil
}

// sessionResume resumes a limited session now, or plans a resume at a time.
func (c *CLI) sessionResume(ctx context.Context, args []string) error {
	fs := sessionFlags("resume")
	atText := fs.String("at", "", "HH:MM or RFC 3339; the default is now")
	machine := fs.String("machine", "", machineFlagHelp)
	asJSON := fs.Bool("json", false, "print the raw session as JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) != 1 {
		return sessionUsageErr(nil)
	}
	loc := time.Local
	if c.zone != nil {
		loc = c.zone
	}
	now := time.Now()
	if c.clock != nil {
		now = c.clock()
	}
	var req session.ResumeRequest
	if *atText != "" {
		at, err := parseResumeAt(*atText, now, loc)
		if err != nil {
			return sessionUsageErr(err)
		}
		req.At = &at
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	x, q, err := s.at(ctx, pos[0], *machine, c.machine())
	if err != nil {
		return err
	}
	var out session.DaemonSession
	if err := s.call(ctx, http.MethodPost, sessionPath(x.ID, "/resume", q), req, &out); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(out)
	}
	label := out.ID
	if item, ok := session.ItemOf(out); ok {
		label = item
	}
	resumeAt := now
	if out.Limit != nil && out.Limit.ResumeAt != nil {
		resumeAt = *out.Limit.ResumeAt
	}
	fmt.Fprintf(c.out, "Resumes %s at %s.\n", label, resumeAt.In(loc).Format("15:04"))
	return nil
}

// parseResumeAt reads HH:MM in loc today, or an RFC 3339 time.
func parseResumeAt(text string, now time.Time, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("15:04", text, loc); err == nil {
		n := now.In(loc)
		return time.Date(n.Year(), n.Month(), n.Day(), t.Hour(), t.Minute(), 0, 0, loc), nil
	}
	return time.Time{}, errors.New("--at must be HH:MM or RFC 3339")
}

// sessionAccount records the explicit Claude account of a session, or shows the account of a
// session. The session is a harness session id, as $CLAUDE_CODE_SESSION_ID gives it.
func (c *CLI) sessionAccount(ctx context.Context, args []string) error {
	fs := sessionFlags("account")
	pos, err := workerParse(fs, args)
	if err != nil {
		return sessionUsageErr(err)
	}
	if len(pos) < 1 || len(pos) > 2 {
		return sessionUsageErr(nil)
	}
	if len(pos) == 2 {
		if err := settings.CheckAccountName(pos[1]); err != nil {
			return &ExitError{2, err}
		}
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	path := "/v1/session-accounts/" + url.PathEscape(pos[0])
	if len(pos) == 2 {
		var rec session.SessionAccount
		if err := s.call(ctx, http.MethodPut, path, map[string]string{"account": pos[1]}, &rec); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Recorded %s (%s) for %s.\n", rec.Account, rec.Source, rec.Session)
		return nil
	}
	var rec session.SessionAccount
	if err := s.call(ctx, http.MethodGet, path, nil, &rec); err != nil {
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
			fmt.Fprintln(c.out, "Not recorded.")
			return &ExitError{1, ErrSilent}
		}
		return err
	}
	fmt.Fprintf(c.out, "%s (%s)\n", rec.Account, rec.Source)
	return nil
}

// sessionHelp is the part of the main usage text for session.
const sessionHelp = `  oversire session ls [--machine M] [--json]           list the agent sessions of this machine, or of another machine of the group
  oversire session show <id|KEY> [--json]              show one session (a key finds the session of an item)
  oversire session ask <id|KEY> "<text>" [--timeout 3m] [--write] [--json]
                                                       send a text and print the reply of the turn (read-only unless --write)
  oversire session turns <id|KEY> [--machine M] [--after N] [--limit N] [--json]
                                                       show the turns of a chat session
  oversire session watch <id|KEY> [--view chat|terminal] [--after N] [--machine M]
                                                       print the live turns or screen until Ctrl-C
  oversire session handover <id|KEY> --view chat|terminal [--machine M]
                                                       move a session to the chat or the terminal view
  oversire session answer <id> --permission P --allow|--deny | --question Q --item I ("<text>" | --choice LABEL...) [--note N]
                                                       answer the open permission or question of a session
  oversire session start KEY [--root DIR] [--agent A] [--model M] [--in tab|workspace] [--note TEXT]
                                                       start an agent session for an item (a human only)
  oversire session plan KEY [KEY...] [--why TEXT]      start one Plan session for many items of one project, in the given order (a human only)
  oversire session options [--json]                    list the projects, agents and machines of a new session
  oversire session new --project P [--title T] [--agent A] [--machine M] [--intake] [--file PATH]... ["<prompt>"]
                                                       start a session with no item (a human only)
  oversire session send KEY "<text>"                   type a text into the agent terminal of an item (a human only)
  oversire session send --id <session> [--machine M] "<text>"
                                                       type a text into the agent terminal of a session (a human only)
  oversire session reveal KEY                          show the agent terminal of an item in Orca
  oversire session history KEY [--json]                read the turns of the session of an item
  oversire session tail KEY [--lines N]                read the last lines of the agent terminal of an item
  oversire session result approve|ask|hold|blocked|snooze KEY
                                                       act on the end-of-turn result of the session of an item
  oversire session refresh KEY... | --all              read the sessions again with AI and write their status
  oversire session keep-going <id|KEY> [on|off] [--machine M] [--json]
                                                       turn Keep going on or off for a session, or show its counts
  oversire session resume <id|KEY> [--at <HH:MM|RFC 3339>] [--machine M] [--json]
                                                       resume a limited session now, or plan a resume at a time
  oversire session stop <id|KEY> [--machine M]         stop the agent of a session (a human only)
  oversire session summary <id|KEY> [--new] [--machine M]
                                                       show the AI summary of a session (--new: write a new one)
  oversire session about <id|KEY> "<question>" [--machine M]
                                                       answer a question from the transcript of a session
  oversire session account <id> [<name>]             record or show the Claude account of a session (an optional override for a hand-started session)
`
