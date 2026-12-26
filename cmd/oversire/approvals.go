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
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
)

const approvalsUsage = `usage:
  oversire approvals show [--local] [--json]
  oversire approvals set auto on|off
  oversire approvals set rule worktree-bash|worktree-edits|tests-builds|all-bash on|off
  oversire approvals set ask push|deploy|merge|delete-work|system|secrets on|off
  oversire approvals set keep-going on|off
  oversire approvals set answer-after now|2m|5m|10m
  oversire approvals set reply "<text>"
  oversire approvals set stop-after 1|3|5|none
  oversire approvals set limit-resume on|off
  oversire approvals set limit-wait 30s|1m|5m
  oversire approvals set limit-text "<text>"
  oversire approvals set limit-cap 1|3|5
  oversire approvals recent [--since today|24h] [--limit N] [--json]
  oversire approvals check [--cwd DIR] [--tool Bash|Edit|Write|MultiEdit|NotebookEdit] [--json] -- "<command or path>"
The home daemon keeps the settings. Each other daemon copies them in 30 seconds.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`

const approvalsHelp = `  oversire approvals show [--local] [--json]           show the auto-approve and Keep going settings
  oversire approvals set auto on|off                   turn auto-approve on or off
  oversire approvals set rule NAME on|off              turn a preset rule on or off
  oversire approvals set ask GROUP on|off              turn an always-ask group on or off
  oversire approvals set keep-going on|off             turn Keep going on or off
  oversire approvals set answer-after now|2m|5m|10m    set the delay of Keep going
  oversire approvals set reply "<text>"                set the reply of Keep going
  oversire approvals set stop-after 1|3|5|none         set the replies in a row of Keep going
  oversire approvals set limit-resume on|off           turn auto-resume after a usage limit on or off
  oversire approvals set limit-wait 30s|1m|5m          set the wait after the reset
  oversire approvals set limit-text "<text>"           set the message that resumes a limited session
  oversire approvals set limit-cap 1|3|5               set the resumes in a row after a usage limit
  oversire approvals recent [--since today|24h] [--limit N] [--json]
                                                       list the latest automatic decisions
  oversire approvals check [--cwd DIR] [--tool T] [--json] -- "<command or path>"
                                                       show what the rules decide for a tool call
`

// approvalRuleNames and approvalGroupNames map the words of the command to the wire values.
//
//nolint:gochecknoglobals // a constant table
var (
	approvalRuleNames = map[string]session.ApprovalRule{
		"worktree-bash": session.RuleWorktreeBash, "worktree-edits": session.RuleWorktreeEdits,
		"tests-builds": session.RuleTestsBuilds, "all-bash": session.RuleAllBash,
	}
	approvalGroupNames = map[string]session.AskGroup{
		"push": session.GroupPush, "deploy": session.GroupDeploy, "merge": session.GroupMerge,
		"delete-work": session.GroupDeleteWork, "system": session.GroupSystem, "secrets": session.GroupSecrets,
	}
	approvalAfter = map[string]int{"now": 0, "2m": 120, "5m": 300, "10m": 600}
	approvalLimit = map[string]int{"none": 0, "1": 1, "3": 3, "5": 5}
	approvalWait  = map[string]int{"30s": 30, "1m": 60, "5m": 300}
	approvalCap   = map[string]int{"1": 1, "3": 3, "5": 5}
)

