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
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/flow/pace"
	sessionbook "github.com/oversire/cli/internal/session"
)

const paceUsage = `usage:
  oversire pace [ACCOUNT] [--json]
  oversire pace set [--account A] [--reserve] KIND=N... [--margin N] [--at-reserve park|hold] [--wake pace|reset] [--for runs,autopilot,delegated]
  oversire pace on|off [--account A]
  oversire pace gate [--account ID] [--json]
  oversire pace wait [--session ID] [--timeout 8m] [--json]
ACCOUNT and A are a defined account (claude:btd or btd), a full id, its last 4 or more characters, or the secret scope/agent/KEY.
KIND is 5h, week or month, and N is 0 to 90. With --account, pace set takes only --reserve.
The home daemon keeps the settings. A change applies at once.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon. pace gate: 4 park. pace wait: 3 timeout.`

const paceHelp = `  oversire pace [ACCOUNT] [--json]                     show the pace of each agent account: on pace, ahead, at the reserve, off, not read or read failed
  oversire pace set [--account A] KIND=N... [--margin N] ...
                                                       set the reserve, the margin, the action at the reserve, the wake or the works that pacing holds
  oversire pace on|off [--account A]                   turn pacing on or off, for all accounts or for one
  oversire pace gate [--account ID] [--json]           ask the pace at a safe point: go or park (a worker runs it)
  oversire pace wait [--session ID] [--timeout 8m] [--json]
                                                       block until the pace says go, then list the parked workers to continue (exit 3: timeout)
`

// paceWorkNames maps the words of --for to the kinds of work.
//
//nolint:gochecknoglobals // a constant table
var paceWorkNames = map[string]pace.PaceWork{"runs": pace.PaceWorkRun, "autopilot": pace.PaceWorkAutopilot, "delegated": pace.PaceWorkDelegated}

//nolint:gochecknoglobals // a constant table
var paceMarks = map[pace.PaceLevel]string{
	pace.PaceOnPace: "● On pace", pace.PaceAhead: "▲ Ahead", pace.PaceAtReserve: "‖ At reserve",
	pace.PaceOff: "○ Off", pace.PaceUnread: "? Not read", pace.PaceFailed: "? Read failed",
}

// pace shows the pace of the accounts, changes the settings, or answers a worker that asks the pace.
func (c *cli) pace(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "set":
			return c.paceSet(ctx, args[1:])
		case "on", "off":
			return c.paceSwitch(ctx, args[0] == "on", args[1:])
		case "gate":
			return c.paceGate(ctx, args[1:])
		case "wait":
			return c.paceWait(ctx, args[1:])
		}
	}
	return c.paceStatus(ctx, args)
}

// exitPacePark ends `pace gate` after the park text. 0 is go.
const exitPacePark = 4

// paceGate asks the daemon whether the caller, a worker that OverSire started, goes on or parks. The worker runs it
// at each safe point. Exit 0: go (slow is a go). Exit 4: park. A daemon that does not answer, or has no gate, lets
// the worker go on: a failed check never parks work.
func (c *cli) paceGate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pace gate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	account := fs.String("account", "", "the agent account of this session, when the daemon cannot know it")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(paceUsage)}
	}
	wd, err := c.workdir()
	if err != nil {
		return err
	}
	s := c.agentSession()
	req := pace.PaceGateRequest{Harness: s.harness, Session: s.id, OversireSession: c.env("OVERSIRE_SESSION"), PaneKey: c.orcaEnv("ORCA_PANE_KEY"),
		Cwd: wd, Account: *account}
	if _, name, ok := sessionbook.GroupOf(wd); ok {
		req.Key = name
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var a pace.PaceGateAnswer
	if err := d.call(ctx, http.MethodPost, "/v1/pace/gate", req, &a); err != nil {
		if de, ok := errors.AsType[*daemonError](err); !errors.Is(err, sessionbook.ErrNoDaemon) && (!ok || de.Status != http.StatusNotFound || !de.Plain) {
			return err
		}
		if *asJSON {
			return json.NewEncoder(c.out).Encode(pace.PaceGateAnswer{Verdict: pace.PaceGo, Note: "no pace answer"})
		}
		fmt.Fprintln(c.out, "? no pace answer · go on")
		return nil
	}
	if *asJSON {
		if err := json.NewEncoder(c.out).Encode(a); err != nil {
			return err
		}
	} else {
		c.limitsPrinter().paceGate(a)
	}
	if a.Verdict == pace.PacePark {
		return &exitError{exitPacePark, errSilent}
	}
	return nil
}

