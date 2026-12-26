package main

import (
	"bytes"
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
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/session"
	usagestore "github.com/oversire/cli/internal/usage"
)

const (
	itemTimeLine  = "  oversire item time <KEY> [--tree] [--wall] [--spans] [--agent main|ID] [--since T] [--until T] [--json]"
	itemTimeFlags = `--tree adds the sub-items, or the items of an epic, with one row for each item and the row Not tied. --wall adds the wall time.
--spans lists the spans one by one in place of the summary. --agent main gives the main session, --agent ID one subagent.
--since and --until take an RFC 3339 time, a date (YYYY-MM-DD, in your zone), or for --since 30d, 7d, 24h, 2w or today.
A time with ≈ includes the run of the tool after an approval. --json prints the answer of the daemon.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`
	spanPageLimit = 500
)

// itemTimeCall is the arguments of `oversire item time <KEY>`.
type itemTimeCall struct {
	key                       string
	tree, wall, spans, asJSON bool
	agent, since, until       string
	q                         url.Values
}

func (c *cli) itemTime(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "tie", "untie":
			return c.itemTimeTie(ctx, args[1:], args[0] == "untie")
		case "untied":
			return c.itemTimeUntied(ctx, args[1:])
		}
	}
	t, err := c.itemTimeArgs(args)
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, "usage:\n"+itemTimeLine+"\n"+itemTimeFlags)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	tp := timePrinter{w: c.out, loc: c.zone, tree: t.tree}
	if tp.loc == nil {
		tp.loc = time.Local
	}
	base := "/v1/items/" + url.PathEscape(t.key)
	if t.spans {
		return c.itemTimeSpans(ctx, d, base+"/spans", t, tp)
	}
	return c.itemTimeTotals(ctx, d, base+"/time?"+t.q.Encode(), t, tp)
}

// itemTimeArgs reads the flags, the key and the query. Each error is a usage error.
func (c *cli) itemTimeArgs(args []string) (*itemTimeCall, error) {
	t := &itemTimeCall{q: url.Values{}}
	fs := flag.NewFlagSet("item time", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&t.tree, "tree", false, "add the sub-items")
	fs.BoolVar(&t.wall, "wall", false, "add the wall time")
	fs.BoolVar(&t.spans, "spans", false, "list the spans")
	fs.StringVar(&t.agent, "agent", "", "main or a subagent id")
	fs.StringVar(&t.since, "since", "", "the start")
	fs.StringVar(&t.until, "until", "", "the end")
	fs.BoolVar(&t.asJSON, "json", false, "print the answer as JSON")
	pos, err := itemTimeWords(fs, args)
	if err != nil {
		return nil, err
	}
	if len(pos) != 1 {
		return nil, errors.New("Give one item key.")
	}
	if t.key, err = itemTimeKey(pos[0]); err != nil {
		return nil, err
	}
	return t, c.itemTimeQuery(t)
}

// itemTimeWords takes the flags before and after the positional arguments, and gives the positional arguments.
func itemTimeWords(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
}

// itemTimeKey gives the key of an item, or of an epic.
func itemTimeKey(arg string) (string, error) {
	key, err := session.NormalKey(arg)
	if err != nil {
		return usageEpicKey(arg)
	}
	return key, nil
}

func (c *cli) itemTimeQuery(t *itemTimeCall) error {
	if t.tree {
		t.q.Set("tree", "1")
	}
	if t.wall {
		t.q.Set("wall", "1")
	}
	if a := strings.TrimSpace(t.agent); a != "" {
		t.q.Set("agent", a)
	}
	for _, b := range []struct{ name, v string }{{"since", t.since}, {"until", t.until}} {
		if b.v == "" {
			continue
		}
		at, err := c.timeBound(b.v, b.name == "until")
		if err != nil {
			return err
		}
		t.q.Set(b.name, at)
	}
	return nil
}

// itemTimeSpans prints the spans of the item one by one.
func (c *cli) itemTimeSpans(ctx context.Context, d daemonClient, path string, t *itemTimeCall, tp timePrinter) error {
	page, err := c.allSpans(ctx, d, path, t.q)
	if err != nil {
		return timeErr(err)
	}
	if t.asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(page)
	}
	return tp.spans(page)
}

// itemTimeTotals prints the summary of the agent time of the item.
func (c *cli) itemTimeTotals(ctx context.Context, d daemonClient, path string, t *itemTimeCall, tp timePrinter) error {
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return timeErr(err)
	}
	if t.asJSON {
		_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var page usagestore.AgentTimePage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	return tp.page(page)
}

