package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/gitremote"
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
	repo, ok := gitremote.ParseRemote(args[1])
	if !ok {
		return nil
	}
	refs := readPushRefs(c.in)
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
	if c.pushBlocked(ctx, &d, repo, refs) {
		fmt.Fprintln(c.stderr(), "To push anyway: OVERSIRE_VERIFY=off git push, or git push --no-verify.")
		return &exitError{1, errSilent}
	}
	return nil
}

// verifyPushRef is a ref that the push sends.
type verifyPushRef struct{ sha, branch string }

// readPushRefs reads the lines of the pre-push hook. A ref that the push deletes is not in the result.
func readPushRefs(in io.Reader) []verifyPushRef {
	var refs []verifyPushRef
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || f[1] == zeroSHA || strings.Trim(f[1], "0") == "" {
			continue
		}
		refs = append(refs, verifyPushRef{sha: f[1], branch: strings.TrimPrefix(f[2], "refs/heads/")})
	}
	return refs
}

// pushBlocked writes one line for each ref with no full pass, and tells if one of them blocks the push.
// A call with no answer stops the check. The refs before it still count.
func (c *cli) pushBlocked(ctx context.Context, d *daemonClient, repo string, refs []verifyPushRef) bool {
	wd, _ := c.workdir()
	blocked := false
	var settings *checks.VerifyRepoSettings
	for _, r := range refs {
		tree, err := c.gitRun()(ctx, wd, "rev-parse", r.sha+"^{tree}")
		if err != nil || tree == "" {
			continue
		}
		var a checks.VerifyPushCheckAnswer
		q := url.Values{"repo": {repo}, "tree": {tree}}
		if err := d.call(ctx, http.MethodGet, "/v1/verify/covered?"+q.Encode(), nil, &a); err != nil {
			c.pushCheckSkipped(err)
			return blocked
		}
		if a.Covered || a.Mode == checks.PushCheckOff {
			continue
		}
		if settings == nil {
			settings = &checks.VerifyRepoSettings{}
			_ = d.call(ctx, http.MethodGet, "/v1/verify/settings?"+url.Values{"repo": {repo}}.Encode(), nil, settings)
		}
		fmt.Fprintln(c.stderr(), r.noPassLine(*settings, a.Missing))
		blocked = blocked || a.Mode == checks.PushCheckBlock
	}
	return blocked
}

func (r verifyPushRef) noPassLine(s checks.VerifyRepoSettings, missing []string) string {
	msg := fmt.Sprintf("OverSire Verify: no full pass for %s (%s) on this tree.", r.sha[:min(7, len(r.sha))], r.branch)
	if len(missing) > 0 {
		msg += " Jobs with no pass: " + strings.Join(missing, ", ") + "."
	}
	return msg + " Run: oversire verify --full -- " + missingCommand(s, missing) + "."
}

// pushCheckSkipped writes one line when the daemon or its home does not answer. A timeout or an old daemon gives no line.
func (c *cli) pushCheckSkipped(err error) {
	var de *daemonError
	if !errors.As(err, &de) {
		return
	}
	switch de.Status {
	case 0:
		fmt.Fprintln(c.stderr(), "OverSire Verify: the daemon does not answer. No push check.")
	case http.StatusServiceUnavailable, http.StatusBadGateway:
		fmt.Fprintln(c.stderr(), "OverSire Verify: the home daemon is offline. No push check.")
	}
}

