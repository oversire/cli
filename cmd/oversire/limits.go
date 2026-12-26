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

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	sessionbook "github.com/oversire/cli/internal/session"
)

const limitsUsage = `usage:
  oversire agent account limits [ACCOUNT] [--refresh] [--json]
  oversire agent account limits ack [ACCOUNT] [--window W] [--undo] [--harness H] [--session ID]
  oversire agent account limits levels [--warn N] [--high N]
ACCOUNT is a defined account (claude:btd or btd), a full id, its last 4 or more characters, or the secret scope/agent/KEY.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`

// limitsRefreshWait is the HTTP time limit of a list with --refresh: home asks each machine of the group.
const limitsRefreshWait = 40 * time.Second

// limitsOld runs the old name oversire limits. It names the new command, then runs it.
func (c *cli) limitsOld(ctx context.Context, args []string) error {
	fmt.Fprintln(c.stderr(), "oversire limits is an old name. Use: oversire agent account limits")
	return c.agent(ctx, append([]string{"account", "limits"}, args...))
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
	if err := fs.Parse(args); err != nil || fs.NArg() > 1 {
		return &exitError{2, errors.New(limitsUsage)}
	}
	d, err := c.agentClient()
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
	if fs.NArg() == 0 && *asJSON {
		_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var page agent.AgentAccountsPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if fs.NArg() == 1 {
		found, err := observedAccounts(page, fs.Arg(0))
		if err != nil {
			return err
		}
		page.Accounts = found
		if *asJSON {
			return json.NewEncoder(c.out).Encode(page)
		}
	}
	c.limitsPrinter().page(page)
	return nil
}

func (c *cli) limitsAck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("limits ack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	window := fs.String("window", "", "only this window, for example five_hour or weekly/opus")
	undo := fs.Bool("undo", false, "remove the acknowledges")
	harness := fs.String("harness", "", "the harness of the agent that acknowledges (default: the harness of the env, else claude)")
	session := fs.String("session", c.agentSession().id, "the session id of the agent that acknowledges")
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
	req := agent.AgentAccountAckRequest{Window: *window, Undo: *undo, Via: "cli"}
	switch {
	case *session != "":
		req.Agent = cmp.Or(*harness, c.agentSession().harness, "claude") + "/" + *session
	case *harness != "":
		return &exitError{2, errors.New("The flag --harness needs --session.")}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	targets := []agent.AgentAccount{{}}
	if query != "" {
		var page agent.AgentAccountsPage
		if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
			return limitsErr(err)
		}
		if targets, err = observedAccounts(page, query); err != nil {
			return err
		}
	}
	n, err := d.acknowledge(ctx, req, targets)
	if err != nil {
		return limitsErr(err)
	}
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

// acknowledge sends the acknowledge of each account and gives the count of the windows.
func (d daemonClient) acknowledge(ctx context.Context, req agent.AgentAccountAckRequest, targets []agent.AgentAccount) (int, error) {
	n := 0
	for _, a := range targets {
		r := req
		r.Account = a.ID
		if w, ok := windowOf(a, req.Window); ok && !req.Undo {
			// Acknowledge only the level that the user saw, not a higher level that comes later.
			if w.Level.Rank() < agent.AgentLevelWarn.Rank() {
				continue
			}
			r.Level = w.Level
		}
		var res agent.AgentAccountAckResult
		if err := d.call(ctx, http.MethodPost, "/v1/agent-accounts/ack", r, &res); err != nil {
			return 0, err
		}
		n += len(res.Acks)
	}
	return n, nil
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
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var page agent.AgentAccountsPage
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
	if errors.Is(err, sessionbook.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon does not keep agent accounts. Update it: oversire update")
	}
	return err
}

// observedAccounts finds the observed accounts that q names. q is an observed account (see findAccount), or a defined account:
// the full id or the name after the colon. A defined account gives the observed accounts that link to it.
func observedAccounts(page agent.AgentAccountsPage, q string) ([]agent.AgentAccount, error) {
	if i := slices.IndexFunc(page.Accounts, func(a agent.AgentAccount) bool { return a.ID == q }); i >= 0 {
		return page.Accounts[i : i+1], nil
	}
	var defs []agent.AgentAccountView
	for _, v := range page.Defined {
		if _, name, _ := strings.Cut(v.Def.ID, ":"); v.Def.ID == q || name == q {
			defs = append(defs, v)
		}
	}
	switch {
	case len(defs) > 1:
		ids := make([]string, len(defs))
		for i, v := range defs {
			ids[i] = v.Def.ID
		}
		return nil, &exitError{2, fmt.Errorf("%s matches more than one account: %s. Give the full id.", q, strings.Join(ids, ", "))}
	case len(defs) == 1:
		var out []agent.AgentAccount
		for _, a := range page.Accounts {
			if slices.Contains(defs[0].Observed, a.ID) {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("The account %s has no limits yet. Run: oversire agent account check %s", defs[0].Def.ID, defs[0].Def.ID)
		}
		return out, nil
	}
	a, err := findAccount(page.Accounts, q)
	if err != nil {
		return nil, err
	}
	return []agent.AgentAccount{a}, nil
}

// findAccount finds one account by its full id, the end of its id (with or without …), or a secret scope/agent/KEY.
func findAccount(accounts []agent.AgentAccount, q string) (agent.AgentAccount, error) {
	if i := slices.IndexFunc(accounts, func(a agent.AgentAccount) bool { return a.ID == q }); i >= 0 {
		return accounts[i], nil
	}
	var match []agent.AgentAccount
	if strings.Count(q, "/") == 2 {
		for _, a := range accounts {
			if slices.ContainsFunc(a.Origins, func(o agent.AgentAccountOrigin) bool {
				return o.Kind == agent.OriginSecret && o.Scope+"/"+o.Agent+"/"+o.Key == q
			}) {
				match = append(match, a)
			}
		}
	} else {
		end := strings.TrimPrefix(q, "…")
		if len(end) < 4 {
			return agent.AgentAccount{}, &exitError{2, fmt.Errorf("Give the account with 4 or more characters, not %q.", q)}
		}
		for _, a := range accounts {
			if strings.HasSuffix(a.ID, end) {
				match = append(match, a)
			}
		}
	}
	switch len(match) {
	case 0:
		return agent.AgentAccount{}, fmt.Errorf("No agent account %s.", q)
	case 1:
		return match[0], nil
	}
	ids := make([]string, len(match))
	for i, a := range match {
		ids[i] = a.ID
	}
	return agent.AgentAccount{}, &exitError{2, fmt.Errorf("%s matches more than one account: %s. Give more characters.", q, strings.Join(ids, ", "))}
}

func windowOf(a agent.AgentAccount, ref string) (agent.AgentLimitWindow, bool) {
	if ref == "" || a.Limits == nil {
		return agent.AgentLimitWindow{}, false
	}
	i := slices.IndexFunc(a.Limits.Windows, func(w agent.AgentLimitWindow) bool { return w.Ref() == ref })
	if i < 0 {
		return agent.AgentLimitWindow{}, false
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

var levelMarks = map[agent.AgentLimitLevel]string{ //nolint:gochecknoglobals // a constant table
	agent.AgentLevelWarn: "▲ Warn", agent.AgentLevelHigh: "◆ High", agent.AgentLevelReached: "■ Reached", agent.AgentLevelOK: "ok",
}

func (p limitsPrinter) page(page agent.AgentAccountsPage) {
	if len(page.Accounts) == 0 {
		fmt.Fprintln(p.w, "No agent accounts.")
	}
	for _, a := range page.Accounts {
		p.account(a, slices.ContainsFunc(page.Acks, func(k agent.AgentAccountAck) bool { return k.Account == a.ID }))
	}
	text := fmt.Sprintf("Levels: Warn at %d%%, High at %d%%.", page.Levels.WarnAt, page.Levels.HighAt)
	if page.Home != "" {
		text += " Home: " + page.Home + "."
	}
	fmt.Fprintln(p.w, text)
}

func (p limitsPrinter) account(a agent.AgentAccount, acked bool) {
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

func (p limitsPrinter) window(w agent.AgentLimitWindow, width int) {
	used := percent(w.UsedPercent)
	if w.Below > 0 {
		used = "<" + percent(w.Below)
	}
	line := fmt.Sprintf("  %-*s  %5s", width, w.Ref(), used)
	if mark := levelMarks[w.Level]; mark != "" && w.Level != agent.AgentLevelOK {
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
	text := p.at(t)
	if d := t.Sub(p.now); d > 0 {
		text += " (in " + span(d) + ")"
	}
	return text
}

// at gives a time of day, with the day when it is not today.
func (p limitsPrinter) at(t time.Time) string {
	t, now := t.In(p.loc), p.now.In(p.loc)
	if y, m, d := t.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
		return t.Format("Mon 2 Jan 15:04")
	}
	return t.Format("15:04")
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
func shortID(a agent.AgentAccount) string {
	secret := len(a.Origins) > 0 && !slices.ContainsFunc(a.Origins, func(o agent.AgentAccountOrigin) bool { return o.Kind != agent.OriginSecret })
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
