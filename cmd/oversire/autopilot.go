package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
)

const autopilotUsage = `usage:
  oversire autopilot [--project P] [--json]                    show the state: on, paused or off
  oversire autopilot --all [--json]                            show all projects and the global pause
  oversire autopilot on [--project P] [--slots N] [--epic E | --keys K,K...] [--plans auto|review] [--dry-run]
  oversire autopilot off [--project P]
  oversire autopilot pause 1h|4h|1d|until 09:00|until tomorrow|until mon [--project P]
  oversire autopilot resume [--project P]
  oversire autopilot pause --all 1h|4h|1d|until 09:00|until tomorrow|until mon
  oversire autopilot resume --all
  oversire autopilot skip KEY
  oversire autopilot answer yes|no|always [--project P]
  oversire autopilot agents on|off [--project P]
  oversire autopilot log [--project P] [--since T] [--json]
Each command takes --json, --harness H and --session ID. With no --project, a command takes the project of the working folder.
On: autopilot takes the ready items of the map order, in N slots (1 to 4). For each item it plans (only an item with no
spec), ships, merges to main and closes. Then it takes the next item. The home runs it. It never pushes.
--epic E takes the ready items of one epic. --keys K,K takes these items. --plans auto lets a plan that passes its review
go on to Ship. review stops it for you. on --dry-run prints the order, the runbooks, the merge rule, the stop rules and
the forecast, and changes nothing.
Pause: no new item starts, the running steps finish, and autopilot comes back at the time. --all pauses all projects; the
switches stay. Off: no new item starts. The order and the pins stay.
When an agent turns autopilot on, a question waits for you, unless the project lets agents do it. Answer it in OverSire
or with answer: yes, no, or always (yes, and agents turn it on with no question). An agent cannot answer. The command of
the agent waits for your answer. agents on|off sets if agents turn autopilot on with no question. Off and pause need no
confirm.
log shows the autopilot event rows of a project. --since T is today (the default), Nh, Nd or YYYY-MM-DD.
The daemon runs each command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

const autopilotHelp = `  oversire autopilot [--project P] [--json]               show the autopilot state of a project: on, paused or off
  oversire autopilot --all [--json]                           show all projects and the global pause
  oversire autopilot on|off [--project P] [--slots N] [--epic E | --keys K,K...] [--plans auto|review] [--dry-run]
                                                             on turns autopilot on (--dry-run prints what it does); off turns it off
  oversire autopilot pause|resume [1h|4h|1d|until 09:00|until tomorrow|until mon] [--project P]
                                                             pause the new starts of a project until a time, or resume now
  oversire autopilot pause --all 1h|4h|1d|until 09:00|until tomorrow|until mon
                                                             pause the new starts of all projects
  oversire autopilot resume --all                             end the global pause
  oversire autopilot skip KEY                                stop following an item, until the next turn on
  oversire autopilot answer yes|no|always [--project P]      answer an agent that asks to turn autopilot on
  oversire autopilot agents on|off [--project P]             let agents turn autopilot on with no question
  oversire autopilot log [--project P] [--since T] [--json]   show the autopilot event rows of a project
