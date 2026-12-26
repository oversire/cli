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
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	usagestore "github.com/oversire/cli/internal/usage"
)

const (
	itemTimeTieLine    = "  oversire item time tie <KEY> --session S [--agent main|ID] [--since T] [--until T] [--json]"
	itemTimeUntieLine  = "  oversire item time untie --session S [--agent main|ID] [--since T] [--until T] [--json]"
	itemTimeUntiedLine = "  oversire item time untied [--project P] [--repo R] [--days N] [--limit N] [--json]"
	itemTimeTieFlags   = `--session takes the harness session id, or its first 8 or more characters. --agent main ties the main session,
--agent ID one subagent. With no --agent, all agents. --since and --until take the forms of oversire item time. With no bound,
the window is the full session. A manual tie wins over each inferred tie. It never changes an exact tie.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`
	itemTimeUntiedFlags = `Lists the sessions with the most untied agent time in the last --days (default 30), the largest first.
--project P keeps the sessions with tied time of P, or with a repo that has tied time of P. --limit is at most 200 (default 20).
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`
)

// itemTimeTie runs `oversire item time tie` and, with untie, `oversire item time untie`.
func (c *cli) itemTimeTie(ctx context.Context, args []string, untie bool) error {
	line := itemTimeTieLine
	if untie {
		line = itemTimeUntieLine
	}
	req := &usagestore.AgentSpanTieRequest{Untie: untie}
	asJSON, err := c.itemTimeTieArgs(req, args)
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, "usage:\n"+line+"\n"+itemTimeTieFlags)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var res usagestore.AgentSpanTieResult
	if err := d.call(ctx, http.MethodPost, "/v1/spans/ties", *req, &res); err != nil {
		return tieErr(err)
	}
	if asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	return c.itemTimeTiePrint(req.Untie, res)
}

// itemTimeTieArgs fills req from the arguments. Each error is a usage error.
func (c *cli) itemTimeTieArgs(req *usagestore.AgentSpanTieRequest, args []string) (asJSON bool, err error) {
	fs := flag.NewFlagSet("item time tie", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.String("session", "", "the session id or a prefix")
	agent := fs.String("agent", "", "main or a subagent id")
	since := fs.String("since", "", "the start")
	until := fs.String("until", "", "the end")
	fs.BoolVar(&asJSON, "json", false, "print the answer as JSON")
	pos, err := itemTimeWords(fs, args)
	if err != nil {
		return asJSON, err
	}
	req.Session, req.Agent = strings.TrimSpace(*session), strings.TrimSpace(*agent)
	switch {
	case req.Untie && len(pos) != 0:
		return asJSON, errors.New("An untie takes no item key.")
	case !req.Untie && len(pos) != 1:
		return asJSON, errors.New("Give one item key.")
	case req.Session == "":
		return asJSON, errors.New("Give --session.")
	}
	if !req.Untie {
		if req.Item, err = itemTimeKey(pos[0]); err != nil {
			return asJSON, err
		}
	}
	if err := c.itemTimeTieBound(*since, false, &req.Since); err != nil {
		return asJSON, err
	}
	return asJSON, c.itemTimeTieBound(*until, true, &req.Until)
}

// itemTimeTieBound sets dst from --since, or from --until when end is true. An empty value sets nothing.
func (c *cli) itemTimeTieBound(v string, end bool, dst *time.Time) (err error) {
	if v == "" {
		return nil
	}
	s, err := c.timeBound(v, end)
	if err != nil {
		return err
	}
	*dst, err = time.Parse(time.RFC3339, s)
	return err
}

func (c *cli) itemTimeTiePrint(untie bool, res usagestore.AgentSpanTieResult) (err error) {
	switch {
	case !untie:
		_, err = fmt.Fprintf(c.out, "Tied %d spans and %d usage rows of session %s to %s.\n", res.Spans, res.Usage, res.Session, res.Item)
	case res.Item != "":
		_, err = fmt.Fprintf(c.out, "Untied %d spans and %d usage rows of session %s from %s.\n", res.Spans, res.Usage, res.Session, res.Item)
	default:
		_, err = fmt.Fprintf(c.out, "Untied %d spans and %d usage rows of session %s.\n", res.Spans, res.Usage, res.Session)
	}
	return err
}

// tieErr maps a failed call as usageErr does, with the hint for a daemon that has no tie routes.
func tieErr(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon has no tie route. Update oversire on the home Mac.")
	}
	return usageErr(err)
}

// itemTimeUntied runs `oversire item time untied`.
func (c *cli) itemTimeUntied(ctx context.Context, args []string) error {
	usage := "usage:\n" + itemTimeUntiedLine + "\n" + itemTimeUntiedFlags
	fs := flag.NewFlagSet("item time untied", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	project := fs.String("project", "", "the project")
	repo := fs.String("repo", "", "the repo")
	days := fs.Int("days", 0, "the days")
	limit := fs.Int("limit", 0, "the most sessions")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	bad := func(err error) error { return &exitError{2, fmt.Errorf("%w\n%s", err, usage)} }
	if err := fs.Parse(args); err != nil {
		return bad(err)
	}
	if fs.NArg() != 0 {
		return bad(fmt.Errorf("unknown argument %q", fs.Arg(0)))
	}
	q := url.Values{}
	if p := strings.TrimSpace(*project); p != "" {
		q.Set("project", p)
	}
	if r := strings.TrimSpace(*repo); r != "" {
		q.Set("repo", r)
	}
	if *days != 0 {
		q.Set("days", strconv.Itoa(*days))
	}
	if *limit != 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page usagestore.AgentUntiedPage
	if err := d.call(ctx, http.MethodGet, "/v1/spans/untied?"+q.Encode(), nil, &page); err != nil {
		return tieErr(err)
	}
	if *asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(page)
	}
	if len(page.Sessions) == 0 {
		_, err := fmt.Fprintln(c.out, "No untied agent time.")
		return err
	}
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	at := func(t time.Time) string { return t.In(loc).Format("Jan 02 15:04") }
	tw := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tMACHINE\tREPO\tFIRST\tLAST\tMODEL\tMACHINE\tREMOTE\tYOU\tTOOLS\tACTIVE")
	for _, s := range page.Sessions {
		t := s.Time
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Session[:min(len(s.Session), 8)], s.Machine, s.Repo,
			at(s.First), at(s.Last), agentDur(t.Model), agentDur(t.Machine), agentDur(t.Remote), agentDur(t.You), agentDur(t.Tool),
			agentDur(s.ActiveMs))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "\nUntied time in all sessions: %s. Tie a session with: oversire item time tie <KEY> --session S\n",
		agentDur(page.ActiveMs))
	return err
}