// timeBound turns --since or --until into an RFC 3339 time. A date is the start of the day in the zone of the CLI,
// and in --until the start of the next day.
func (c *cli) timeBound(v string, end bool) (string, error) {
	s := v
	var err error
	if end {
		err = checkUsageTime(v)
	} else {
		s, err = c.usageSince(v)
	}
	if err != nil {
		return "", err
	}
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	if d, err := time.ParseInLocation(time.DateOnly, s, loc); err == nil {
		if end {
			d = d.AddDate(0, 0, 1)
		}
		return d.UTC().Format(time.RFC3339), nil
	}
	return s, nil
}

// allSpans reads each page of the span route and gives the spans in start order.
func (c *cli) allSpans(ctx context.Context, d daemonClient, path string, q url.Values) (usagestore.AgentSpanPage, error) {
	all := usagestore.AgentSpanPage{Spans: []usagestore.AgentSpan{}}
	var after int64
	for {
		q.Set("after", strconv.FormatInt(after, 10))
		q.Set("limit", strconv.Itoa(spanPageLimit))
		var p usagestore.AgentSpanPage
		if err := d.call(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &p); err != nil {
			return all, err
		}
		all.Spans, all.Next = append(all.Spans, p.Spans...), p.Next
		if !p.More || p.Next <= after {
			break
		}
		after = p.Next
	}
	slices.SortStableFunc(all.Spans, func(a, b usagestore.AgentSpan) int { return a.Start.Compare(b.Start) })
	return all, nil
}

// timeErr maps a failed call as usageErr does, with the hint for a daemon that has no time routes.
func timeErr(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New("The daemon does not serve agent time. Update it: oversire update")
	}
	return usageErr(err)
}

// agentDur writes a time as the app does: 820 ms, 42s, 18m 02s, 1h 04m.
func agentDur(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 60_000:
		return fmt.Sprintf("%ds", ms/1000)
	case ms < 3_600_000:
		return fmt.Sprintf("%dm %02ds", ms/60_000, ms/1000%60)
	}
	return fmt.Sprintf("%dh %02dm", ms/3_600_000, ms/60_000%60)
}

// timePrinter prints the answers of the time routes as text, in the zone loc.
type timePrinter struct {
	w    io.Writer
	loc  *time.Location
	tree bool
}

func (t timePrinter) at(v time.Time) string { return v.In(t.loc).Format("Jan 02 15:04:05.000") }

func agentName(subagent string) string {
	if subagent == "" {
		return "main"
	}
	return subagent
}

func kindSub(s usagestore.AgentSpan) string {
	if s.Sub == "" {
		return string(s.Kind)
	}
	return string(s.Kind) + "·" + s.Sub
}

func splitCells(s usagestore.AgentTimeSplit) string {
	return strings.Join([]string{agentDur(s.Model), agentDur(s.Machine), agentDur(s.Remote), agentDur(s.You), agentDur(s.Tool), agentDur(s.Active())}, "\t")
}

func (t timePrinter) page(p usagestore.AgentTimePage) error {
	if p.First.IsZero() {
		_, err := fmt.Fprintf(t.w, "%s  no agent time\n", p.Key)
		return err
	}
	t.totals(p)
	if w := p.Wall; w != nil {
		fmt.Fprintln(t.w, "\nWALL TIME")
		fmt.Fprintf(t.w, "%-9s%s\n%-9s%s\n%-9s%.2f×\n%-9s%s\n%-9s%s\n", "wall", agentDur(w.WallMs), "agent", agentDur(w.AgentMs),
			"parallel", w.Parallel, "blocked", agentDur(w.BlockedMs), "idle", agentDur(w.IdleMs))
	}
	tw := tabwriter.NewWriter(t.w, 0, 0, 2, ' ', 0)
	if t.tree || p.Wall != nil {
		t.items(tw, p)
	}
	t.phasesAndAgents(tw, p)
	t.waits(tw, p.Waits)
	t.sources(tw, p)
	fmt.Fprintln(tw, "\nLONGEST SPANS\tEND\tTIME\tKIND\tAGENT\tNAME")
	for _, s := range p.Longest {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.at(s.Start), t.at(s.End), spanDur(s), kindSub(s), agentName(s.Subagent), s.Name)
	}
	return tw.Flush()
}

