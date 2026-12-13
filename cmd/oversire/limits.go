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
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const limitsHelp = `  oversire limits [--refresh] [--json]                 show the plan limits of the agent accounts of the group
  oversire limits ack [ACCOUNT] [--window W] [--undo] [--harness H] [--session ID]
                                                       acknowledge the level of an account; no account: all
  oversire limits levels [--warn N] [--high N]         show or set Warn at and High at, in percent
`

const limitsUsage = `usage:
  oversire limits [--refresh] [--json]
  oversire limits ack [ACCOUNT] [--window W] [--undo] [--harness H] [--session ID]
  oversire limits levels [--warn N] [--high N]
ACCOUNT is the full id, its last 4 or more characters, or the secret scope/agent/KEY.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`

// limitsRefreshWait is the HTTP time limit of a list with --refresh: home asks each machine of the group.
const limitsRefreshWait = 40 * time.Second

func init() {
	addFamily(family{name: "limits", order: 367, usage: limitsHelp, run: (*cli).limits})
}

// limits shows the agent accounts of the group, or runs ack or levels.
func (c *cli) limits(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "ack":
			return c.limitsAck(ctx, args[1:])
		case "levels":
			return c.limitsLevels(ctx, args[1:])
		}
	}
	fs := flag.NewFlagSet("limits", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	refresh := fs.Bool("refresh", false, "read each machine of the group now")
	asJSON := fs.Bool("json", false, "print the page as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(limitsUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	path := "/v1/agent-accounts"
	if *refresh {
		path += "?refresh=1"
		d.http = &http.Client{Timeout: limitsRefreshWait}
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return limitsErr(err)
	}
	if *asJSON {
		_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var page wire.AgentAccountsPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	c.limitsPrinter().page(page)
	return nil
}

func (c *cli) limitsAck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("limits ack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	window := fs.String("window", "", "only this window, for example five_hour or weekly/opus")
	undo := fs.Bool("undo", false, "remove the acknowledges")
	harness := fs.String("harness", "", "the harness of the agent that acknowledges (default claude with a session)")
	session := fs.String("session", c.env("CLAUDE_CODE_SESSION_ID"), "the session id of the agent that acknowledges")
	// The account can stand before, between or after the flags.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return &exitError{2, fmt.Errorf("%w\n%s", err, limitsUsage)}
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(pos) > 1 {
		return &exitError{2, errors.New(limitsUsage)}
	}
	query := strings.Join(pos, "")
	req := wire.AgentAccountAckRequest{Window: *window, Undo: *undo, Via: "cli"}
	switch {
	case *session != "":
		req.Agent = cmp.Or(*harness, "claude") + "/" + *session
	case *harness != "":
		return &exitError{2, errors.New("The flag --harness needs --session.")}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if query != "" {
		var page wire.AgentAccountsPage
		if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
			return limitsErr(err)
		}
		a, err := findAccount(page.Accounts, query)
		if err != nil {
			return err
		}
		req.Account = a.ID
		if w, ok := windowOf(a, *window); ok && !*undo {
			// Acknowledge only the level that the user saw, not a higher level that comes later.
			if w.Level.Rank() < wire.AgentLevelWarn.Rank() {
				fmt.Fprintln(c.out, "Nothing to acknowledge.")
				return nil
			}
			req.Level = w.Level
		}
	}
	var res wire.AgentAccountAckResult
	if err := d.call(ctx, http.MethodPost, "/v1/agent-accounts/ack", req, &res); err != nil {
		return limitsErr(err)
	}
	n := len(res.Acks)
	switch {
	case *undo:
		fmt.Fprintf(c.out, "Removed %d acknowledge%s.\n", n, plural(n))
	case n == 0:
		fmt.Fprintln(c.out, "Nothing to acknowledge.")
	default:
		fmt.Fprintf(c.out, "Acknowledged %d window%s.\n", n, plural(n))
	}
	return nil
}

func (c *cli) limitsLevels(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("limits levels", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	warn := fs.Int("warn", 0, "Warn at, in percent")
	high := fs.Int("high", 0, "High at, in percent")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(limitsUsage)}
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page wire.AgentAccountsPage
	if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
		return limitsErr(err)
	}
	lv := page.Levels
	if len(set) > 0 {
		if set["warn"] {
			lv.WarnAt = *warn
		}
		if set["high"] {
			lv.HighAt = *high
		}
		if err := agentaccount.CheckLevels(lv); err != nil {
			return &exitError{2, err}
		}
		lv.Via = "cli"
		if err := d.call(ctx, http.MethodPut, "/v1/agent-accounts/levels", lv, &lv); err != nil {
			return limitsErr(err)
		}
	}
	fmt.Fprintf(c.out, "Warn at %d%%, High at %d%%.\n", lv.WarnAt, lv.HighAt)
	return nil
}

// limitsErr gives exit 3 when no daemon answers, and a clear text for a daemon with no agent accounts.
func limitsErr(err error) error {
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon does not keep agent accounts. Update it: oversire update")
	}
	return err
}