// paceWait blocks until the pace says go to the conductor, then lists the parked subagents that it continues. The
// daemon holds each call for at most 25 s, so the loop calls it again. Exit 0: go. Exit 3: the timeout, after the
// wait line.
func (c *cli) paceWait(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pace wait", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.String("session", c.agentSession().id, "the session id of the conductor; the default is the session of this process")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "the longest wait, up to "+maxWaitTimeout.String())
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *timeout <= 0 || *timeout > maxWaitTimeout {
		return &exitError{2, errors.New(paceUsage)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	q := url.Values{}
	if *session != "" {
		q.Set("session", *session)
	}
	deadline := time.Now().Add(*timeout)
	var a pace.PaceWakeAnswer
	for {
		left := time.Until(deadline).Round(time.Millisecond)
		if left <= 0 {
			if err := c.printPaceWake(a, *asJSON); err != nil {
				return err
			}
			return &exitError{exitWaitTimeout, errSilent}
		}
		q.Set("max", min(left, pace.MaxWait).String())
		began := time.Now()
		if err := d.call(ctx, http.MethodGet, "/v1/pace/wait?"+q.Encode(), nil, &a); err != nil {
			return paceErr(err)
		}
		if a.Verdict == pace.PaceGo {
			return c.printPaceWake(a, *asJSON)
		}
		// A call that answers wait at once must not spin.
		if gap := c.waits.floor - time.Since(began); gap > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(gap, time.Until(deadline))):
			}
		}
	}
}

func (c *cli) printPaceWake(a pace.PaceWakeAnswer, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(c.out).Encode(a)
	}
	c.limitsPrinter().paceWake(a)
	return nil
}

func (c *cli) paceStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pace", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the page as JSON")
	// The account can stand before, between or after the flags.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return &exitError{2, errors.New(paceUsage)}
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(pos) > 1 {
		return &exitError{2, errors.New(paceUsage)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/pace", nil, &raw); err != nil {
		return paceErr(err)
	}
	if len(pos) == 0 && *asJSON {
		_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var page pace.PacePage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if len(pos) == 1 {
		ids, err := c.paceAccountIDs(ctx, d, pos[0])
		if err != nil {
			return err
		}
		page.Accounts = slices.DeleteFunc(page.Accounts, func(st pace.PaceState) bool { return !slices.Contains(ids, st.Account) })
		if *asJSON {
			return json.NewEncoder(c.out).Encode(page)
		}
	}
	c.limitsPrinter().pace(page)
	return nil
}

// paceAccountIDs gives the ids of the observed accounts that q names (observedAccounts).
func (c *cli) paceAccountIDs(ctx context.Context, d daemonClient, q string) ([]string, error) {
	var page agent.AgentAccountsPage
	if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
		return nil, paceErr(err)
	}
	found, err := observedAccounts(page, q)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(found))
	for i, a := range found {
		ids[i] = a.ID
	}
	return ids, nil
}

// reserveFlags is the --reserve flag of pace set. Give it more than one time for more kinds.
type reserveFlags []string

func (r *reserveFlags) String() string     { return strings.Join(*r, ",") }
func (r *reserveFlags) Set(v string) error { *r = append(*r, v); return nil }

// paceSetCall is one call of pace set.
type paceSetCall struct {
	account, atReserve, wake, works string
	margin                          int
	reserve                         pace.PaceReserve
	kinds                           map[string]bool // the kinds that reserve sets
	given                           map[string]bool // the flags of the call
}