// totals prints the head of the page: the agent time, the open time and the share of each part.
func (t timePrinter) totals(p usagestore.AgentTimePage) {
	active := p.Total.Active()
	fmt.Fprintf(t.w, "%s  agent time %s\n", p.Key, agentDur(active))
	fmt.Fprintf(t.w, "%-8s%s → %s  %s, idle %s\n", "open", t.at(p.First), t.at(p.Last), agentDur(p.OpenMs), agentDur(p.IdleMs))
	share := func(ms int64) string { return fmt.Sprintf("%d%%", ms*100/max(active, 1)) }
	you := agentDur(p.Total.You)
	if p.ApproxMs > 0 {
		you = "≈ " + you
	}
	for _, r := range []struct {
		label, v string
		ms       int64
	}{{"model", agentDur(p.Total.Model), p.Total.Model}, {"machine", agentDur(p.Total.Machine), p.Total.Machine},
		{"remote", agentDur(p.Total.Remote), p.Total.Remote}, {"you", you, p.Total.You}, {"tools", agentDur(p.Total.Tool), p.Total.Tool}} {
		fmt.Fprintf(t.w, "%-8s%s  %s\n", r.label, r.v, share(r.ms))
	}
}

// items prints one row for each item of the page.
func (t timePrinter) items(tw io.Writer, p usagestore.AgentTimePage) {
	fmt.Fprint(tw, "\nITEM\tMODEL\tMACHINE\tREMOTE\tYOU\tTOOLS\tACTIVE\tWORKED\tOPEN\tTIED BY")
	if p.Wall != nil {
		fmt.Fprint(tw, "\tWALL\tALONE")
	}
	fmt.Fprintln(tw)
	for _, r := range p.Items {
		item := r.Item
		if item == "" {
			item = "Not tied"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s", item, splitCells(r.Time), agentDur(r.ActiveMs), agentDur(r.OpenMs), r.Tie)
		if p.Wall != nil {
			fmt.Fprintf(tw, "\t%s\t%s", agentDur(r.WallMs), agentDur(r.AloneMs))
		}
		fmt.Fprintln(tw)
	}
}

func (t timePrinter) phasesAndAgents(tw io.Writer, p usagestore.AgentTimePage) {
	fmt.Fprintln(tw, "\nPHASE\tMODEL\tMACHINE\tREMOTE\tYOU\tTOOLS\tACTIVE")
	for _, ph := range p.Phases {
		fmt.Fprintf(tw, "%s\t%s\n", ph.Phase, splitCells(ph.Time))
	}
	fmt.Fprintln(tw, "\nAGENT\tTYPE\tMODEL\tITEM\tFIRST\tLAST\tSPANS\tACTIVE")
	for _, a := range p.Agents {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n", agentName(a.Subagent), a.SubagentType, a.Model, a.Item, t.at(a.First), t.at(a.Last),
			a.Spans, agentDur(a.Time.Active()))
	}
}

func (t timePrinter) waits(tw io.Writer, w usagestore.AgentTimeWaits) {
	fmt.Fprintln(tw, "\nWAITS ON YOU\tCOUNT\tTOTAL\tMEDIAN\tLONGEST")
	waits := []struct {
		name string
		s    *usagestore.AgentWaitStats
	}{{"approvals", &w.Approvals}, {"questions", &w.Questions}, {"reviews", w.Reviews}}
	for _, r := range waits {
		if r.s != nil {
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s %s\n", r.name, r.s.Count, agentDur(r.s.TotalMs), agentDur(r.s.MedianMs), agentDur(r.s.LongestMs), r.s.LongestName)
		}
	}
}

// sources prints the machine time by command and the remote time by source.
func (t timePrinter) sources(tw io.Writer, p usagestore.AgentTimePage) {
	for _, block := range []struct {
		title string
		rows  []usagestore.AgentTimeSub
	}{{"MACHINE BY COMMAND", p.Machine}, {"REMOTE BY SOURCE", p.Remote}} {
		if len(block.rows) == 0 {
			continue
		}
		fmt.Fprintf(tw, "\n%s\tTIME\n", block.title)
		for _, r := range block.rows {
			name := r.Sub
			if r.Host != "" {
				name += " (" + r.Host + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\n", name, agentDur(r.Ms))
		}
	}
}

// spanDur is the length of a span, with ≈ when its end is not the time of the decision.
func spanDur(s usagestore.AgentSpan) string {
	d := agentDur(s.End.Sub(s.Start).Milliseconds())
	if s.Approx {
		return "≈ " + d
	}
	return d
}

func (t timePrinter) spans(p usagestore.AgentSpanPage) error {
	if len(p.Spans) == 0 {
		_, err := fmt.Fprintln(t.w, "No spans.")
		return err
	}
	tw := tabwriter.NewWriter(t.w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "START\tEND\tTIME\tKIND\tNAME\tITEM\tAGENT\tSOURCE")
	for _, s := range p.Spans {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.at(s.Start), t.at(s.End), spanDur(s), kindSub(s), s.Name, s.Item,
			agentName(s.Subagent), s.Source)
	}
	return tw.Flush()
}
