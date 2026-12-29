package cli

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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

const (
	agentUsageLine = `  oversire agent usage [NAME] [--item KEY | --epic KEY | --project P] [--by agent|phase|model|item|day|session]
                       [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an agent, or of all agents
`
	agentAccountUsageLine = `  oversire agent account usage [ACCOUNT] [--item KEY | --epic KEY | --project P] [--by account|agent|model|phase|day]
                       [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an agent account, or of all
`
	itemUsageLine = `  oversire item usage <KEY> [--tree] [--by phase|agent|model|session|day] [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an item by phase
`
	epicUsageLine = `  oversire epic usage <epic> [--by item|phase|agent|model|day] [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an epic and its items
`
	usageFlagsHelp = `--since is 30d, 7d, 24h, 2w, today, a date or an RFC 3339 time (default 30d). --until is a date or a time. A date is in your zone.
A group with no agent shows (no agent), with no account unknown, and with no project Other. --cost adds the list value and the estimated cost (USD). A value with ≈ is not final.
--list prices each model at the list price of the API, also for an account with no price.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`
)

// usageScope is the filter of a usage command.
type usageScope struct {
	agent, account, item, epic, project string
	tree                                bool
}

// usageCmd describes one usage command for usageReport.
type usageCmd struct {
	name       string   // for the flag errors, for example "agent usage"
	usage      string   // the usage text of the command
	by         []string // the dimensions that --by accepts
	scopeFlags bool     // the command takes --item, --epic and --project
	treeFlag   bool     // the command takes --tree
	// positional reads the words that are not flags. It sets the scope and gives the default --by.
	positional func(ctx context.Context, d DaemonClient, pos []string, s *usageScope) (defBy string, err error)
}

func (c *CLI) agentUsage(ctx context.Context, args []string) error {
	return c.usageReport(ctx, usageCmd{name: "agent usage", usage: agentUsageLine + usageFlagsHelp,
		by: []string{"agent", "phase", "model", "item", "day", "session"}, scopeFlags: true,
		positional: func(_ context.Context, _ DaemonClient, pos []string, s *usageScope) (string, error) {
			switch len(pos) {
			case 0:
				return "agent", nil
			case 1:
				s.agent = pos[0]
				return "phase", nil
			}
			return "", usageArgError("Give at most one agent name.")
		}}, args)
}

func (c *CLI) agentAccountUsage(ctx context.Context, args []string) error {
	return c.usageReport(ctx, usageCmd{name: "agent account usage", usage: agentAccountUsageLine + usageFlagsHelp,
		by: []string{"account", "agent", "model", "phase", "day"}, scopeFlags: true,
		positional: func(ctx context.Context, d DaemonClient, pos []string, s *usageScope) (string, error) {
			switch len(pos) {
			case 0:
				return "account", nil
			case 1:
				id, err := c.usageAccount(ctx, d, pos[0])
				s.account = id
				return "agent", err
			}
			return "", usageArgError("Give at most one account.")
		}}, args)
}

// usageAccount resolves an observed account (the full id, its end or a secret ref). A defined account id goes as it is.
func (c *CLI) usageAccount(ctx context.Context, d DaemonClient, q string) (string, error) {
	if q == "unknown" {
		return q, nil
	}
	var page agent.AgentAccountsPage
	err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page)
	if err != nil {
		if strings.Contains(q, ":") && !errors.Is(err, session.ErrNoDaemon) {
			return q, nil
		}
		return "", usageErr(err)
	}
	a, err := findAccount(page.Accounts, q)
	switch {
	case err == nil:
		return a.ID, nil
	case strings.Contains(q, ":") && !strings.Contains(err.Error(), "more than one"):
		return q, nil
	}
	if _, ok := errors.AsType[*ExitError](err); !ok {
		err = &ExitError{2, err}
	}
	return "", err
}

func (c *CLI) itemTokens(ctx context.Context, args []string) error {
	return c.usageReport(ctx, usageCmd{name: "item usage", usage: "usage:\n" + itemUsageLine + usageFlagsHelp,
		by: []string{"phase", "agent", "model", "session", "day"}, treeFlag: true,
		positional: func(_ context.Context, _ DaemonClient, pos []string, s *usageScope) (string, error) {
			if len(pos) != 1 {
				return "", usageArgError("Give one item key.")
			}
			key, err := usageKey(pos[0])
			s.item = key
			return "phase", err
		}}, args)
}