func parsePaceSet(args []string) (*paceSetCall, error) {
	fs := flag.NewFlagSet("pace set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	a := &paceSetCall{given: map[string]bool{}}
	var reserves reserveFlags
	fs.StringVar(&a.account, "account", "", "set the reserve of this account only")
	fs.Var(&reserves, "reserve", "KIND=N, for example 5h=20. The pairs can also stand after the flags")
	fs.IntVar(&a.margin, "margin", 0, "the margin in points, 0 to 20")
	fs.StringVar(&a.atReserve, "at-reserve", "", "park stops the workers at the reserve; hold makes only new starts wait")
	fs.StringVar(&a.wake, "wake", "", "pace wakes the workers when the account is on pace; reset wakes them at the reset")
	fs.StringVar(&a.works, "for", "", "the works that pacing holds, from runs, autopilot and delegated")
	if err := fs.Parse(args); err != nil {
		return nil, &exitError{2, errors.New(paceUsage)}
	}
	var err error
	if a.reserve, a.kinds, err = parseReserve(append(reserves, fs.Args()...)); err != nil {
		return nil, &exitError{2, fmt.Errorf("%w\n%s", err, paceUsage)}
	}
	fs.Visit(func(f *flag.Flag) { a.given[f.Name] = true })
	if len(a.kinds) == 0 && !a.whole() {
		return nil, &exitError{2, errors.New(paceUsage)}
	}
	return a, nil
}

// whole tells if the call has a setting that only all accounts have.
func (a *paceSetCall) whole() bool {
	return a.given["margin"] || a.given["at-reserve"] || a.given["wake"] || a.given["for"]
}

// applies reads the words of --for.
func (a *paceSetCall) applies() (pace.PaceApplies, error) {
	var applies pace.PaceApplies
	if !a.given["for"] {
		return applies, nil
	}
	for _, w := range strings.Split(a.works, ",") {
		work, ok := paceWorkNames[w]
		if !ok {
			return applies, &exitError{2, fmt.Errorf("The work %q is not valid. Use runs, autopilot or delegated.\n%s", w, paceUsage)}
		}
		switch work {
		case pace.PaceWorkRun:
			applies.Runs = true
		case pace.PaceWorkAutopilot:
			applies.Autopilot = true
		case pace.PaceWorkDelegated:
			applies.Delegated = true
		}
	}
	return applies, nil
}

// apply changes s for the accounts of ids. The id "" is the settings of all accounts.
func (a *paceSetCall) apply(s *pace.PaceSettings, ids []string, applies pace.PaceApplies) {
	if a.given["margin"] {
		s.Margin = a.margin
	}
	if a.given["at-reserve"] {
		s.AtReserve = pace.PaceAtReserveMode(a.atReserve)
	}
	if a.given["wake"] {
		s.Wake = pace.PaceWake(a.wake)
	}
	if a.given["for"] {
		s.Applies = applies
	}
	for _, id := range ids {
		if len(a.kinds) == 0 {
			continue
		}
		if id == "" {
			s.Reserve = mergeReserve(s.Reserve, a.reserve, a.kinds)
			continue
		}
		a.applyAccount(s, id)
	}
}

func (a *paceSetCall) applyAccount(s *pace.PaceSettings, id string) {
	i := slices.IndexFunc(s.Accounts, func(st pace.PaceAccountSetting) bool { return st.Account == id })
	if i < 0 {
		s.Accounts = append(s.Accounts, pace.PaceAccountSetting{Account: id})
		i = len(s.Accounts) - 1
	}
	r := s.Reserve // an account starts from the settings
	if own := s.Accounts[i].Reserve; own != nil {
		r = *own
	}
	r = mergeReserve(r, a.reserve, a.kinds)
	s.Accounts[i].Off, s.Accounts[i].Reserve = false, &r
}

func (c *cli) paceSet(ctx context.Context, args []string) error {
	a, err := parsePaceSet(args)
	if err != nil {
		return err
	}
	ids := []string{""} // "": the settings of all accounts
	if a.account != "" {
		if len(a.kinds) == 0 || a.whole() {
			return &exitError{2, errors.New("With --account, give only --reserve.\n" + paceUsage)}
		}
		d, err := c.agentClient()
		if err != nil {
			return err
		}
		if ids, err = c.paceAccountIDs(ctx, d, a.account); err != nil {
			return err
		}
	}
	applies, err := a.applies()
	if err != nil {
		return err
	}
	out, err := c.paceChange(ctx, func(s *pace.PaceSettings) { a.apply(s, ids, applies) })
	if err != nil {
		return err
	}
	c.printPaceSet(a, ids, out)
	return nil
}

// printPaceSet prints each setting that the call changed, from the answer of the daemon.
func (c *cli) printPaceSet(a *paceSetCall, ids []string, out pace.PaceSettings) {
	if len(a.kinds) > 0 {
		if ids[0] == "" {
			fmt.Fprintf(c.out, "Reserve: %s.\n", reserveText(out.Reserve))
		}
		for _, id := range ids {
			i := slices.IndexFunc(out.Accounts, func(st pace.PaceAccountSetting) bool { return st.Account == id })
			if i < 0 || out.Accounts[i].Reserve == nil {
				continue
			}
			fmt.Fprintf(c.out, "%s keeps %s for you.\n", shortID(agent.AgentAccount{ID: id}), reserveText(*out.Accounts[i].Reserve))
		}
	}
	if a.given["margin"] {
		fmt.Fprintf(c.out, "Margin: %d points.\n", out.Margin)
	}
	if a.given["at-reserve"] {
		fmt.Fprintf(c.out, "At the reserve: %s.\n", paceAtReserveText(out.AtReserve))
	}
	if a.given["wake"] {
		fmt.Fprintf(c.out, "Wake: %s.\n", paceWakeText(out.Wake))
	}
	if a.given["for"] {
		fmt.Fprintf(c.out, "Pacing holds %s.\n", paceWorksText(out.Applies))
	}
}

// paceSwitch turns pacing on or off, for all accounts or for one. On one account, on removes its setting.
func (c *cli) paceSwitch(ctx context.Context, on bool, args []string) error {
	fs := flag.NewFlagSet("pace on|off", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	account := fs.String("account", "", "this account only")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(paceUsage)}
	}
	ids := []string{""} // "": the switch of all accounts
	if *account != "" {
		d, err := c.agentClient()
		if err != nil {
			return err
		}
		if ids, err = c.paceAccountIDs(ctx, d, *account); err != nil {
			return err
		}
	}
	out, err := c.paceChange(ctx, func(s *pace.PaceSettings) {
		for _, id := range ids {
			if id == "" {
				s.On = on
				continue
			}
			s.Accounts = slices.DeleteFunc(s.Accounts, func(a pace.PaceAccountSetting) bool { return a.Account == id })
			if !on {
				s.Accounts = append(s.Accounts, pace.PaceAccountSetting{Account: id, Off: true})
			}
		}
	})
	if err != nil {
		return err
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = shortID(agent.AgentAccount{ID: id})
	}
	switch {
	case ids[0] == "":
		fmt.Fprintf(c.out, "Pacing is %s.\n", onOff(out.On))
	case on:
		verb := "follows"
		if len(ids) > 1 {
			verb = "follow"
		}
		fmt.Fprintf(c.out, "%s %s the pace settings again.\n", strings.Join(names, ", "), verb)
	default:
		fmt.Fprintf(c.out, "Pacing is off for %s.\n", strings.Join(names, ", "))
	}
	return nil
}