`

// autopilotPauseForms are the pause specs that the daemon accepts.
//
//nolint:gochecknoglobals // a constant table
var autopilotPauseForms = []*regexp.Regexp{
	regexp.MustCompile(`^([1-9]|[1-6][0-9]|7[0-2])h$`),
	regexp.MustCompile(`^[1-7]d$`),
	regexp.MustCompile(`^until ([01]?[0-9]|2[0-3]):[0-5][0-9]$`),
	regexp.MustCompile(`^until (tomorrow|mon|tue|wed|thu|fri|sat|sun)$`),
}

const autopilotPauseSpecs = "1h|4h|1d|until 09:00|until tomorrow|until mon"

// The wait for the yes of the user when an agent turns autopilot on. Tests set small values.
var (
	autopilotPoll    = 2 * time.Second
	autopilotAskWait = 10 * time.Minute
)

// autopilotCall is one `oversire autopilot` call: its word, its flags and its arguments.
type autopilotCall struct {
	sub, name                      string
	f                              *appFlags
	pos                            []string
	given                          map[string]bool
	slots                          int
	epic, keys, plans, since, spec string
	dryRun, all                    bool
}

// autopilot runs `oversire autopilot <on|off|pause|resume|skip|answer|agents|log>`. With no word it shows the state.
func (c *cli) autopilot(ctx context.Context, args []string) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "", "on", "off", "pause", "resume", "skip", "answer", "agents", "log":
	default:
		return &exitError{2, fmt.Errorf("unknown autopilot command %q\n%s", sub, autopilotUsage)}
	}
	a, err := c.autopilotParse(sub, args)
	if err != nil {
		return err
	}
	if err = a.checkFlags(); err == nil {
		err = a.checkWords()
	}
	if err != nil {
		return a.f.usage(autopilotUsage, err)
	}
	target := map[string]any{}
	if sub != "skip" && !a.all {
		if target, err = c.autopilotTarget(a.f); err != nil {
			return a.f.usage(autopilotUsage, err)
		}
	}
	return c.autopilotSend(ctx, a, target)
}

// autopilotParse reads the flags and the arguments of the call.
func (c *cli) autopilotParse(sub string, args []string) (*autopilotCall, error) {
	a := &autopilotCall{sub: sub, name: "autopilot", given: map[string]bool{}}
	if sub != "" {
		a.name += " " + sub
	}
	f := c.newAppFlags(a.name)
	a.f = f
	f.fs.IntVar(&a.slots, "slots", 0, "the sessions of the project that run at a time, 1 to 4")
	f.fs.StringVar(&a.epic, "epic", "", "the epic whose ready items autopilot takes: its id or key")
	f.fs.StringVar(&a.keys, "keys", "", "the items that autopilot takes: a comma list of keys")
	f.fs.StringVar(&a.plans, "plans", "", "what a plan that passes its review does: auto or review")
	f.fs.StringVar(&a.since, "since", "", "today, Nh, Nd or YYYY-MM-DD")
	f.fs.BoolVar(&a.dryRun, "dry-run", false, "print what on does, and change nothing")
	f.fs.BoolVar(&a.all, "all", false, "all projects")
	pos, err := f.parse(args)
	if err != nil {
		return nil, f.usage(autopilotUsage, err)
	}
	a.pos = pos
	f.fs.Visit(func(fl *flag.Flag) { a.given[fl.Name] = true })
	return a, nil
}

// checkFlags refuses a flag that does not go with the word.
func (a *autopilotCall) checkFlags() error {
	uses := map[string]string{
		"": "project all", "on": "project slots epic keys plans dry-run", "off": "project", "pause": "project all",
		"resume": "project all", "answer": "project", "agents": "project", "log": "project since",
	}[a.sub]
	for _, fl := range slices.Sorted(maps.Keys(a.given)) {
		if !strings.Contains(" harness session json "+uses+" ", " "+fl+" ") {
			return fmt.Errorf("--%s does not go with %s", fl, a.name)
		}
	}
	if a.all && *a.f.project != "" {
		return errors.New("--all does not go with --project")
	}
	return nil
}

// checkWords refuses an argument that does not go with the word, and reads the spec of pause.
func (a *autopilotCall) checkWords() error {
	switch a.sub {
	case "", "on", "off", "resume", "log":
		if len(a.pos) > 0 {
			return errors.New(a.name + " takes no argument")
		}
	case "pause":
		spec, err := autopilotPauseSpec(a.pos)
		a.spec = spec
		return err
	case "skip":
		if len(a.pos) != 1 {
			return errors.New("skip takes one item key")
		}
	case "answer":
		if len(a.pos) != 1 || !slices.Contains([]string{"yes", "no", "always"}, a.pos[0]) {
			return errors.New("answer takes yes, no or always")
		}
	case "agents":
		if len(a.pos) != 1 || a.pos[0] != "on" && a.pos[0] != "off" {
			return errors.New("agents takes on or off")
		}
	}
	return nil
}

// autopilotSend does the call of the word of a for target.
func (c *cli) autopilotSend(ctx context.Context, a *autopilotCall, target map[string]any) error {
	f := a.f
	switch a.sub {
	case "":
		return c.autopilotShow(ctx, a, target)
	case "on":
		return c.autopilotStart(ctx, a, target)
	case "off":
		target["on"] = false
		return c.runAction(ctx, f, "autopilot.set", target, c.printAutopilotStatus)
	case "pause":
		if a.all {
			return c.runAction(ctx, f, "autopilot.pauseAll", map[string]any{"for": a.spec}, c.printAutopilotOverview)
		}
		target["for"] = a.spec
		return c.runAction(ctx, f, "autopilot.pause", target, c.printAutopilotStatus)
	case "resume":
		if a.all {
			return c.runAction(ctx, f, "autopilot.resumeAll", target, c.printAutopilotOverview)
		}
		return c.runAction(ctx, f, "autopilot.resume", target, c.printAutopilotStatus)
	case "skip":
		key, err := session.NormalKey(a.pos[0])
		if err != nil {
			return f.usage(autopilotUsage, err)
		}
		return c.runAction(ctx, f, "autopilot.skip", map[string]any{"key": key}, nil)
	case "answer":
		target["answer"] = a.pos[0]
		return c.runAction(ctx, f, "autopilot.answer", target, c.printAutopilotStatus)
	case "agents":
		target["on"] = a.pos[0] == "on"
		return c.runAction(ctx, f, "autopilot.agents", target, nil)
	}
	return c.autopilotLog(ctx, f, a.since)
}

// autopilotShow shows one project, all projects, or the project of the folders of the call.
func (c *cli) autopilotShow(ctx context.Context, a *autopilotCall, target map[string]any) error {
	if a.all {
		return c.runAction(ctx, a.f, "autopilot.list", target, c.printAutopilotOverview)
	}
	if *a.f.project != "" {
		return c.runAction(ctx, a.f, "autopilot.get", target, c.printAutopilotStatus)
	}
	return c.runAction(ctx, a.f, "autopilot.list", target, c.printAutopilotHere)
}

// autopilotStart turns autopilot on for target, or with --dry-run prints what that does.
func (c *cli) autopilotStart(ctx context.Context, a *autopilotCall, target map[string]any) error {
	args, err := a.onArgs(target)
	if err != nil {
		return a.f.usage(autopilotUsage, err)
	}
	if a.dryRun {
		return c.runAction(ctx, a.f, "autopilot.preview", args, c.printAutopilotPreview)
	}
	args["on"] = true
	return c.autopilotOn(ctx, a.f, target, args)
}

// autopilotTarget gives the project of the call: --project, else the working folder and its main checkout.
func (c *cli) autopilotTarget(f *appFlags) (map[string]any, error) {
	if *f.project != "" {
		p, err := groom.NormalProject(*f.project)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": p}, nil
	}
	wd, _ := c.workdir()
	dirs := []string{wd}
	if main, ok := review.MainCheckout(wd); ok {
		dirs = append(dirs, main)
	}
	return map[string]any{"dirs": dirs}, nil
}

// onArgs gives the options of autopilot.set and autopilot.preview after the target. A flag that is not given
// is not sent, so the app keeps its value.
func (a *autopilotCall) onArgs(target map[string]any) (map[string]any, error) {
	out := map[string]any{}
	maps.Copy(out, target)
	if a.given["slots"] {
		if a.slots < 1 || a.slots > 4 {
			return nil, errors.New("--slots is 1 to 4")
		}
		out["slots"] = a.slots
	}
	if err := a.setScope(out); err != nil {
		return nil, err
	}
	if a.given["plans"] {
		if a.plans != "auto" && a.plans != "review" {
			return nil, errors.New("--plans is auto or review")
		}
		out["plans"] = a.plans
	}
	return out, nil
}

// setScope puts the items that --epic or --keys name into out.
func (a *autopilotCall) setScope(out map[string]any) error {
	switch {
	case a.given["epic"] && a.given["keys"]:
		return errors.New("give --epic or --keys, not both")
	case a.given["epic"]:
		e := strings.TrimSpace(a.epic)
		if e == "" {
			return errors.New("--epic takes the id or the key of an epic")
		}
		if k, err := session.NormalKey(e); err == nil {
			e = k
		}
		out["epic"] = e
	case a.given["keys"]:
		list := []string{}
		for k := range strings.SplitSeq(a.keys, ",") {
			k, err := session.NormalKey(k)
			if err != nil {
				return err
			}
			list = append(list, k)
		}
		out["keys"] = list
	}
	return nil
}

// autopilotPauseSpec joins the words after pause and checks them against the forms of the app. It gives the lower-case spec.
func autopilotPauseSpec(words []string) (string, error) {
	spec := strings.ToLower(strings.Join(words, " "))
	for _, re := range autopilotPauseForms {
		if re.MatchString(spec) {
			return spec, nil
		}
	}
	return "", errors.New("pause takes 1h to 72h, 1d to 7d, until HH:MM, until tomorrow, or until mon to sun")
}

// autopilotOn turns autopilot on. When an agent asks and the daemon waits for the yes of the user, the command polls
// autopilot.get until the answer or the end of the wait.
func (c *cli) autopilotOn(ctx context.Context, f *appFlags, target, a map[string]any) error {
	res, err := c.callAction(ctx, f, "autopilot.set", a)
	if err != nil {
		return err
	}
	if *f.json || res.Status != app.AppCallOK {
		return c.showAction(f, res, nil)
	}
	var st queue.AutopilotStatus
	if json.Unmarshal(res.Data, &st) != nil || st.Ask == nil || st.Ask.State != "waits" {
		return c.showAction(f, res, c.printAutopilotStatus)
	}
	fmt.Fprintln(c.out, res.Summary)
	fmt.Fprintln(c.out, "Waits for your yes in OverSire…")
	return c.autopilotWait(ctx, f, target)
}

// autopilotWait polls autopilot.get until the answer to the question of autopilotOn, or the end of the wait.
func (c *cli) autopilotWait(ctx context.Context, f *appFlags, target map[string]any) error {
	deadline := time.Now().Add(autopilotAskWait)
	for {
		select {
		case <-time.After(autopilotPoll):
		case <-ctx.Done():
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return &exitError{1, errors.New("No answer yet. The question stays open in OverSire. Run oversire autopilot to see the state.")}
		}
		res, err := c.callAction(ctx, f, "autopilot.get", target)
		if err != nil {
			return err
		}
		if res.Status != app.AppCallOK {
			return &exitError{1, errors.New(res.Summary)}
		}
		var st queue.AutopilotStatus
		if json.Unmarshal(res.Data, &st) != nil {
			return c.printData(res.Data)
		}
		switch {
		case st.Ask != nil && st.Ask.State == "waits":
			continue
		case st.Ask != nil && st.Ask.State == "declined":
			return &exitError{1, errors.New("You said no in OverSire.")}
		case st.State != "on":
			return &exitError{1, errors.New("The question closed with no answer. Autopilot is off. Run oversire autopilot on again.")}
		}
		return c.printAutopilotStatus(res.Data)
	}
}

// autopilotLog shows the autopilot event rows of a project: its rows and the rows of the global pause, oldest first.
func (c *cli) autopilotLog(ctx context.Context, f *appFlags, since string) error {
	now, loc := c.autopilotClock()
	from, err := autopilotSince(since, now, loc)
	if err != nil {
		return f.usage(autopilotUsage, err)
	}
	project, err := c.autopilotLogProject(ctx, f)
	if err != nil {
		return err
	}
	rows, err := c.autopilotRows(ctx, project, from)
	if err != nil {
		return err
	}
	if *f.json {
		return c.ciJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintf(c.out, "No autopilot events since %s.\n", from.In(loc).Format(time.DateTime))
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, e := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", e.At.In(loc).Format(time.DateTime), e.Kind, strings.ReplaceAll(e.Summary, "\n", " "))
	}
	return tw.Flush()
}

// autopilotLogProject gives the project of the log: --project, else the project that the daemon finds for the
// folders of the call.
func (c *cli) autopilotLogProject(ctx context.Context, f *appFlags) (string, error) {
	if *f.project != "" {
		project, err := groom.NormalProject(*f.project)
		if err != nil {
			return "", f.usage(autopilotUsage, err)
		}
		return project, nil
	}
	target, err := c.autopilotTarget(f)
	if err != nil {
		return "", f.usage(autopilotUsage, err)
	}
	res, err := c.callAction(ctx, f, "autopilot.get", target)
	if err != nil {
		return "", err
	}
	var st queue.AutopilotStatus
	if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &st) != nil || st.Project == "" {
		return "", &exitError{1, errors.New(res.Summary)}
	}
	return st.Project, nil
}

// autopilotRows reads the autopilot event rows of project from the time from.
func (c *cli) autopilotRows(ctx context.Context, project string, from time.Time) ([]event.Record, error) {
	d, err := c.daemonClient()
	if err != nil {
		return nil, err
	}
	rows := []event.Record{}
	after := int64(0)
	for {
		q := url.Values{"kinds": {"autopilot.*"}, "after": {strconv.FormatInt(after, 10)}, "limit": {"1000"}}
		var page event.EventPage
		if err := d.call(ctx, "GET", "/v1/events/rows?"+q.Encode(), nil, &page); err != nil {
			if errors.Is(err, session.ErrNoDaemon) {
				return nil, &exitError{3, err}
			}
			return nil, err
		}
		for _, e := range page.Events {
			if !e.At.Before(from) && autopilotRowOf(e, project) {
				rows = append(rows, e)
			}
		}
		if !page.More || page.Next <= after {
			return rows, nil
		}
		after = page.Next
	}
}

// autopilotRowOf tells if the row belongs to the log of the project: its own rows, and the rows of the global pause.
func autopilotRowOf(e event.Record, project string) bool {
	if strings.EqualFold(e.Project, project) {
		return true
	}
	return e.Project == "" && (e.Kind == "autopilot.paused_all" || e.Kind == "autopilot.resumed_all")
}

// autopilotSince gives the start of the log: today (the default) is midnight, Nh and Nd go back, YYYY-MM-DD is that day.
func autopilotSince(s string, now time.Time, loc *time.Location) (time.Time, error) {
	if s == "" || s == "today" {
		y, m, d := now.In(loc).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc), nil
	}
	if n, err := strconv.Atoi(strings.TrimSuffix(s, "h")); err == nil && n > 0 && strings.HasSuffix(s, "h") {
		return now.Add(-time.Duration(n) * time.Hour), nil
	}
	if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 && strings.HasSuffix(s, "d") {
		return now.Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	if t, err := time.ParseInLocation(time.DateOnly, s, loc); err == nil {
		return t, nil
	}
	return time.Time{}, errors.New("--since is today, Nh, Nd or YYYY-MM-DD")
}

// printAutopilotStatus prints the state of a project: the head line, what runs, what needs you, what merged and what is next.
func (c *cli) printAutopilotStatus(data json.RawMessage) error {
	var s queue.AutopilotStatus
	if err := json.Unmarshal(data, &s); err != nil || s.Project == "" {
		return c.printData(data)
	}
	now, loc := c.autopilotClock()
	if s.PausedBy != "all" {
		c.printAutopilotGlobal(s.AllPausedUntil, now, loc)
	}
	c.printAutopilotState(&s, now, loc)
	return nil
}

// printAutopilotHere prints the project of the folders of the call as a status, else the overview.
func (c *cli) printAutopilotHere(data json.RawMessage) error {
	var o queue.AutopilotOverview
	if err := json.Unmarshal(data, &o); err != nil || o.Projects == nil {
		return c.printData(data)
	}
	now, loc := c.autopilotClock()
	if o.Here == nil {
		c.printAutopilotAll(&o, now, loc)
		return nil
	}
	c.printAutopilotGlobal(o.AllPausedUntil, now, loc)
	c.printAutopilotState(o.Here, now, loc)
	return nil
}

// printAutopilotOverview prints the global pause and one row for each project.
func (c *cli) printAutopilotOverview(data json.RawMessage) error {
	var o queue.AutopilotOverview
	if err := json.Unmarshal(data, &o); err != nil || o.Projects == nil {
		return c.printData(data)
	}
	now, loc := c.autopilotClock()
	c.printAutopilotAll(&o, now, loc)
	return nil
}

// autopilotClock gives now and the zone of the printed clock times.
func (c *cli) autopilotClock() (time.Time, *time.Location) {
	now, loc := time.Now(), time.Local
	if c.clock != nil {
		now = c.clock()
	}
	if c.zone != nil {
		loc = c.zone
	}
	return now, loc
}

// autopilotElsewhere gives the home that runs autopilot when it is not this machine, else "".
func (c *cli) autopilotElsewhere(home string) string {
	if home == "" || strings.EqualFold(home, config.ShortHost()) {
		return ""
	}
	if cfg, _, err := c.paths.LoadConfig(); err == nil && strings.EqualFold(home, cfg.Name) {
		return ""
	}
	return home
}

// printAutopilotGlobal prints the line of the global pause, when one holds.
func (c *cli) printAutopilotGlobal(until *time.Time, now time.Time, loc *time.Location) {
	if until == nil {
		return
	}
	fmt.Fprintf(c.out, "‖ All paused until %s · resume: oversire autopilot resume --all\n", autopilotWhen(*until, now, loc))
}

// printAutopilotState prints the status of one project.
func (c *cli) printAutopilotState(s *queue.AutopilotStatus, now time.Time, loc *time.Location) {
	fmt.Fprintln(c.out, autopilotHead(s, now, loc))
	if s.Note != "" {
		fmt.Fprintln(c.out, s.Note)
	}
	if home := c.autopilotElsewhere(s.RunsOn); home != "" {
		fmt.Fprintf(c.out, "The home %s runs autopilot. This Mac shows the state.\n", home)
	}
	c.autopilotSection("RUNNING", "", autopilotRunningRows(s, now))
	needs := make([]string, 0, len(s.NeedsYou))
	for _, n := range s.NeedsYou {
		needs = append(needs, fmt.Sprintf("? %s\t%s\t%s\t%s", n.Key, n.Step, n.Reason, n.Note))
	}
	c.autopilotSection("NEEDS YOU", "no slot held", needs)
	c.autopilotSection("MERGED TODAY", strconv.Itoa(len(s.MergedToday))+" merged", autopilotMergedRows(s, now, loc))
	c.autopilotSection("NEXT", fmt.Sprintf("%d ready · %d wait", s.Ready, s.Waiting), autopilotNextRows(s))
	switch s.State {
	case "paused":
		fmt.Fprintf(c.out, "resume: oversire autopilot resume · pause: oversire autopilot pause %s · off: oversire autopilot off\n", autopilotPauseSpecs)
	case "on":
		fmt.Fprintf(c.out, "pause: oversire autopilot pause %s · off: oversire autopilot off (the running steps finish)\n", autopilotPauseSpecs)
	default:
		fmt.Fprintln(c.out, "on: oversire autopilot on --slots N")
	}
}

// autopilotHead is the first line of the status: the state, the slots or the pause, and the forecast.
func autopilotHead(s *queue.AutopilotStatus, now time.Time, loc *time.Location) string {
	name := cmp.Or(s.Name, s.Project)
	var head string
	switch s.State {
	case "on":
		head = "● Autopilot on · " + name
		if s.Since != nil {
			head += " · on for " + autopilotTook(now.Sub(*s.Since))
		}
		head += fmt.Sprintf(" · %d of %d slot%s busy", s.Busy, s.Slots, plural(s.Slots))
	case "paused":
		head = "‖ Paused"
		if s.Until != nil {
			head += " until " + autopilotWhen(*s.Until, now, loc)
		}
		if s.PausedBy == "all" {
			head += " in all projects"
		}
		head += " · " + autopilotSteps(len(s.Running)) + " · resume: oversire autopilot resume"
	default:
		head = "○ Autopilot off · " + name
	}
	if s.State != "off" && s.ForecastEnd != "" {
		head += " · forecast ends " + autopilotDay(s.ForecastEnd)
	}
	return head
}

func autopilotRunningRows(s *queue.AutopilotStatus, now time.Time) []string {
	running := make([]string, 0, len(s.Running))
	for _, r := range s.Running {
		bar := ""
		if r.Position > 0 && r.Steps >= r.Position {
			bar = strings.Repeat("■", r.Position) + strings.Repeat("□", r.Steps-r.Position) + fmt.Sprintf(" %d/%d", r.Position, r.Steps)
		}
		since := ""
		if r.Since != nil {
			since = autopilotTook(now.Sub(*r.Since))
		}
		running = append(running, strings.Join([]string{r.Key, r.Step, bar, r.StepName, r.Agent, r.Group, since}, "\t"))
	}
	return running
}

func autopilotMergedRows(s *queue.AutopilotStatus, now time.Time, loc *time.Location) []string {
	merged := make([]string, 0, len(s.MergedToday))
	for _, m := range s.MergedToday {
		at, took := "", ""
		if m.At != nil {
			at = "at " + autopilotWhen(*m.At, now, loc)
		}
		if m.Took > 0 {
			took = "took " + autopilotTook(time.Duration(m.Took)*time.Second)
		}
		merged = append(merged, strings.Join([]string{"✓ " + m.Key, strings.ReplaceAll(m.What, "+", " + "), at, took}, "\t"))
	}
	return merged
}

func autopilotNextRows(s *queue.AutopilotStatus) []string {
	next := make([]string, 0, len(s.Next))
	for _, n := range s.Next {
		mark, why := " ", n.Why
		switch {
		case n.Why == "critical":
			mark = "◆"
		case n.Slack > 0:
			why = fmt.Sprintf("slack %d d", n.Slack)
		}
		next = append(next, fmt.Sprintf("%s %s\t%s\t%s", mark, n.Key, dash(why), autopilotRun(n.Run)))
	}
	return next
}

// autopilotSection prints a titled block of rows, or "none". The rows separate their cells with a tab.
func (c *cli) autopilotSection(title, note string, rows []string) {
	fmt.Fprintln(c.out)
	fmt.Fprint(c.out, title)
	if note != "" {
		fmt.Fprint(c.out, "  (", note, ")")
	}
	fmt.Fprintln(c.out)
	if len(rows) == 0 {
		fmt.Fprintln(c.out, "  none")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, "  "+r)
	}
	tw.Flush()
}

// printAutopilotAll prints the global pause and one row for each project with a switch.
func (c *cli) printAutopilotAll(o *queue.AutopilotOverview, now time.Time, loc *time.Location) {
	c.printAutopilotGlobal(o.AllPausedUntil, now, loc)
	if len(o.Projects) == 0 {
		fmt.Fprintln(c.out, "Autopilot is off in all projects. Turn it on with oversire autopilot on --project P.")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tSTATE\tSLOTS\tNEEDS YOU\tMERGED TODAY")
	for _, p := range o.Projects {
		state := "○ off"
		switch p.State {
		case "on":
			state = "● on"
		case "paused":
			state = "‖ paused"
			if p.PausedBy == "all" {
				state = "‖ all paused"
			} else if p.Until != nil {
				state += " until " + autopilotWhen(*p.Until, now, loc)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%d of %d\t%s\t%s\n", p.Project, state, p.Busy, p.Slots, autopilotCount(p.NeedsYou), autopilotCount(p.MergedToday))
	}
	tw.Flush()
}

// printAutopilotPreview prints what on does: the order, the runbooks, the merge rule and the stop rules. A refusal
// prints first and exits 1.
func (c *cli) printAutopilotPreview(data json.RawMessage) error {
	var p queue.AutopilotPreview
	if err := json.Unmarshal(data, &p); err != nil || p.Project == "" {
		return c.printData(data)
	}
	if p.Refusal != "" {
		fmt.Fprintln(c.out, p.Refusal)
		return &exitError{1, errSilent}
	}
	now, loc := c.autopilotClock()
	fmt.Fprintf(c.out, "%d slot%s", p.Slots, plural(p.Slots))
	if p.ForecastEnd != "" {
		fmt.Fprint(c.out, " · forecast ends "+autopilotDay(p.ForecastEnd))
	}
	fmt.Fprintln(c.out)
	c.printAutopilotGlobal(p.AllPausedUntil, now, loc)
	fmt.Fprintln(c.out, "Order now (critical first, then least slack)")
	c.printAutopilotOrder(&p)
	books := "this project has no Plan or Ship runbook"
	if p.Runbooks != nil {
		books = autopilotRunbook(p.Runbooks.Plan, "Plan") + ", " + autopilotRunbook(p.Runbooks.Ship, "Ship")
	}
	fmt.Fprintln(c.out, "Runbooks    "+books)
	fmt.Fprintln(c.out, "Merge       "+autopilotMergeRule(&p))
	stops := make([]string, 0, len(p.Stops))
	for _, s := range p.Stops {
		if s != "" {
			stops = append(stops, strings.ToLower(s[:1])+s[1:])
		}
	}
	fmt.Fprintln(c.out, "Stops for you  "+dash(strings.Join(stops, " · ")))
	other := "The other slots go on."
	if p.Slots == 1 {
		other = "The other slot goes on."
	}
	fmt.Fprintln(c.out, "               Only that item waits. "+other)
	return nil
}

// printAutopilotOrder prints the order of the items, and how many more come after them.
func (c *cli) printAutopilotOrder(p *queue.AutopilotPreview) {
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for i, r := range p.Order {
		mark, why := " ", ""
		switch {
		case r.Critical:
			mark, why = "◆", "critical"
		case r.Slack > 0:
			why = fmt.Sprintf("slack %d d", r.Slack)
		}
		if r.Unblocks > 0 {
			why += fmt.Sprintf("  unblocks %d", r.Unblocks)
		}
		fmt.Fprintf(tw, "  %d  %s %s\t%s\t%s\t%s\n", i+1, r.Key, mark, autopilotRun(r.Run), dash(why), r.Place)
	}
	tw.Flush()
	var more []string
	if p.MoreReady > 0 {
		more = append(more, fmt.Sprintf("%d more ready", p.MoreReady))
	}
	if p.Later > 0 {
		more = append(more, fmt.Sprintf("%d as their blockers merge", p.Later))
	}
	if len(more) > 0 {
		fmt.Fprintf(c.out, "… %s\n", strings.Join(more, ", then "))
	}
}

// autopilotMergeRule says how the preview merges an item.
func autopilotMergeRule(p *queue.AutopilotPreview) string {
	if p.Merge == nil {
		return "no merge rule"
	}
	merge := p.Merge.Mode
	if p.Merge.Method != "" {
		merge += " · " + p.Merge.Method
	}
	if p.Merge.Base != "" {
		merge += " · into " + p.Merge.Base
	}
	return merge + " · then the next item rebases"
}

// autopilotRunbook names one runbook of the preview.
func autopilotRunbook(r *queue.AutopilotRunbook, step string) string {
	if r == nil {
		return step + ": none"
	}
	s := cmp.Or(r.Name, r.ID)
	if r.Steps > 0 {
		s += fmt.Sprintf(" (%d steps)", r.Steps)
	}
	return s
}

// autopilotRun names the run of an item: "plan → ship", or "ship".
func autopilotRun(run string) string {
	return strings.ReplaceAll(run, "-", " → ")
}

// autopilotSteps says how many running steps finish.
func autopilotSteps(n int) string {
	if n == 0 {
		return "no running step"
	}
	if n == 1 {
		return "1 running step finishes"
	}
	return fmt.Sprintf("%d running steps finish", n)
}

// autopilotCount prints a count of the overview, or a dash for 0.
func autopilotCount(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

// autopilotWhen prints a time of today as "15:04", else as "Mon 15:04".
func autopilotWhen(t, now time.Time, loc *time.Location) string {
	t = t.In(loc)
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

// autopilotDay prints a day of the forecast, YYYY-MM-DD, as "2 Jan".
func autopilotDay(s string) string {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return s
	}
	return fmt.Sprintf("%d %s", t.Day(), t.Format("Jan"))
}

// autopilotTook prints a duration as "45m", "1h 38m" or "1d 3h".
func autopilotTook(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours()/24), int(d.Hours())%24)
	}
}
