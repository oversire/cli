package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/gitrepo"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

const pushCheckWait = 3 * time.Second

const zeroSHA = "0000000000000000000000000000000000000000"

// verifyPushCheck runs in the pre-push hook: git push <remote> <url>, with one line for each ref on stdin.
// Only a block mode with no full pass gives exit 1. A daemon or home that does not answer never stops a push.
func (c *cli) verifyPushCheck(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "status" {
		return c.verifyPushCheckStatus(ctx, args[1:])
	}
	if strings.EqualFold(c.env("OVERSIRE_VERIFY"), "off") {
		return nil
	}
	if len(args) != 2 {
		return verifyUsageErr()
	}
	repo, ok := gitrepo.ParseRemote(args[1])
	if !ok {
		return nil
	}
	type pushRef struct{ sha, branch string }
	var refs []pushRef
	sc := bufio.NewScanner(c.in)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || f[1] == zeroSHA || strings.Trim(f[1], "0") == "" {
			continue
		}
		refs = append(refs, pushRef{sha: f[1], branch: strings.TrimPrefix(f[2], "refs/heads/")})
	}
	if len(refs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushCheckWait)
	defer cancel()
	d, err := c.daemonClient()
	if err != nil {
		return nil
	}
	d.http = &http.Client{}
	wd, _ := c.workdir()
	blocked := false
	var settings *wire.VerifyRepoSettings
	for _, r := range refs {
		tree, err := c.gitRun()(ctx, wd, "rev-parse", r.sha+"^{tree}")
		if err != nil || tree == "" {
			continue
		}
		var a wire.VerifyPushCheckAnswer
		q := url.Values{"repo": {repo}, "tree": {tree}}
		if err := d.call(ctx, http.MethodGet, "/v1/verify/covered?"+q.Encode(), nil, &a); err != nil {
			c.pushCheckSkipped(err)
			return nil
		}
		if a.Covered || a.Mode == wire.PushCheckOff {
			continue
		}
		if settings == nil {
			settings = &wire.VerifyRepoSettings{}
			_ = d.call(ctx, http.MethodGet, "/v1/verify/settings?"+url.Values{"repo": {repo}}.Encode(), nil, settings)
		}
		msg := fmt.Sprintf("OverSire Verify: no full pass for %s (%s) on this tree.", r.sha[:min(7, len(r.sha))], r.branch)
		if len(a.Missing) > 0 {
			msg += " Jobs with no pass: " + strings.Join(a.Missing, ", ") + "."
		}
		msg += " Run: oversire verify --full -- " + missingCommand(*settings, a.Missing) + "."
		fmt.Fprintln(c.stderr(), msg)
		blocked = blocked || a.Mode == wire.PushCheckBlock
	}
	if blocked {
		fmt.Fprintln(c.stderr(), "To push anyway: OVERSIRE_VERIFY=off git push, or git push --no-verify.")
		return &exitError{1, errSilent}
	}
	return nil
}

// pushCheckSkipped writes one line when the daemon or its home does not answer. A timeout or an old daemon gives no line.
func (c *cli) pushCheckSkipped(err error) {
	var de *daemonError
	if !errors.As(err, &de) {
		return
	}
	switch {
	case de.Status == 0:
		fmt.Fprintln(c.stderr(), "OverSire Verify: the daemon does not answer. No push check.")
	case de.Status == http.StatusServiceUnavailable || de.Status == http.StatusBadGateway:
		fmt.Fprintln(c.stderr(), "OverSire Verify: the home daemon is offline. No push check.")
	}
}

// missingCommand gives the first command of the jobs with no pass, as a hint.
func missingCommand(s wire.VerifyRepoSettings, missing []string) string {
	for _, j := range s.Jobs {
		if !slices.Contains(missing, j.Name()) || len(j.Commands) == 0 {
			continue
		}
		cmd := j.Commands[0]
		colon, space := strings.Index(cmd, ":"), strings.IndexAny(cmd, " \t")
		if colon > 0 && (space < 0 || colon < space) {
			return strings.TrimSpace(cmd[colon+1:]) + " (in " + cmd[:colon] + ")"
		}
		return cmd
	}
	return "<command>"
}

func (c *cli) verifyPushCheckStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify push-check status", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var page verify.HookStatusPage
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/push-check", 0, nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	if len(page.Repos) == 0 {
		fmt.Fprintln(c.out, "No repos yet. The daemon checks the hooks 1 min after the start, then each 10 min.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, r := range page.Repos {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Repo, r.Mode, r.State, r.GitDir)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, r := range page.Repos {
		if r.Hint != "" {
			fmt.Fprintf(c.out, "%s: %s\n", r.Repo, r.Hint)
		}
	}
	return nil
}