func (c *CLI) epicTokens(ctx context.Context, args []string) error {
	return c.usageReport(ctx, usageCmd{name: "epic usage", usage: "usage:\n" + epicUsageLine + usageFlagsHelp,
		by: []string{"item", "phase", "agent", "model", "day"},
		positional: func(_ context.Context, _ DaemonClient, pos []string, s *usageScope) (string, error) {
			if len(pos) != 1 {
				return "", usageArgError("Give one epic key.")
			}
			key, err := usageEpicKey(pos[0])
			s.epic = key
			return "item", err
		}}, args)
}

func (c *CLI) usageNow() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// usageZone gives the name of the local zone for the query, or "" when it has none.
func (c *CLI) usageZone() string {
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	if n := loc.String(); n != "Local" {
		return n
	}
	if tz := c.env("TZ"); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(filepath.ToSlash(link), "zoneinfo/"); ok {
			return name
		}
	}
	return ""
}

// usageSince turns --since into the value of the route: a time for 30d, 7d, 24h and 2w, else a date or an RFC 3339 time as it is.
func (c *CLI) usageSince(v string) (string, error) {
	now := c.usageNow()
	if v == "today" {
		loc := c.zone
		if loc == nil {
			loc = time.Local
		}
		return now.In(loc).Format(time.DateOnly), nil
	}
	if n, err := strconv.Atoi(v[:max(len(v)-1, 0)]); err == nil && n > 0 && len(v) > 1 {
		switch v[len(v)-1] {
		case 'd':
			return now.AddDate(0, 0, -n).UTC().Format(time.RFC3339), nil
		case 'w':
			return now.AddDate(0, 0, -7*n).UTC().Format(time.RFC3339), nil
		case 'h':
			return now.Add(-time.Duration(n) * time.Hour).UTC().Format(time.RFC3339), nil
		}
	}
	return v, checkUsageTime(v)
}

func checkUsageTime(v string) error {
	if _, err := time.Parse(time.DateOnly, v); err == nil {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, v); err == nil {
		return nil
	}
	return fmt.Errorf("%q is not 30d, 7d, 24h, today, a date (YYYY-MM-DD) or an RFC 3339 time.", v)
}