// paceChange reads the settings, changes them and writes them with the revision. A stale revision gets one more try.
func (c *cli) paceChange(ctx context.Context, apply func(*pace.PaceSettings)) (pace.PaceSettings, error) {
	d, err := c.agentClient()
	if err != nil {
		return pace.PaceSettings{}, err
	}
	for try := 0; ; try++ {
		var page pace.PacePage
		if err := d.call(ctx, http.MethodGet, "/v1/pace", nil, &page); err != nil {
			return pace.PaceSettings{}, paceErr(err)
		}
		s := page.Settings
		apply(&s)
		if err := s.Validate(); err != nil {
			return pace.PaceSettings{}, &exitError{2, err}
		}
		var out pace.PaceSettings
		err := d.call(ctx, http.MethodPut, "/v1/pace/settings?by=cli", s, &out)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return pace.PaceSettings{}, paceErr(err)
		}
		return out, nil
	}
}

// paceErr gives exit 3 when no daemon answers, and a clear text for a daemon that has no pacing.
func paceErr(err error) error {
	if errors.Is(err, sessionbook.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon has no pacing. Update it: oversire update")
	}
	return err
}

// parseReserve reads KIND=N pairs. gives gives the kinds that are set.
func parseReserve(args []string) (pace.PaceReserve, map[string]bool, error) {
	var r pace.PaceReserve
	set := map[string]bool{}
	for _, a := range args {
		kind, value, _ := strings.Cut(a, "=")
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > 90 || !slices.Contains([]string{"5h", "week", "month"}, kind) {
			return r, nil, fmt.Errorf("The reserve %q is not valid. Use KIND=N with KIND 5h, week or month, and N 0 to 90, for example 5h=20.", a)
		}
		switch kind {
		case "5h":
			r.FiveHour = n
		case "week":
			r.Week = n
		default:
			r.Month = n
		}
		set[kind] = true
	}
	return r, set, nil
}

// mergeReserve gives base with the kinds that are set in r.
func mergeReserve(base, r pace.PaceReserve, set map[string]bool) pace.PaceReserve {
	if set["5h"] {
		base.FiveHour = r.FiveHour
	}
	if set["week"] {
		base.Week = r.Week
	}
	if set["month"] {
		base.Month = r.Month
	}
	return base
}