// verifyRepo shows or changes the Verify settings of a repo.
func (c *cli) verifyRepo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify repo", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	repoFlag := fs.String("repo", "", "")
	push := fs.String("push-check", "", "")
	var covers, uncovers, envs, links stringList
	fs.Var(&covers, "cover", "")
	fs.Var(&uncovers, "uncover", "")
	fs.Var(&envs, "env", "")
	fs.Var(&links, "link", "")
	prepare := fs.String("prepare", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) > 0 {
		return verifyUsageErr()
	}
	switch wire.VerifyPushCheck(*push) {
	case "", wire.PushCheckWarn, wire.PushCheckBlock, wire.PushCheckOff:
	default:
		return verifyUsageErr()
	}
	prepareSet := false
	fs.Visit(func(f *flag.Flag) { prepareSet = prepareSet || f.Name == "prepare" })
	if prepareSet && strings.TrimSpace(*prepare) == "" {
		return verifyUsageErr()
	}
	repo, err := c.ciRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	path := "/v1/verify/settings?" + url.Values{"repo": {repo}}.Encode()
	var s wire.VerifyRepoSettings
	if err := cl.call(ctx, http.MethodGet, path, 0, nil, &s); err != nil {
		return err
	}
	changed := false
	fs.Visit(func(*flag.Flag) { changed = true })
	if changed {
		if err := applyRepoFlags(&s, wire.VerifyPushCheck(*push), covers, uncovers, envs, links, strings.TrimSpace(*prepare)); err != nil {
			return &exitError{exitVerifyUsage, err}
		}
		if err := cl.call(ctx, http.MethodPut, path, 0, s, &s); err != nil {
			return err
		}
	}
	if *asJSON {
		return c.ciJSON(s)
	}
	fmt.Fprintf(c.out, "%s  push check: %s\n", s.Repo, cmp.Or(s.PushCheck, wire.PushCheckWarn))
	for _, j := range s.Jobs {
		name := j.Job
		if j.Workflow != "" {
			name = j.Workflow + "/" + j.Job
		}
		cmds := strings.Join(j.Commands, "; ")
		if cmds == "" {
			cmds = "(one full pass)"
		}
		fmt.Fprintf(c.out, "  cover %s: %s\n", name, cmds)
	}
	if len(s.Env) > 0 {
		fmt.Fprintf(c.out, "  env %s\n", strings.Join(s.Env, ", "))
	}
	if len(s.Links) > 0 {
		fmt.Fprintf(c.out, "  links %s\n", strings.Join(s.Links, ", "))
	}
	if s.Prepare != "" {
		fmt.Fprintf(c.out, "  prepare %s\n", s.Prepare)
	}
	return nil
}

// applyRepoFlags changes s. --cover JOB=[DIR:]CMD adds a command to a job, --uncover JOB removes the job,
// --env and --link replace their lists, and "--link none" clears the links. --prepare sets the prepare command, and "none" clears it.
func applyRepoFlags(s *wire.VerifyRepoSettings, push wire.VerifyPushCheck, covers, uncovers, envs, links []string, prepare string) error {
	if push != "" {
		s.PushCheck = push
	}
	for _, name := range uncovers {
		s.Jobs = slices.DeleteFunc(s.Jobs, func(j wire.VerifyJobCover) bool { return j.Name() == name })
	}
	for _, cv := range covers {
		job, cmd, ok := strings.Cut(cv, "=")
		job, cmd = strings.TrimSpace(job), strings.TrimSpace(cmd)
		if !ok || job == "" || cmd == "" {
			return fmt.Errorf("Give --cover as JOB=[DIR:]COMMAND, not %q.", cv)
		}
		i := slices.IndexFunc(s.Jobs, func(j wire.VerifyJobCover) bool { return j.Workflow == "" && j.Job == job })
		if i < 0 {
			s.Jobs = append(s.Jobs, wire.VerifyJobCover{Job: job})
			i = len(s.Jobs) - 1
		}
		if !slices.Contains(s.Jobs[i].Commands, cmd) {
			s.Jobs[i].Commands = append(s.Jobs[i].Commands, cmd)
		}
	}
	if len(envs) > 0 {
		s.Env = envs
	}
	if slices.Contains(links, "none") {
		if len(links) > 1 {
			return fmt.Errorf("Give --link none alone.")
		}
		s.Links = nil
	} else if len(links) > 0 {
		s.Links = links
	}
	switch prepare {
	case "":
	case "none":
		s.Prepare = ""
	default:
		s.Prepare = prepare
	}
	if s.Jobs == nil {
		s.Jobs = []wire.VerifyJobCover{}
	}
	return nil
}

// verifyStatuses lists the commit statuses that the daemons posted for a commit.
func (c *cli) verifyStatuses(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify statuses", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	repoFlag := fs.String("repo", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) > 1 {
		return verifyUsageErr()
	}
	repo, err := c.ciRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	sha := ""
	if len(pos) == 1 {
		wd, _ := c.workdir()
		if sha, err = c.gitRun()(ctx, wd, "rev-parse", pos[0]+"^{commit}"); err != nil || sha == "" {
			sha = pos[0]
		}
	} else if sha, err = c.gitDir().Head(ctx); err != nil {
		return err
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var page wire.VerifyStatusesPage
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/statuses?"+url.Values{"repo": {repo}, "sha": {sha}}.Encode(), 0, nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	if len(page.Statuses) == 0 {
		fmt.Fprintf(c.out, "No statuses for %s.\n", sha[:min(7, len(sha))])
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, s := range page.Statuses {
		fmt.Fprintf(tw, "oversire/verify/%s\t%s\t%s\t%s\t%s\n", s.Job, s.State, s.Machine, s.Run, s.At.Local().Format("Jan 2 15:04"))
	}
	return tw.Flush()
}