// usageReport parses the flags, asks the daemon for the totals and prints the table or the JSON.
func (c *CLI) usageReport(ctx context.Context, u usageCmd, args []string) error {
	f, err := u.flags(args)
	if err != nil {
		return u.bad(err)
	}
	scope, err := f.scope()
	if err != nil {
		return u.bad(err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	defBy, err := u.positional(ctx, d, f.words, &scope)
	if argErr, ok := errors.AsType[usageArgError](err); ok {
		return u.bad(argErr)
	} else if err != nil {
		return usageErr(err)
	}
	scope.tree = f.tree
	dims, err := u.dims(f.by, defBy)
	if err != nil {
		return u.bad(err)
	}
	q, err := c.usageQuery(dims, scope, f)
	if err != nil {
		return u.bad(err)
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/usage?"+q.Encode(), nil, &raw); err != nil {
		return usageErr(err)
	}
	if f.asJSON {
		_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var page usage.TokenUsagePage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	withCost := f.cost || f.list
	printUsage(c.out, page, withCost)
	if withCost && page.Total.Cost == nil {
		fmt.Fprintln(c.stderr(), "The home daemon does not price usage. Update it: oversire update")
	}
	return nil
}

// bad makes the error of a wrong use of the command.
func (u usageCmd) bad(err error) error { return &ExitError{2, fmt.Errorf("%w\n%s", err, u.usage)} }

// usageFlags holds the flags and the words of a usage command.
type usageFlags struct {
	by, since, until, item, epic, project string
	asJSON, cost, list, tree              bool
	words                                 []string
}

// flags reads the words of a usage command.
func (u usageCmd) flags(args []string) (usageFlags, error) {
	var f usageFlags
	fs := flag.NewFlagSet(u.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.by, "by", "", "the groups")
	fs.StringVar(&f.since, "since", "", "the start")
	fs.StringVar(&f.until, "until", "", "the end")
	fs.BoolVar(&f.asJSON, "json", false, "print the page as JSON")
	fs.BoolVar(&f.cost, "cost", false, "show the cost")
	fs.BoolVar(&f.list, "list", false, "show the cost at the list price")
	if u.scopeFlags {
		fs.StringVar(&f.item, "item", "", "the item")
		fs.StringVar(&f.epic, "epic", "", "the epic")
		fs.StringVar(&f.project, "project", "", "the project")
	}
	if u.treeFlag {
		fs.BoolVar(&f.tree, "tree", false, "add the sub-items")
	}
	for {
		if err := fs.Parse(args); err != nil {
			return f, err
		}
		if fs.NArg() == 0 {
			return f, nil
		}
		f.words, args = append(f.words, fs.Arg(0)), fs.Args()[1:]
	}
}

// scope gives the filter of --item, --epic and --project.
func (f usageFlags) scope() (usageScope, error) {
	s := usageScope{project: f.project}
	n := 0
	for _, v := range []string{f.item, f.epic, f.project} {
		if v != "" {
			n++
		}
	}
	if n > 1 {
		return s, errors.New("Give only one of --item, --epic and --project.")
	}
	var err error
	if s.item, err = usageKey(f.item); err != nil {
		return s, err
	}
	s.epic, err = usageEpicKey(f.epic)
	return s, err
}

// dims gives the groups of --by. defBy is the group with no --by.
func (u usageCmd) dims(by, defBy string) ([]string, error) {
	if by == "" {
		return []string{defBy}, nil
	}
	var dims []string
	for _, w := range strings.Split(by, ",") {
		dims = append(dims, strings.TrimSpace(w))
	}
	if len(dims) > 2 {
		return nil, errors.New("Give at most two groups in --by.")
	}
	for _, w := range dims {
		if !slices.Contains(u.by, w) {
			return nil, fmt.Errorf("The group %q is not allowed here. Use: %s.", w, strings.Join(u.by, ", "))
		}
	}
	return dims, nil
}

// usageQuery makes the query of /v1/usage. An error is a bad --since or --until.
func (c *CLI) usageQuery(dims []string, scope usageScope, f usageFlags) (url.Values, error) {
	q := url.Values{"by": {strings.Join(dims, ",")}}
	for k, v := range map[string]string{"agent": scope.agent, "account": scope.account, "item": scope.item, "epic": scope.epic, "project": scope.project} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if scope.tree {
		q.Set("tree", "1")
	}
	if f.since != "" {
		s, err := c.usageSince(f.since)
		if err != nil {
			return nil, err
		}
		q.Set("since", s)
	}
	if f.until != "" {
		if err := checkUsageTime(f.until); err != nil {
			return nil, err
		}
		q.Set("until", f.until)
	}
	if tz := c.usageZone(); tz != "" {
		q.Set("tz", tz)
	}
	switch {
	case f.list:
		q.Set("cost", "list")
	case f.cost:
		q.Set("cost", "1")
	}
	return q, nil
}

// usageArgError is a wrong word or count of the arguments. The command adds its usage text.
type usageArgError string

func (e usageArgError) Error() string { return string(e) }

var epicKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[A-Z0-9]+$`)

// usageEpicKey reads the key of an epic: a tracker key or an EPIC- key. An empty value is no filter.
func usageEpicKey(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	k := strings.ToUpper(strings.TrimSpace(v))
	if !epicKeyPattern.MatchString(k) {
		return "", usageArgError(fmt.Sprintf("Give the key of the epic, for example OVERSIRE-844 or EPIC-AB12, not %q.", v))
	}
	return k, nil
}

// usageKey reads a key flag. An empty value is no filter.
func usageKey(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	k, err := session.NormalKey(v)
	if err != nil {
		return "", usageArgError(err.Error())
	}
	return k, nil
}

// usageErr maps a failed call: exit 3 without a daemon, exit 2 for a refused query, a hint for an old daemon.
func usageErr(err error) error {
	if _, ok := errors.AsType[*ExitError](err); ok {
		return err
	}
	if errors.Is(err, session.ErrNoDaemon) {
		return &ExitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch {
		case de.Status == http.StatusNotFound && de.Plain:
			return errors.New("The daemon does not keep usage. Update it: oversire update")
		case de.Status == http.StatusBadRequest:
			return &ExitError{2, err}
		}
	}
	return err
}

// tokens writes n as 842, 17.9K, 2.1M or 1.2B.
func tokens(n int64) string {
	f, unit := float64(n), ""
	switch {
	case n >= 1e9:
		f, unit = f/1e9, "B"
	case n >= 1e6:
		f, unit = f/1e6, "M"
	case n >= 1e3:
		f, unit = f/1e3, "K"
	default:
		return strconv.FormatInt(n, 10)
	}
	s := strconv.FormatFloat(f, 'f', 1, 64)
	if f >= 100 {
		s = strconv.FormatFloat(f, 'f', 0, 64)
	}
	return strings.TrimSuffix(s, ".0") + unit
}

var usageColumnNames = map[string]string{ //nolint:gochecknoglobals // a constant table
	"agent": "AGENT", "account": "ACCOUNT", "item": "ITEM", "epic": "EPIC", "project": "PROJECT", "model": "MODEL",
	"phase": "PHASE", "day": "DAY", "harness": "HARNESS", "machine": "MACHINE", "scope": "SCOPE"}

// usageLabel gives the shown value of a key.
func usageLabel(dim, v string) string {
	switch {
	case v != "":
		return v
	case dim == "agent":
		return "(no agent)"
	case dim == "account":
		return "unknown"
	case dim == "project":
		return "Other"
	case dim == "item":
		return "(no item)"
	case dim == "epic":
		return "(no epic)"
	}
	return "-"
}

func printUsage(w io.Writer, p usage.TokenUsagePage, withCost bool) {
	if len(p.Groups) == 0 && p.Total.Messages == 0 {
		fmt.Fprintln(w, "No token usage in this range.")
		return
	}
	withCost = withCost && p.Total.Cost != nil
	var heads []string
	for _, d := range p.By {
		if d == "session" {
			heads = append(heads, "SESSION", "SUBAGENT", "PHASE")
		} else {
			heads = append(heads, usageColumnNames[d])
		}
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	row := func(keys []string, t usage.TokenCounts, cost *usage.UsageCost, msgs int64) {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s", strings.Join(keys, "\t"), tokens(t.Input), tokens(t.CacheWrite5m+t.CacheWrite1h),
			tokens(t.CacheRead), tokens(t.Output), tokens(t.Total()))
		if withCost {
			list, est := "-", "-"
			if cost != nil {
				list, est = costCells(*cost)
			}
			fmt.Fprintf(tw, "\t%s\t%s", list, est)
		}
		fmt.Fprintf(tw, "\t%d\n", msgs)
	}
	costHeads := ""
	if withCost {
		costHeads = "\tLIST\tEST. COST"
	}
	fmt.Fprintf(tw, "%s\tINPUT\tCACHE WRITE\tCACHE READ\tOUTPUT\tTOTAL%s\tMSGS\n", strings.Join(heads, "\t"), costHeads)
	for _, g := range p.Groups {
		var keys []string
		for _, d := range p.By {
			if d == "session" {
				sub := "main"
				if g.Key["subagent"] != "" {
					sub = cmpFirst(g.SubagentType, shortText(g.Key["subagent"], 8))
				}
				keys = append(keys, shortText(g.Key["session"], 8), sub, usageLabel("phase", string(g.Phase)))
			} else {
				keys = append(keys, usageLabel(d, g.Key[d]))
			}
		}
		row(keys, g.Tokens, g.Cost, g.Messages)
	}
	if len(p.By) > 0 {
		keys := make([]string, len(heads))
		keys[0] = "Total"
		row(keys, p.Total.Tokens, p.Total.Cost, p.Total.Messages)
	}
	tw.Flush()
	if p.More {
		fmt.Fprintf(w, "More groups exist. Use --since or a filter to narrow the range.\n")
	}
}

func cmpFirst(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func shortText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