// findAccount finds one account by its full id, the end of its id (with or without …), or a secret scope/agent/KEY.
func findAccount(accounts []wire.AgentAccount, q string) (wire.AgentAccount, error) {
	if i := slices.IndexFunc(accounts, func(a wire.AgentAccount) bool { return a.ID == q }); i >= 0 {
		return accounts[i], nil
	}
	var match []wire.AgentAccount
	if strings.Count(q, "/") == 2 {
		for _, a := range accounts {
			if slices.ContainsFunc(a.Origins, func(o wire.AgentAccountOrigin) bool {
				return o.Kind == wire.OriginSecret && o.Scope+"/"+o.Agent+"/"+o.Key == q
			}) {
				match = append(match, a)
			}
		}
	} else {
		end := strings.TrimPrefix(q, "…")
		if len(end) < 4 {
			return wire.AgentAccount{}, &exitError{2, fmt.Errorf("Give the account with 4 or more characters, not %q.", q)}
		}
		for _, a := range accounts {
			if strings.HasSuffix(a.ID, end) {
				match = append(match, a)
			}
		}
	}
	switch len(match) {
	case 0:
		return wire.AgentAccount{}, fmt.Errorf("No agent account %s.", q)
	case 1:
		return match[0], nil
	}
	ids := make([]string, len(match))
	for i, a := range match {
		ids[i] = a.ID
	}
	return wire.AgentAccount{}, &exitError{2, fmt.Errorf("%s matches more than one account: %s. Give more characters.", q, strings.Join(ids, ", "))}
}

func windowOf(a wire.AgentAccount, ref string) (wire.AgentLimitWindow, bool) {
	if ref == "" || a.Limits == nil {
		return wire.AgentLimitWindow{}, false
	}
	i := slices.IndexFunc(a.Limits.Windows, func(w wire.AgentLimitWindow) bool { return w.Ref() == ref })
	if i < 0 {
		return wire.AgentLimitWindow{}, false
	}
	return a.Limits.Windows[i], true
}

// limitsPrinter writes the text of the page. Times are relative to now and in loc.
type limitsPrinter struct {
	w   io.Writer
	now time.Time
	loc *time.Location
}

func (c *cli) limitsPrinter() limitsPrinter {
	p := limitsPrinter{w: c.out, now: time.Now(), loc: c.zone}
	if c.clock != nil {
		p.now = c.clock()
	}
	if p.loc == nil {
		p.loc = time.Local
	}
	return p
}

var levelMarks = map[wire.AgentLimitLevel]string{
	wire.AgentLevelWarn: "▲ Warn", wire.AgentLevelHigh: "◆ High", wire.AgentLevelReached: "■ Reached", wire.AgentLevelOK: "ok",
}

func (p limitsPrinter) page(page wire.AgentAccountsPage) {
	if len(page.Accounts) == 0 {
		fmt.Fprintln(p.w, "No agent accounts.")
	}
	for _, a := range page.Accounts {
		p.account(a, slices.ContainsFunc(page.Acks, func(k wire.AgentAccountAck) bool { return k.Account == a.ID }))
	}
	text := fmt.Sprintf("Levels: Warn at %d%%, High at %d%%.", page.Levels.WarnAt, page.Levels.HighAt)
	if page.Home != "" {
		text += " Home: " + page.Home + "."
	}
	fmt.Fprintln(p.w, text)
}

func (p limitsPrinter) account(a wire.AgentAccount, acked bool) {
	mark := cmp.Or(levelMarks[a.Level], "unknown")
	name := strings.TrimSpace(title(a.Harness) + " " + title(a.Plan))
	head := []string{fmt.Sprintf("%-9s", mark), name + " " + shortID(a)}
	if len(a.Machines) > 0 {
		head = append(head, "on "+strings.Join(a.Machines, ", "))
	} else {
		head = append(head, "a secret on home")
	}
	if acked {
		head = append(head, "acknowledged")
	}
	fmt.Fprintln(p.w, strings.Join(head, "  "))
	if a.Limits != nil {
		width := 0
		for _, w := range a.Limits.Windows {
			width = max(width, len(w.Ref()))
		}
		for _, w := range a.Limits.Windows {
			p.window(w, width)
		}
		if a.Limits.Rejected {
			fmt.Fprintln(p.w, "  the vendor refused the last call on a limit")
		}
	}
	if e := a.Error; e != nil {
		fmt.Fprintf(p.w, "  error: %s\n", strings.TrimSuffix(e.Code+": "+e.Message, ": "))
	}
}

func (p limitsPrinter) window(w wire.AgentLimitWindow, width int) {
	used := percent(w.UsedPercent)
	if w.Below > 0 {
		used = "<" + percent(w.Below)
	}
	line := fmt.Sprintf("  %-*s  %5s", width, w.Ref(), used)
	if mark := levelMarks[w.Level]; mark != "" && w.Level != wire.AgentLevelOK {
		line += "  " + mark
	}
	if w.ResetsAt != nil {
		line += "  resets " + p.clock(*w.ResetsAt)
	}
	if w.FullAt != nil {
		line += "  full in ~" + span(w.FullAt.Sub(p.now))
	}
	fmt.Fprintln(p.w, line)
}

// percent gives 82% or 12.5%.
func percent(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + "%"
}

// clock gives a time of day, with the day when it is not today, and the time until it.
func (p limitsPrinter) clock(t time.Time) string {
	t, now := t.In(p.loc), p.now.In(p.loc)
	text := t.Format("15:04")
	if y, m, d := t.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
		text = t.Format("Mon 2 Jan 15:04")
	}
	if d := t.Sub(p.now); d > 0 {
		text += " (in " + span(d) + ")"
	}
	return text
}

// span gives a short duration: 40m, 2h 5m or 3d 4h.
func span(d time.Duration) string {
	d = max(d, 0).Round(time.Minute)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
}

// shortID gives … and the last 4 characters of the id, or scope/agent/KEY for an account with only secret origins.
func shortID(a wire.AgentAccount) string {
	secret := len(a.Origins) > 0 && !slices.ContainsFunc(a.Origins, func(o wire.AgentAccountOrigin) bool { return o.Kind != wire.OriginSecret })
	if secret {
		o := a.Origins[0]
		return o.Scope + "/" + o.Agent + "/" + o.Key
	}
	id := []rune(a.ID)
	return "…" + string(id[max(len(id)-4, 0):])
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