// approvals runs `oversire approvals <show|set|recent>`.
func (c *cli) approvals(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(approvalsUsage)}
	}
	switch args[0] {
	case "show":
		return c.approvalsShow(ctx, args[1:])
	case "set":
		return c.approvalsSet(ctx, args[1:])
	case "recent":
		return c.approvalsRecent(ctx, args[1:])
	case "check":
		return c.approvalsCheck(args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown approvals command %q\n%s", args[0], approvalsUsage)}
}

func (c *cli) approvalsShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("approvals show", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	local := fs.Bool("local", false, "read the local copy; no daemon")
	asJSON := fs.Bool("json", false, "print the settings as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(approvalsUsage)}
	}
	var s session.ApprovalSettings
	if *local {
		var err error
		if s, err = approve.Load(c.paths.Approvals()); err != nil {
			return err
		}
	} else {
		d, err := c.daemonClient()
		if err != nil {
			return err
		}
		if err := d.call(ctx, http.MethodGet, "/v1/approvals/settings", nil, &s); err != nil {
			return approvalsErr(err)
		}
	}
	if *asJSON {
		return c.printJSON(s)
	}
	c.printApprovals(s)
	return nil
}

// approvalName gives the word of a wire value in the command, for example worktree-bash.
func approvalName[V comparable](names map[string]V, v V) string {
	for k, w := range names {
		if w == v {
			return k
		}
	}
	return fmt.Sprint(v)
}

func (c *cli) printApprovals(s session.ApprovalSettings) {
	fmt.Fprintf(c.out, "Auto-approve: %s\n", onOff(s.AutoApprove))
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "Rules:")
	for _, r := range session.ApprovalRuleList {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", approvalName(approvalRuleNames, r), onOff(s.Rules.On(r)), r.Title())
	}
	fmt.Fprintln(tw, "Always ask:")
	for _, g := range session.AskGroupList {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", approvalName(approvalGroupNames, g), onOff(s.AlwaysAsk.On(g)), g.Title())
	}
	_ = tw.Flush()
	k := s.KeepGoing
	fmt.Fprintf(c.out, "Keep going: %s\n  answer after  %s\n  stop after    %s\n  reply         %q\n",
		onOff(k.On), approvalName(approvalAfter, k.AfterSec), approvalName(approvalLimit, k.Limit), k.Reply)
	a := s.LimitResume()
	fmt.Fprintf(c.out, "Resume after a usage limit: %s · wait %s · %q · stop after %d\n",
		onOff(a.On), approvalName(approvalWait, a.WaitSec), a.Text, a.Cap)
	by := ""
	if s.UpdatedBy != "" {
		by = " by " + s.UpdatedBy
	}
	if s.UpdatedAt != nil {
		by = ", changed " + s.UpdatedAt.Local().Format("2006-01-02 15:04") + by
	}
	fmt.Fprintf(c.out, "Revision %d%s.\n", s.Revision, by)
}

// approvalChange is one `approvals set` command: how it changes the settings and what it tells.
type approvalChange struct {
	apply func(*session.ApprovalSettings)
	text  string
}

// parseApprovalChange reads the words after `set`. A bad word gives a usage error.
func parseApprovalChange(args []string) (approvalChange, error) {
	if len(args) == 0 {
		return approvalChange{}, approvalsBad()
	}
	switch field, rest := args[0], args[1:]; field {
	case "auto", "keep-going":
		return approvalSwitchChange(field, rest)
	case "rule":
		return approvalRuleChange(rest)
	case "ask":
		return approvalAskChange(rest)
	case "answer-after", "stop-after", "reply":
		return approvalKeepGoingChange(field, rest)
	case "limit-resume", "limit-wait", "limit-text", "limit-cap":
		return approvalLimitChange(field, rest)
	}
	return approvalChange{}, approvalsBad()
}

func approvalsBad() error { return &exitError{2, errors.New(approvalsUsage)} }

// approvalSwitchChange reads `auto on|off` and `keep-going on|off`.
func approvalSwitchChange(field string, rest []string) (approvalChange, error) {
	if len(rest) != 1 {
		return approvalChange{}, approvalsBad()
	}
	on, ok := parseOnOff(rest[0])
	if !ok {
		return approvalChange{}, approvalsBad()
	}
	if field == "auto" {
		return approvalChange{func(s *session.ApprovalSettings) { s.AutoApprove = on }, "Auto-approve is " + onOff(on) + "."}, nil
	}
	return approvalChange{func(s *session.ApprovalSettings) { s.KeepGoing.On = on }, "Keep going is " + onOff(on) + "."}, nil
}

func approvalRuleChange(rest []string) (approvalChange, error) {
	if len(rest) != 2 {
		return approvalChange{}, approvalsBad()
	}
	rule, ok := approvalRuleNames[rest[0]]
	on, ok2 := parseOnOff(rest[1])
	if !ok || !ok2 {
		return approvalChange{}, approvalsBad()
	}
	return approvalChange{func(s *session.ApprovalSettings) {
		switch rule {
		case session.RuleWorktreeBash:
			s.Rules.WorktreeBash = on
		case session.RuleWorktreeEdits:
			s.Rules.WorktreeEdits = on
		case session.RuleTestsBuilds:
			s.Rules.TestsBuilds = on
		case session.RuleAllBash:
			s.Rules.AllBash = on
		}
	}, fmt.Sprintf("Rule %q is %s.", rule.Title(), onOff(on))}, nil
}