// pace writes the page of oversire pace.
func (p limitsPrinter) pace(page pace.PacePage) {
	s := page.Settings
	fmt.Fprintf(p.w, "Pacing %s · keep %s for you · margin %d points\n", onOff(s.On), reserveText(s.Reserve), s.Margin)
	fmt.Fprintf(p.w, "At the reserve: %s · wake: %s · pacing holds %s\n", paceAtReserveText(s.AtReserve), paceWakeText(s.Wake), paceWorksText(s.Applies))
	if len(page.Accounts) == 0 {
		fmt.Fprintln(p.w, "No agent accounts.")
	}
	held, width := 0, 0
	for _, st := range page.Accounts {
		if st.State.HoldsStarts() {
			held++
		}
		for _, w := range st.Windows {
			width = max(width, len(w.Ref))
		}
	}
	for _, st := range page.Accounts {
		p.paceAccount(st, width)
	}
	starts := "New automatic starts"
	if _, all := paceWorks(s.Applies); !all {
		starts = "New starts of " + paceWorksText(s.Applies)
	}
	if held > 0 {
		fmt.Fprintf(p.w, "%s wait on %d account%s.", starts, held, plural(held))
	} else {
		fmt.Fprintf(p.w, "%s go.", starts)
	}
	if page.Home != "" {
		fmt.Fprintf(p.w, " Home: %s.", page.Home)
	}
	fmt.Fprintln(p.w)
}

func (p limitsPrinter) paceAccount(st pace.PaceState, width int) {
	head := []string{fmt.Sprintf("%-12s", cmp.Or(paceMarks[st.State], "? Unknown")),
		strings.TrimSpace(title(st.Harness)+" "+title(st.Plan)) + " " + shortID(agent.AgentAccount{ID: st.Account})}
	if len(st.Machines) > 0 {
		head = append(head, "on "+strings.Join(st.Machines, ", "))
	} else {
		head = append(head, "a secret on home")
	}
	if note := paceNote(st); note != "" {
		head = append(head, note)
	}
	fmt.Fprintln(p.w, strings.Join(head, "  "))
	for _, w := range st.Windows {
		p.paceWindow(w, width)
	}
}

// paceNote tells how an account takes the settings, or why it is not paced.
func paceNote(st pace.PaceState) string {
	switch {
	case st.Override == pace.PaceOverrideCustom:
		return "keeps " + reserveText(st.Reserve) + " for you"
	case st.State == pace.PaceOff && st.Override == pace.PaceOverrideOff:
		return "pacing is off for this account"
	case st.State == pace.PaceOff:
		return "pacing is off"
	case st.State == pace.PaceUnread:
		return "no quota: not paced"
	case st.State == pace.PaceFailed:
		return "the last read failed or is too old: new starts wait"
	}
	return ""
}

func (p limitsPrinter) paceWindow(w pace.PaceWindow, width int) {
	line := fmt.Sprintf("  %-*s  %5s", width, w.Ref, percent(w.Used))
	switch {
	case w.Minutes <= 0:
		line += "  no length: not paced"
	case w.ResetsAt == nil:
		line += "  no reset time: not paced"
	default:
		line += "  line " + percent(w.Line)
		if w.State == pace.PaceAtReserve {
			line += "  at the reserve"
		}
		line += "  resets " + p.clock(*w.ResetsAt)
		if w.State == pace.PaceAhead && w.Until != nil {
			line += "  on pace at ~" + p.at(*w.Until)
		}
		if w.ReserveAt != nil && w.State != pace.PaceAtReserve {
			line += "  reserve at ~" + p.at(*w.ReserveAt)
		}
	}
	fmt.Fprintln(p.w, line)
}