// missingCommand gives the first command of the jobs with no pass, as a hint.
func missingCommand(s checks.VerifyRepoSettings, missing []string) string {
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
	cmd, err := c.parseVerifyRepo(ctx, args)
	if err != nil {
		return err
	}
	repo, err := c.ciRepo(ctx, cmd.repo)
	if err != nil {
		return err
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	path := "/v1/verify/settings?" + url.Values{"repo": {repo}}.Encode()
	var s checks.VerifyRepoSettings
	if err := cl.call(ctx, http.MethodGet, path, 0, nil, &s); err != nil {
		return err
	}
	if len(cmd.set) > 0 {
		if err := applyRepoFlags(&s, cmd.flags); err != nil {
			return &exitError{exitVerifyUsage, err}
		}
		if err := cl.call(ctx, http.MethodPut, path, 0, s, &s); err != nil {
			return err
		}
	}
	if here := checks.VerifyOSName(runtime.GOOS); cmd.set["os"] && len(s.OS) > 0 && !slices.Contains(s.OS, here) {
		fmt.Fprintf(c.stderr(), "Note: this machine (%s) is not in the list. Verify refuses its test runs.\n", here)
	}
	if cmd.asJSON {
		return c.ciJSON(s)
	}
	c.printVerifyRepo(s)
	return nil
}

// verifyRepoCmd is a `verify repo` command that was read.
type verifyRepoCmd struct {
	repo   string
	asJSON bool
	set    map[string]bool // the given flags that change a setting
	flags  repoFlags
}

func (c *cli) parseVerifyRepo(ctx context.Context, args []string) (verifyRepoCmd, error) {
	var cmd verifyRepoCmd
	fs := flag.NewFlagSet("verify repo", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	repoFlag := fs.String("repo", "", "")
	push := fs.String("push-check", "", "")
	var covers, uncovers, envs, links, pins, unpins, wraps, unwraps stringList
	fs.Var(&covers, "cover", "")
	fs.Var(&uncovers, "uncover", "")
	fs.Var(&envs, "env", "")
	fs.Var(&links, "link", "")
	fs.Var(&pins, "pin", "")
	fs.Var(&unpins, "unpin", "")
	fs.Var(&wraps, "wrap", "")
	fs.Var(&unwraps, "unwrap", "")
	prepare := fs.String("prepare", "", "")
	oses := fs.String("os", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) > 0 {
		return cmd, verifyUsageErr()
	}
	switch checks.VerifyPushCheck(*push) {
	case "", checks.PushCheckWarn, checks.PushCheckBlock, checks.PushCheckOff:
	default:
		return cmd, verifyUsageErr()
	}
	cmd.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "repo" && f.Name != "json" {
			cmd.set[f.Name] = true
		}
	})
	if cmd.set["prepare"] && strings.TrimSpace(*prepare) == "" || cmd.set["os"] && strings.TrimSpace(*oses) == "" {
		return cmd, verifyUsageErr()
	}
	if wraps, err = c.repoRelatives(ctx, wraps); err != nil {
		return cmd, &exitError{exitVerifyUsage, err}
	}
	if unwraps, err = c.repoRelatives(ctx, unwraps); err != nil {
		return cmd, &exitError{exitVerifyUsage, err}
	}
	cmd.repo, cmd.asJSON = *repoFlag, *asJSON
	cmd.flags = repoFlags{push: checks.VerifyPushCheck(*push), covers: covers, uncovers: uncovers, envs: envs, links: links,
		pins: pins, unpins: unpins, wraps: wraps, unwraps: unwraps, prepare: strings.TrimSpace(*prepare), os: strings.TrimSpace(*oses)}
	return cmd, nil
}

func (c *cli) printVerifyRepo(s checks.VerifyRepoSettings) {
	fmt.Fprintf(c.out, "%s  push check: %s\n", s.Repo, cmp.Or(s.PushCheck, checks.PushCheckWarn))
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
	if len(s.Pins) > 0 {
		fmt.Fprintf(c.out, "  pins %s\n", strings.Join(s.Pins, ", "))
	}
	if len(s.OS) > 0 {
		fmt.Fprintf(c.out, "  os %s\n", strings.Join(s.OS, ", "))
	}
	if len(s.Wrappers) > 0 {
		fmt.Fprintf(c.out, "  wrappers %s\n", strings.Join(s.Wrappers, ", "))
	}
}

// repoFlags are the values of the flags of `verify repo` that change the settings. A zero field changes nothing.
type repoFlags struct {
	push                                                        checks.VerifyPushCheck
	covers, uncovers, envs, links, pins, unpins, wraps, unwraps []string
	prepare, os                                                 string
}

// applyRepoFlags changes s. --cover JOB=[DIR:]CMD adds a command to a job, --uncover JOB removes the job,
// --env and --link replace their lists, and "--link none" clears the links. --prepare sets the prepare command, and "none" clears it.
// --pin TOOL@VERSION sets the pin of a tool, --unpin TOOL removes it, and "--pin none" clears the pins.
// --os LIST sets the system list, and "none" clears it.
// --wrap PATH adds a test script (paths are from the repo root), "--wrap none" clears the list, and --unwrap PATH removes a script.
func applyRepoFlags(s *checks.VerifyRepoSettings, f repoFlags) error {
	if f.push != "" {
		s.PushCheck = f.push
	}
	if err := f.applyCovers(s); err != nil {
		return err
	}
	if len(f.envs) > 0 {
		s.Env = f.envs
	}
	if slices.Contains(f.links, "none") {
		if len(f.links) > 1 {
			return fmt.Errorf("Give --link none alone.")
		}
		s.Links = nil
	} else if len(f.links) > 0 {
		s.Links = f.links
	}
	switch f.prepare {
	case "":
	case "none":
		s.Prepare = ""
	default:
		s.Prepare = f.prepare
	}
	switch f.os {
	case "":
	case "none":
		s.OS = nil
	default:
		oses, err := checks.ParseVerifyOS(strings.Split(f.os, ","))
		if err != nil {
			return err
		}
		s.OS = oses
	}
	pins, err := applyPins(s.Pins, f.pins, f.unpins)
	if err != nil {
		return err
	}
	s.Pins = pins
	f.applyWraps(s)
	if s.Jobs == nil {
		s.Jobs = []checks.VerifyJobCover{}
	}
	return nil
}