func approvalAskChange(rest []string) (approvalChange, error) {
	if len(rest) != 2 {
		return approvalChange{}, approvalsBad()
	}
	g, ok := approvalGroupNames[rest[0]]
	on, ok2 := parseOnOff(rest[1])
	if !ok || !ok2 {
		return approvalChange{}, approvalsBad()
	}
	return approvalChange{func(s *session.ApprovalSettings) {
		switch g {
		case session.GroupPush:
			s.AlwaysAsk.Push = on
		case session.GroupDeploy:
			s.AlwaysAsk.Deploy = on
		case session.GroupMerge:
			s.AlwaysAsk.Merge = on
		case session.GroupDeleteWork:
			s.AlwaysAsk.DeleteWork = on
		case session.GroupSystem:
			s.AlwaysAsk.System = on
		case session.GroupSecrets:
			s.AlwaysAsk.Secrets = on
		}
	}, fmt.Sprintf("Always ask for %q is %s.", g.Title(), onOff(on))}, nil
}

// approvalKeepGoingChange reads answer-after, stop-after and reply.
func approvalKeepGoingChange(field string, rest []string) (approvalChange, error) {
	switch field {
	case "answer-after":
		sec, ok := approvalAfter[strings.Join(rest, " ")]
		if !ok {
			return approvalChange{}, approvalsBad()
		}
		return approvalChange{func(s *session.ApprovalSettings) { s.KeepGoing.AfterSec = sec }, "Keep going answers after " + rest[0] + "."}, nil
	case "stop-after":
		n, ok := approvalLimit[strings.Join(rest, " ")]
		if !ok {
			return approvalChange{}, approvalsBad()
		}
		return approvalChange{func(s *session.ApprovalSettings) { s.KeepGoing.Limit = n }, "Keep going stops after " + rest[0] + " in a row."}, nil
	default: // reply
		text := strings.TrimSpace(strings.Join(rest, " "))
		probe := session.DefaultApprovalSettings()
		probe.KeepGoing.Reply = text
		if err := probe.Validate(); err != nil {
			return approvalChange{}, &exitError{2, fmt.Errorf("%w\n%s", err, approvalsUsage)}
		}
		return approvalChange{func(s *session.ApprovalSettings) { s.KeepGoing.Reply = text }, fmt.Sprintf("Keep going replies %q.", text)}, nil
	}
}

// approvalLimitChange reads the limit-* words: the resume after a usage limit.
func approvalLimitChange(field string, rest []string) (approvalChange, error) {
	switch field {
	case "limit-resume":
		if len(rest) != 1 {
			return approvalChange{}, approvalsBad()
		}
		on, ok := parseOnOff(rest[0])
		if !ok {
			return approvalChange{}, approvalsBad()
		}
		return approvalChange{func(s *session.ApprovalSettings) { afterLimit(s).On = on }, "Resume after a usage limit is " + onOff(on) + "."}, nil
	case "limit-wait":
		sec, ok := approvalWait[strings.Join(rest, " ")]
		if !ok || len(rest) != 1 {
			return approvalChange{}, approvalsBad()
		}
		return approvalChange{func(s *session.ApprovalSettings) { afterLimit(s).WaitSec = sec }, "Resume after a usage limit waits " + rest[0] + " after the reset."}, nil
	case "limit-text":
		text := strings.TrimSpace(strings.Join(rest, " "))
		probe := session.DefaultApprovalSettings()
		probe.AfterLimit = &session.AfterLimitSettings{On: true, WaitSec: 60, Text: text, Cap: 3}
		if err := probe.Validate(); err != nil {
			return approvalChange{}, &exitError{2, fmt.Errorf("%w\n%s", err, approvalsUsage)}
		}
		return approvalChange{func(s *session.ApprovalSettings) { afterLimit(s).Text = text }, fmt.Sprintf("Resume after a usage limit sends %q.", text)}, nil
	default: // limit-cap
		n, ok := approvalCap[strings.Join(rest, " ")]
		if !ok || len(rest) != 1 {
			return approvalChange{}, approvalsBad()
		}
		return approvalChange{func(s *session.ApprovalSettings) { afterLimit(s).Cap = n }, "Resume after a usage limit stops after " + rest[0] + " in a row."}, nil
	}
}

// afterLimit gives the AfterLimit settings, or its defaults when it is nil, and makes them part of s.
func afterLimit(s *session.ApprovalSettings) *session.AfterLimitSettings {
	if s.AfterLimit == nil {
		a := s.LimitResume()
		s.AfterLimit = &a
	}
	return s.AfterLimit
}

