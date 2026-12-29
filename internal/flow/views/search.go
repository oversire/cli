package views

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// Search finds words in the loaded work, then in the trackers and the code hosts.
type Search struct {
	b        *twork.Board
	docs     loadedDocs
	repos    repoAdapters
	sessions *session.Book
	wait     time.Duration
}

// NewSearch makes the search. wait is the longest wait for one service; 0 is 8 s.
func NewSearch(b *twork.Board, d loadedDocs, repos repoAdapters, sessions *session.Book, wait time.Duration) *Search {
	return &Search{b: b, docs: d, repos: repos, sessions: sessions, wait: cmp.Or(wait, 8*time.Second)}
}

// Actions gives the entries of the table.
func (s *Search) Actions() []app.Action {
	return []app.Action{{ID: "search.all", Title: "Search", Kind: app.ActionRead, Command: "item search", Run: s.all,
		Help: "Searches items, pull requests, CI runs and agent sessions for the words of the query, in any order. The results come grouped by source.",
		Args: []app.ActionArg{{Name: "query", Type: app.ArgString, Help: "The text.", Required: true},
			{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE."},
			{Name: "limit", Type: app.ArgInt, Help: "Results for each source, at most 25. Default 10."},
			{Name: "loaded", Type: app.ArgBool, Help: "Only the data of this daemon: no call to a tracker or a code host on the network."}}}}
}

type row = map[string]any

// remote is one remote search: all projects of a tracker account, or one owner of a code host.
type remote struct {
	group, name string
	fetch       func(context.Context) ([]row, error)
}

func (s *Search) all(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Query   string `json:"query"`
		Project string `json:"project"`
		Limit   *int   `json:"limit"`
		Loaded  bool   `json:"loaded"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return app.Answer{}, app.NotAllowed("The query is empty.")
	}
	projects, err := s.b.Projects()
	if in.Project != "" {
		var p twork.Snap
		p, err = s.b.Project(in.Project)
		projects = []twork.Snap{p}
	}
	if err != nil {
		return app.Answer{}, err
	}

	h := &hits{query: query, words: strings.Fields(fold(query)), limit: min(25, twork.LimitOf(in.Limit, 10)),
		projects: map[string]twork.Snap{}, groups: map[string][]row{"items": {}, "prs": {}, "runs": {}, "sessions": {}}}
	// The loaded hits come first.
	accounts, refs := h.items(projects)
	for _, p := range projects {
		s.intakeHits(ctx, h, p)
	}
	owners, hosts := s.repoHits(h)
	s.sessionHits(h)
	if in.Loaded {
		// The built-in tracker is the store of this daemon.
		accounts = slices.DeleteFunc(accounts, func(a vendors.AccountID) bool { return a.Provider != vendors.BuiltinID })
		owners = nil
	}

	sources := append(s.itemSources(ctx, h, accounts, refs), changeSources(h, owners, hosts)...)
	found, slow := s.gather(ctx, sources)
	h.join(sources, found)
	return h.answer(s.wait, slow), nil
}

// hits are the rows of a search for query, at most limit in each group.
type hits struct {
	query    string
	words    []string // of the query, folded
	limit    int
	projects map[string]twork.Snap // by identifier in upper case
	loaded   []row                 // the loaded items: join orders them with the found ones
	groups   map[string][]row
}

// fold gives a text with no case and no accents.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(strings.ToLower(s)))
}

// match tells that the texts have each word of the query, in any order.
func (h *hits) match(texts ...string) bool {
	all := fold(strings.Join(texts, " "))
	return !slices.ContainsFunc(h.words, func(w string) bool { return !strings.Contains(all, w) })
}

func (h *hits) add(group string, r row) {
	if len(h.groups[group]) < h.limit {
		h.groups[group] = append(h.groups[group], r)
	}
}

// item gives the row of an item of a tracker. "done" is only for the order: join removes it.
func (h *hits) item(i source.Item) row {
	r := row{"key": i.Key, "title": i.Title}
	prefix, _, _ := strings.Cut(i.Key, "-")
	if p, ok := h.projects[strings.ToUpper(prefix)]; ok {
		r["project"] = p.Summary.Identifier
		if o, ok := p.Option(i.StatusOptionID); ok {
			r["status"], r["done"] = o.Name, p.Closed(o.ID)
		}
	}
	if i.Intake != "" {
		r["status"], r["intake"] = "Intake", i.Intake
	}
	return r
}

// items adds the loaded items. It gives the tracker accounts of the projects, and the projects of each account.
func (h *hits) items(projects []twork.Snap) ([]vendors.AccountID, map[vendors.AccountID][]session.ProjectRef) {
	accounts, refs := []vendors.AccountID{}, map[vendors.AccountID][]session.ProjectRef{}
	for _, p := range projects {
		ref := p.Summary.Ref
		if refs[ref.Account] == nil {
			accounts = append(accounts, ref.Account)
		}
		refs[ref.Account] = append(refs[ref.Account], ref)
		h.projects[strings.ToUpper(p.Summary.Identifier)] = p
		for _, i := range p.Items {
			if h.match(i.Key, i.Title) {
				h.loaded = append(h.loaded, h.item(i))
			}
		}
	}
	return accounts, refs
}

func (s *Search) intakeHits(ctx context.Context, h *hits, p twork.Snap) {
	for _, i := range s.b.PendingIntake(ctx, p) {
		if h.match(i.Key, i.Item.Name) {
			h.loaded = append(h.loaded, row{"key": i.Key, "title": i.Item.Name, "status": "Intake",
				"project": p.Summary.Identifier, "intake": i.Item.ID})
		}
	}
}

// repoHits adds the loaded pull requests and runs. It gives the owners of the repos, and one code host for each owner.
func (s *Search) repoHits(h *hits) ([]string, map[string]code.CodeHost) {
	owners, hosts := []string{}, map[string]code.CodeHost{}
	for _, repo := range s.docs.TrackedRepos(s.b.Options().Settings.Now()) {
		owner, _, _ := strings.Cut(repo, "/")
		if host, ok := s.repos.Host(repo); ok && hosts[strings.ToLower(owner)] == nil {
			owners, hosts[strings.ToLower(owner)] = append(owners, owner), host
		}
		prs, _ := s.docs.Changes(repo)
		for _, p := range prs {
			if h.match(p.Title, p.HeadRefName, "#"+strconv.Itoa(p.Number)) {
				h.add("prs", row{"repo": repo, "number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
			}
		}
		runs, _ := s.docs.Runs(repo)
		for _, r := range runs {
			if h.match(r.DisplayTitle, r.HeadBranch, r.WorkflowName, r.Name) {
				h.add("runs", row{"repo": repo, "id": r.ID, "title": r.DisplayTitle, "branch": r.HeadBranch, "status": cmp.Or(r.Conclusion, r.Status)})
			}
		}
	}
	return owners, hosts
}

func (s *Search) sessionHits(h *hits) {
	open := s.sessions.All()
	slices.SortStableFunc(open, func(x, y session.DaemonSession) int { return strings.Compare(x.Key, y.Key) })
	for _, a := range open {
		if a.Key != "" && h.match(a.Key, a.Prompt, a.LastMessage, a.Repo) {
			h.add("sessions", row{"key": a.Key, "agent": a.Harness, "phase": a.State, "repo": a.Repo})
		}
	}
}

// itemSources gives one remote search for each tracker account that can search.
func (s *Search) itemSources(ctx context.Context, h *hits, accounts []vendors.AccountID, refs map[vendors.AccountID][]session.ProjectRef) []remote {
	var sources []remote
	for _, account := range accounts {
		name := account.Provider + "/" + account.ID
		t, err := s.b.Tracker(ctx, account)
		if err != nil {
			sources = append(sources, remote{"items", name, func(context.Context) ([]row, error) { return nil, err }})
			continue
		}
		if searcher, ok := t.(source.ItemSearcher); ok {
			sources = append(sources, remote{"items", name, func(ctx context.Context) ([]row, error) {
				items, err := searcher.SearchItems(ctx, h.query, refs[account], h.limit)
				var out []row
				for _, i := range items {
					out = append(out, h.item(i))
				}
				return out, err
			}})
		}
	}
	return sources
}

// changeSources gives one remote search for each owner whose code host can search.
func changeSources(h *hits, owners []string, hosts map[string]code.CodeHost) []remote {
	var sources []remote
	for _, owner := range owners {
		host := hosts[strings.ToLower(owner)]
		if searcher, ok := host.(code.ChangeSearcher); ok {
			sources = append(sources, remote{"prs", host.Account().Provider + "/" + owner, func(ctx context.Context) ([]row, error) {
				prs, err := searcher.SearchChanges(ctx, h.query, h.limit)
				var out []row
				for _, p := range prs {
					out = append(out, row{"number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
				}
				return out, err
			}})
		}
	}
	return sources
}

// join adds the remote rows that are not loaded: a pull request joins by its URL. The items get their order.
func (h *hits) join(sources []remote, found [][]row) {
	// The store of this daemon ranks its hits. They come before the loaded items.
	var first, last []row
	for n, src := range sources {
		switch {
		case src.group == "prs":
			for _, r := range found[n] {
				if !slices.ContainsFunc(h.groups["prs"], func(have row) bool { return have["url"] == r["url"] }) {
					h.add("prs", r)
				}
			}
		case strings.HasPrefix(src.name, vendors.BuiltinID+"/"):
			first = append(first, found[n]...)
		default:
			last = append(last, found[n]...)
		}
	}
	h.order(slices.Concat(first, h.loaded, last))
}

// order keeps one row for each key, then sorts, then cuts to the limit: the exact key, an equal number, a key that
// starts with the query, a title with the full query, a title with each word, the rest. In each step an open item
// comes before a done one.
func (h *hits) order(all []row) {
	key, number, query := tracker.KeyOf(h.query), tracker.NumberOf(h.query), fold(h.query)
	step := func(r row) int {
		k, _ := r["key"].(string)
		title, _ := r["title"].(string)
		switch {
		case key != "" && strings.EqualFold(k, key):
			return 0
		case number > 0 && strings.HasSuffix(k, "-"+strconv.Itoa(number)):
			return 1
		case strings.HasPrefix(fold(k), query):
			return 2
		case strings.Contains(fold(title), query):
			return 3
		case h.match(k, title):
			return 4
		}
		return 5
	}
	rank := func(r row) int {
		if r["done"] == true {
			return 2*step(r) + 1
		}
		return 2 * step(r)
	}
	seen := map[any]bool{}
	all = slices.DeleteFunc(all, func(r row) bool {
		id := r["key"]
		if id == "" { // an intake item with an unknown number
			id = r["intake"]
		}
		had := seen[id]
		seen[id] = true
		return had
	})
	slices.SortStableFunc(all, func(a, b row) int { return cmp.Compare(rank(a), rank(b)) })
	for _, r := range all[:min(len(all), h.limit)] {
		delete(r, "done")
		h.add("items", r)
	}
}

// answer counts the rows and names the sources that are slow or failed.
func (h *hits) answer(wait time.Duration, slow []row) app.Answer {
	n, data := 0, map[string]any{}
	for name, list := range h.groups {
		n, data[name] = n+len(list), list
	}
	summary := fmt.Sprintf("%d results for %q.", n, h.query)
	if n == 1 {
		summary = fmt.Sprintf("1 result for %q.", h.query)
	}
	if len(slow) > 0 {
		data["slow"] = slow
		named := func(reason string) string {
			var out []string
			for _, r := range slow {
				if r["reason"] == reason {
					out = append(out, fmt.Sprintf("%s (%s)", r["source"], r["group"]))
				}
			}
			return strings.Join(out, ", ")
		}
		if list := named("timeout"); list != "" {
			summary += fmt.Sprintf(" No answer in %d s from: %s.", int(wait.Seconds()), list)
		}
		if list := named("error"); list != "" {
			summary += fmt.Sprintf(" Failed: %s.", list)
		}
	}
	return app.Answer{Summary: summary, Data: data}
}

// gather runs the sources at the same time. The rows come in source order. A source that fails or is not done
// in time gives no rows and is named in slow.
func (s *Search) gather(ctx context.Context, sources []remote) ([][]row, []row) {
	ctx, cancel := context.WithTimeout(vendors.WithUser(ctx), s.wait)
	defer cancel()
	type result struct {
		rows []row
		err  error
	}
	done := make([]chan result, len(sources))
	for n, src := range sources {
		done[n] = make(chan result, 1)
		go func() {
			rows, err := src.fetch(ctx)
			done[n] <- result{rows, err}
		}()
	}
	rows, slow := make([][]row, len(sources)), []row{}
	for n, src := range sources {
		var r result
		select {
		case r = <-done[n]:
		case <-ctx.Done():
			select {
			case r = <-done[n]:
			default:
				r.err = ctx.Err()
			}
		}
		if r.err == nil {
			rows[n] = r.rows
			continue
		}
		reason := "error"
		if errors.Is(r.err, context.DeadlineExceeded) {
			reason = "timeout"
		}
		slow = append(slow, row{"group": src.group, "source": src.name, "reason": reason})
	}
	return rows, slow
}