// applyCovers removes the jobs of --uncover, then adds the command of each --cover to its job.
func (f repoFlags) applyCovers(s *checks.VerifyRepoSettings) error {
	for _, name := range f.uncovers {
		s.Jobs = slices.DeleteFunc(s.Jobs, func(j checks.VerifyJobCover) bool { return j.Name() == name })
	}
	for _, cv := range f.covers {
		job, cmd, ok := strings.Cut(cv, "=")
		job, cmd = strings.TrimSpace(job), strings.TrimSpace(cmd)
		if !ok || job == "" || cmd == "" {
			return fmt.Errorf("Give --cover as JOB=[DIR:]COMMAND, not %q.", cv)
		}
		i := slices.IndexFunc(s.Jobs, func(j checks.VerifyJobCover) bool { return j.Workflow == "" && j.Job == job })
		if i < 0 {
			s.Jobs = append(s.Jobs, checks.VerifyJobCover{Job: job})
			i = len(s.Jobs) - 1
		}
		if !slices.Contains(s.Jobs[i].Commands, cmd) {
			s.Jobs[i].Commands = append(s.Jobs[i].Commands, cmd)
		}
	}
	return nil
}

func (f repoFlags) applyWraps(s *checks.VerifyRepoSettings) {
	if slices.Contains(f.wraps, "none") {
		s.Wrappers = nil
	}
	for _, w := range f.wraps {
		if w != "none" && !slices.Contains(s.Wrappers, w) {
			s.Wrappers = append(s.Wrappers, w)
		}
	}
	for _, w := range f.unwraps {
		s.Wrappers = slices.DeleteFunc(s.Wrappers, func(x string) bool { return x == w })
	}
}

// repoRelatives gives each path as a slash path from the repo root. "none" stays as it is. A missing file gives a warning.
func (c *cli) repoRelatives(ctx context.Context, paths []string) ([]string, error) {
	g := c.gitDir()
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "none" {
			out = append(out, p)
			continue
		}
		rel, err := repoRelative(ctx, g, p)
		if err != nil {
			return nil, err
		}
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(g.dir, abs)
		}
		if _, err := os.Stat(abs); err != nil {
			fmt.Fprintf(c.stderr(), "Warning: %s does not exist.\n", p)
		}
		out = append(out, rel)
	}
	return out, nil
}

// repoRelative gives p as a slash path from the root of the git repo of g. A bare name is a path in the folder of g.
func repoRelative(ctx context.Context, g gitDir, p string) (string, error) {
	root, err := g.run(ctx, g.dir, "rev-parse", "--show-toplevel")
	if err != nil || root == "" {
		return "", errors.New("Run this command in a git folder, to give the test script as a path of the repo.")
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	wd := g.dir
	if r, err := filepath.EvalSymlinks(wd); err == nil {
		wd = r
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(wd, p)
	}
	rel, err := filepath.Rel(root, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("The path %q is not in the repo %s.", p, root)
	}
	return filepath.ToSlash(rel), nil
}

// applyPins reads the --pin values in order: "none" clears the list, TOOL@VERSION sets the pin of that tool.
// Then each --unpin TOOL removes the pin of that tool. The result is sorted by tool. An empty result is nil.
func applyPins(have, pins, unpins []string) ([]string, error) {
	byTool := map[string]string{}
	toolOf := func(p string) string { i := strings.LastIndex(p, "@"); return p[:max(i, 0)] }
	for _, p := range have {
		byTool[toolOf(p)] = p
	}
	for _, p := range pins {
		if p == "none" {
			clear(byTool)
			continue
		}
		t, err := checks.ParseVerifyPin(p)
		if err != nil {
			return nil, err
		}
		byTool[t.Name] = t.Name + "@" + t.Version
	}
	for _, name := range unpins {
		delete(byTool, name)
	}
	var out []string
	for _, tool := range slices.Sorted(maps.Keys(byTool)) {
		out = append(out, byTool[tool])
	}
	return out, nil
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
	var page checks.VerifyStatusesPage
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