// approvalsSet reads the settings, changes one field and writes them with the revision. A stale revision gets one more try.
func (c *cli) approvalsSet(ctx context.Context, args []string) error {
	ch, err := parseApprovalChange(args)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	for try := 0; ; try++ {
		var s session.ApprovalSettings
		if err := d.call(ctx, http.MethodGet, "/v1/approvals/settings", nil, &s); err != nil {
			return approvalsErr(err)
		}
		ch.apply(&s)
		var out session.ApprovalSettings
		err := d.call(ctx, http.MethodPut, "/v1/approvals/settings?by=cli", s, &out)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return approvalsErr(err)
		}
		fmt.Fprintln(c.out, ch.text)
		return nil
	}
}

func (c *cli) approvalsRecent(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("approvals recent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	since := fs.String("since", "today", "today or 24h")
	limit := fs.Int("limit", 20, "the most rows, up to 50")
	asJSON := fs.Bool("json", false, "print the page as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *limit < 1 {
		return &exitError{2, errors.New(approvalsUsage)}
	}
	now := time.Now()
	if c.clock != nil {
		now = c.clock()
	}
	loc := time.Local
	if c.zone != nil {
		loc = c.zone
	}
	var from time.Time
	switch *since {
	case "today":
		y, m, dd := now.In(loc).Date()
		from = time.Date(y, m, dd, 0, 0, 0, 0, loc)
	case "24h":
		from = now.Add(-24 * time.Hour)
	default:
		return &exitError{2, errors.New(approvalsUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	q := url.Values{"since": {from.UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(*limit)}}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/approvals/activity?"+q.Encode(), nil, &raw); err != nil {
		return approvalsErr(err)
	}
	if *asJSON {
		_, err := c.out.Write(append(raw, '\n'))
		return err
	}
	var a session.ApprovalActivity
	if err := json.Unmarshal(raw, &a); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	fmt.Fprintf(c.out, "Since %s:\n", a.Since.In(loc).Format("2006-01-02 15:04"))
	for _, r := range session.ApprovalRuleList {
		fmt.Fprintf(c.out, "  %d allowed by %s\n", a.Counts[r], r.Title())
	}
	fmt.Fprintf(c.out, "  %d Keep going replies\n", a.Answered)
	if len(a.Recent) == 0 {
		fmt.Fprintln(c.out, "No automatic decisions.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, e := range a.Recent {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.At.In(loc).Format("Jan 2 15:04"), e.Kind, dash(e.Machine), e.Summary)
	}
	return tw.Flush()
}

// approvalsCheck runs the check of the hook on a command or a path, with the local settings. It makes no call.
func (c *cli) approvalsCheck(args []string) error {
	fs := flag.NewFlagSet("approvals check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cwd := fs.String("cwd", "", "the folder of the session; default: this folder")
	tool := fs.String("tool", "Bash", "Bash, Edit, Write, MultiEdit or NotebookEdit")
	asJSON := fs.Bool("json", false, "print the decision as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		return &exitError{2, errors.New(approvalsUsage)}
	}
	text := strings.Join(fs.Args(), " ")
	var input map[string]string
	switch *tool {
	case "Bash":
		input = map[string]string{"command": text}
	case "Edit", "Write", "MultiEdit":
		input = map[string]string{"file_path": text}
	case "NotebookEdit":
		input = map[string]string{"notebook_path": text}
	default:
		return &exitError{2, errors.New(approvalsUsage)}
	}
	if *cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		*cwd = wd
	}
	s, err := approve.Load(c.paths.Approvals())
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(input)
	home, _ := os.UserHomeDir()
	d := approve.Decide(s, approve.Request{Tool: *tool, Input: raw, Cwd: *cwd}, approve.Env{Home: home, TmpDir: os.Getenv("TMPDIR"), ReadFile: os.ReadFile})
	if *asJSON {
		return c.printJSON(map[string]any{"verdict": d.Verdict, "rule": d.Rule, "group": d.Group, "reason": d.Reason})
	}
	switch d.Verdict {
	case session.VerdictAllowed:
		fmt.Fprintf(c.out, "allowed: %s\n", d.Rule.Title())
	case session.VerdictHeld:
		fmt.Fprintf(c.out, "held: %s (rule: %s)\n", d.Group.Title(), d.Rule.Title())
	default:
		fmt.Fprintf(c.out, "no decision: %s\n", d.Reason)
	}
	return nil
}

// approvalsErr gives exit 3 when no daemon answers, and a clear text for a daemon with no approvals.
func approvalsErr(err error) error {
	if errors.Is(err, session.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon does not keep approvals. Update it: oversire update")
	}
	return err
}