// paceGate writes the answer of `oversire pace gate`. The registered line tells a new worker how the daemon knows it.
func (p limitsPrinter) paceGate(a pace.PaceGateAnswer) {
	name := strings.TrimSpace(a.Label + " " + percent(a.UsedPercent))
	switch {
	case a.Note != "":
		fmt.Fprintf(p.w, "● go · %s\n", a.Note)
	case a.Verdict == pace.PacePark:
		fmt.Fprintf(p.w, "‖ park · %s reached your reserve", name)
		if a.Until != nil {
			fmt.Fprintf(p.w, " · wake at %s", p.at(*a.Until))
		}
		fmt.Fprintln(p.w)
		fmt.Fprintln(p.w, "End your turn now with the result PARKED. Your worktree stays.")
		if a.WakeBy == pace.WakeByConductor {
			fmt.Fprintln(p.w, "The conductor continues you when the pace allows.")
		} else {
			fmt.Fprintln(p.w, "OverSire continues you when the pace allows.")
		}
	case a.Slow:
		fmt.Fprintf(p.w, "◐ go, slow · %s · your reserve starts at %s · start no tests and no subagents\n", name, percent(100-a.ReservePercent))
	default:
		fmt.Fprintf(p.w, "● go · %s · line %s\n", name, percent(a.LinePercent))
	}
	if r := a.Registered; r != nil {
		line := "registered " + cmp.Or(r.Key+" → ", "") + strings.TrimSpace(r.Harness+" "+r.Session)
		if r.Parent != "" {
			line += " (child of " + r.Parent + ")"
		}
		fmt.Fprintln(p.w, line)
	}
}

// paceWake writes the answer of `oversire pace wait`: the go line with the subagents to continue, or the wait line.
func (p limitsPrinter) paceWake(a pace.PaceWakeAnswer) {
	var st pace.PaceState
	if len(a.Accounts) > 0 {
		st = a.Accounts[0]
	}
	if a.Verdict != pace.PaceGo {
		line := "‖ wait"
		if st.Account != "" {
			line += " · " + paceAccountName(st) + " " + percent(st.Used)
		}
		if a.Until != nil {
			line += " · wake at " + p.at(*a.Until)
		}
		fmt.Fprintln(p.w, line)
		return
	}
	line := "● go"
	if name := paceAccountName(st); name != "" {
		line += " · " + name
		if reset := worstReset(st); reset != nil {
			line += " reset at " + p.at(*reset)
		}
	}
	if len(a.Continue) > 0 {
		names := make([]string, len(a.Continue))
		for i, c := range a.Continue {
			names[i] = cmp.Or(c.Key, c.Session) + " (" + c.Session + ")"
		}
		line += " · continue: " + strings.Join(names, ", ")
	}
	fmt.Fprintln(p.w, line)
	for _, c := range a.Continue {
		fmt.Fprintf(p.w, "continue %s %s: %s\n", c.Key, c.Session, c.Prompt)
	}
	for _, c := range a.NeedsYou {
		fmt.Fprintf(p.w, "‖ needs you · %s (%s) did no work after %d continues. Do not continue it. Tell the user.\n", c.Key, c.Session, c.Continues)
	}
}

// paceAccountName gives the account as the gate names it: its defined name, else the harness and the plan.
func paceAccountName(st pace.PaceState) string {
	switch {
	case st.Defined != "":
		return st.Defined
	case st.Harness == "" && st.Plan == "":
		return ""
	}
	return strings.TrimSpace(st.Harness + ":" + st.Plan)
}

// worstReset gives the reset time of the window that sets the state of the account.
func worstReset(st pace.PaceState) *time.Time {
	for _, w := range st.Windows {
		if w.Ref == st.Worst {
			return w.ResetsAt
		}
	}
	return nil
}

// reserveText gives "20% of 5 h, 10% of week and month", or the three parts when the week and the month differ.
func reserveText(r pace.PaceReserve) string {
	if r.Week == r.Month {
		return fmt.Sprintf("%d%% of 5 h, %d%% of week and month", r.FiveHour, r.Week)
	}
	return fmt.Sprintf("%d%% of 5 h, %d%% of week, %d%% of month", r.FiveHour, r.Week, r.Month)
}

func paceAtReserveText(v pace.PaceAtReserveMode) string {
	if v == pace.PaceAtReserveHold {
		return "let the workers go on"
	}
	return "park the workers"
}

func paceWakeText(v pace.PaceWake) string {
	if v == pace.PaceWakeReset {
		return "at the reset"
	}
	return "when on pace"
}

// paceWorks gives the names of the works that pacing holds, and whether it holds each work.
func paceWorks(a pace.PaceApplies) ([]string, bool) {
	var names []string
	for _, w := range []struct {
		name string
		work pace.PaceWork
	}{{"runs", pace.PaceWorkRun}, {"autopilot", pace.PaceWorkAutopilot}, {"delegated", pace.PaceWorkDelegated}} {
		if a.On(w.work) {
			names = append(names, w.name)
		}
	}
	return names, len(names) == 3
}

func paceWorksText(a pace.PaceApplies) string {
	names, _ := paceWorks(a)
	switch len(names) {
	case 0:
		return "no work"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
