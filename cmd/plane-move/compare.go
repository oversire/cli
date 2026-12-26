package main

// compare reads the pulls and the store with code of its own. It shares no reader with load, so that a fault of load
// does not hide behind the same fault here.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/wire"
)

// compareKinds are the lines of the report, in their order.
var compareKinds = []string{"items", "open items", "numbers", "titles", "bodies", "hard breaks", "list depth", "states", "priorities", "labels on items",
	"assignees", "dates", "parents", "archived items", "comments", "comment authors", "comment times", "files",
	"bytes and hashes of files", "pictures in texts", "links", "relations blocks", "relations duplicate",
	"relations relatesTo", "cross-project relations inside the store", "relations to a linked item", "epics", "epic goals",
	"epic dates", "epic members", "intake pending", "intake declined", "intake snoozed", "intake duplicate",
	"old activities", "origins", "next number", "areas", "favorites", "read marks", "north stars", "suggestions",
	"other references"}

// notMoved are the relation kinds of Plane that the store does not have. Each gets a line of its own.
var notMoved = []string{"start_before", "finish_before", "implements"}

var (
	tagRE        = regexp.MustCompile(`<[^>]*>`)
	mentionRE    = regexp.MustCompile(`<mention-component\b([^>]*)>(?:\s*</mention-component>)?`)
	attributeRE  = regexp.MustCompile(`([a-zA-Z_-]+)="([^"]*)"`)
	blockRE      = regexp.MustCompile(`(?s)<p[^>]*>(?:[^<]|<[^/p][^>]*>|</[^p][^>]*>)*?(?:OverSire|Cat Eye) block ▾.*?(?:OverSire|Cat Eye) block ▴.*?</p>`)
	htmlSourceRE = regexp.MustCompile(`<(?:img|image-component)\b[^>]*?\ssrc="(?:[^"]*/api/assets/[^"]*/)?` + uuidPattern + `/?"`)
	mdSourceRE   = regexp.MustCompile(`!\[[^\]]*\]\(` + uuidPattern + `\)`)
	mdOnlyRE     = regexp.MustCompile("!\\[\\]\\([^)\\s]*\\)|(?m:^[\\s>]*(?:[0-9]+\\.|-)\\s+(?:\\[[ xX]\\])?)")
	mdTargetRE   = regexp.MustCompile(`\]\([^)]*\)`)
	// Marks of Markdown that a text of Plane can also have as plain words: a code fence and the number of a list.
	mdMarkRE = regexp.MustCompile("```[\\w+#-]*|\\b[0-9]+\\.(?:[^\\p{L}\\p{N}]|$)")
	// A code block of HTML, or an inline code.
	htmlCodeRE = regexp.MustCompile(`(?s)<pre\b.*?</pre>|<code\b[^>]*>.*?</code>`)
	urlRE      = regexp.MustCompile("https?://[^\\s)\\]<>\"'`]+")
	wordRE     = regexp.MustCompile(`[\p{L}\p{N}]+`)
	itemKeyRE  = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9]*-[0-9]+\b`)

	tokenRE      = regexp.MustCompile(`<(/?)([a-z][a-z0-9-]*)[^>]*>|[^<]+`)
	blockNameRE  = regexp.MustCompile(`^(?:p|div|li|ul|ol|blockquote|h[1-6]|br)$`)
	markerRE     = regexp.MustCompile(`^(?:> ?)*( *)([-*+]|[0-9]{1,9}[.)])(?: +|$)`)
	openFenceRE  = regexp.MustCompile("^([> \t]*(?:(?:[-*+]|[0-9]+[.)]) +)?)```[^`]*$")
	closeFenceRE = regexp.MustCompile("^[> \t]*```+[ \t]*$")
	// A fence of words in a text of Plane: three backticks and no other one. It opens a fence only at the start of a line.
	wordFenceRE = regexp.MustCompile("^[\\s\\p{Z}]*```[^`]*$")
)

const uuidPattern = `([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`

// Compare gives each difference between the pulls of projects and the store of a home.
type Compare struct {
	Projects  []string
	Dir, Home string
	// Show runs an oversire command against the daemon of the home.
	Show func(ctx context.Context, args ...string) ([]byte, error)
}

// Comparison is the report of a compare.
type Comparison struct {
	Lines []ComparedKind `json:"lines"`
	Notes []string       `json:"notes"`
}

// ComparedKind is one kind of data of one project: the count on each side, and the differences.
type ComparedKind struct {
	Project     string   `json:"project"`
	Kind        string   `json:"kind"`
	Plane       int      `json:"plane"`
	Store       int      `json:"store"`
	Differences []string `json:"differences,omitempty"`
}

func (c Comparison) Differences() (n int) {
	for _, l := range c.Lines {
		n += len(l.Differences)
	}
	return n
}

func (c Comparison) print(out io.Writer) error {
	var b strings.Builder
	project := ""
	for _, l := range c.Lines {
		if l.Project != project {
			project = l.Project
			fmt.Fprintf(&b, "%s%*s%8s%8s\n", project, 44-len(project), "", "Plane", "store")
		}
		fmt.Fprintf(&b, "  %-42s%8d%8d", l.Kind, l.Plane, l.Store)
		if n := len(l.Differences); n > 0 {
			fmt.Fprintf(&b, "  %d differences", n)
		}
		b.WriteString("\n")
		for _, d := range l.Differences {
			fmt.Fprintf(&b, "    %s\n", d)
		}
	}
	for _, note := range c.Notes {
		fmt.Fprintf(&b, "%s\n", note)
	}
	fmt.Fprintf(&b, "%d differences\n", c.Differences())
	_, err := io.WriteString(out, b.String())
	return err
}

// lost adds the lines of the relations that do not move. They are no difference: the report tells them.
func (c *Comparison) lost(project string, plane facts) {
	kinds := slices.Clone(notMoved)
	for kind := range plane {
		name, ok := strings.CutPrefix(kind, "relations ")
		if ok && !slices.Contains(compareKinds, kind) && !slices.Contains(kinds, name) {
			kinds = append(kinds, name)
		}
	}
	slices.Sort(kinds[len(notMoved):])
	for _, name := range kinds {
		n := len(plane["relations "+name])
		c.Lines = append(c.Lines, ComparedKind{Project: project, Kind: "relations " + name + " (do not move)", Plane: n})
		if n > 0 {
			c.Notes = append(c.Notes, fmt.Sprintf("%s: %d relations of the kind %s do not move", project, n, name))
		}
	}
}

// facts are the data of one side of one project: by kind, the value of each entity.
type facts map[string]map[string]string

func (f facts) set(kind, entity, value string) {
	if f[kind] == nil {
		f[kind] = map[string]string{}
	}
	f[kind][entity] = value
}

// htmlForm adds the forms of a text of Plane that its words do not tell: the breaks that show, and the number of list
// items at each depth. A fence of words is code: what it holds is no list and no break, and it starts a block.
func (f facts) htmlForm(entity, source string) {
	source = strings.ReplaceAll(blockRE.ReplaceAllString(source, ""), "<code></code>", "``")
	breaks, items := 0, []int{}
	depth, verbatim := 0, 0
	fence := -1     // the list depth of an open fence of words
	broken := false // a break that shows when a text comes after it
	shut := false   // the last text closed a fence
	start := true   // no text stands on the line yet
	for _, t := range tokenRE.FindAllStringSubmatch(source, -1) {
		closing, name := t[1] == "/", t[2]
		switch name {
		case "":
			shut = false
			if verbatim == 0 && start && wordFenceRE.MatchString(t[0]) {
				if fence < 0 {
					fence, broken = depth, false
				} else {
					fence, shut = -1, true
				}
			}
		case "table", "pre", "code":
			if closing {
				verbatim--
			} else {
				verbatim++
			}
		case "ul", "ol":
			if closing {
				depth--
			} else {
				depth++
			}
		case "li":
			if closing && depth <= fence {
				fence = -1
			} else if !closing && fence < 0 {
				items = countAt(items, max(depth, 1))
			}
		}
		switch {
		case name == "br":
			broken, shut = verbatim == 0 && fence < 0 && !shut, false
		case blockNameRE.MatchString(name):
			broken = false
		case broken && (name == "img" || name == "image-component" || name == "" && strings.TrimSpace(t[0]) != ""):
			breaks++
			broken = false
		}
		start = name == "br" || blockNameRE.MatchString(name) || start && name == "" && strings.TrimSpace(t[0]) == ""
	}
	f.form(entity, breaks, items)
}

// markdownForm is htmlForm of the Markdown of the store.
func (f facts) markdownForm(entity, source string) {
	breaks, items := 0, []int{}
	fence := -1       // the column of an open fence
	var columns []int // of the text of the open list items
	for _, line := range strings.Split(source, "\n") {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if line != "" && indent < fence {
			fence = -1
		}
		mark := markerRE.FindStringSubmatch(line)
		opens := openFenceRE.FindStringSubmatch(line)
		if fence >= 0 {
			if closeFenceRE.MatchString(line) {
				fence = -1
			}
			continue
		}
		if strings.HasSuffix(line, "  ") {
			breaks++
		}
		if mark != nil {
			for len(columns) > 0 && len(mark[1]) < columns[len(columns)-1] {
				columns = columns[:len(columns)-1]
			}
			columns = append(columns, len(mark[1])+len(mark[2])+1)
			items = countAt(items, len(columns))
		} else if line != "" && indent == 0 {
			columns = nil
		}
		if opens != nil {
			fence = len(opens[1])
		}
	}
	f.form(entity, breaks, items)
}

func (f facts) form(entity string, breaks int, items []int) {
	if breaks > 0 {
		f.set("hard breaks", entity, strconv.Itoa(breaks))
	}
	if len(items) > 0 {
		f.set("list depth", entity, fmt.Sprint(items))
	}
}

// countAt adds one item at a depth, from 1.
func countAt(items []int, depth int) []int {
	for len(items) < depth {
		items = append(items, 0)
	}
	items[depth-1]++
	return items
}

// anyOf are the kinds where Plane can permit more than one value, with "|" between them.
var anyOf = []string{"epic members"}

// diff gives the lines of one project.
func diff(project string, plane, store facts) []ComparedKind {
	var out []ComparedKind
	for _, kind := range compareKinds {
		a, b := plane[kind], store[kind]
		line := ComparedKind{Project: project, Kind: kind, Plane: len(a), Store: len(b)}
		entities := slices.Sorted(maps.Keys(a))
		for e := range b {
			if _, ok := a[e]; !ok {
				entities = append(entities, e)
			}
		}
		slices.Sort(entities)
		for _, e := range entities {
			want, inPlane := a[e]
			got, inStore := b[e]
			switch {
			case !inStore:
				line.Differences = append(line.Differences, e+": only at Plane "+short80(want))
			case !inPlane:
				line.Differences = append(line.Differences, e+": only in the store "+short80(got))
			case want != got && (!slices.Contains(anyOf, kind) || !slices.Contains(strings.Split(want, "|"), got)):
				line.Differences = append(line.Differences, fmt.Sprintf("%s: Plane %s, store %s", e, short80(want), short80(got)))
			}
		}
		out = append(out, line)
	}
	return out
}

func short80(s string) string {
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "…"
	}
	return strconv.Quote(s)
}

// Run reads the home. It writes nothing.
func (c *Compare) Run(ctx context.Context) (Comparison, error) {
	out := Comparison{Notes: []string{}}
	home, err := openHome(c.Home)
	if err != nil {
		return out, err
	}
	var pulls, all []*planePull
	others := map[string]string{} // the key of each item of each pull, by id
	found, err := filepath.Glob(filepath.Join(c.Dir, "*", marked))
	if err != nil {
		return out, err
	}
	wanted := map[string]bool{}
	for _, name := range c.Projects {
		wanted[strings.ToUpper(name)] = true
	}
	for _, path := range found {
		p, err := readPlane(filepath.Dir(path))
		if err != nil {
			return out, err
		}
		for id, item := range p.items {
			others[id] = p.itemKey(item)
		}
		all = append(all, p)
		if wanted[p.key] {
			pulls = append(pulls, p)
			delete(wanted, p.key)
		}
	}
	if len(wanted) > 0 || len(pulls) == 0 {
		return out, fmt.Errorf("no pull of %s in %s", strings.Join(slices.Sorted(maps.Keys(wanted)), ", "), c.Dir)
	}
	slices.SortFunc(pulls, func(a, b *planePull) int { return cmp.Compare(a.key, b.key) })

	store, err := readStore(ctx, home)
	if err != nil {
		return out, err
	}
	// An item of a project that moved before is in the store.
	inside := map[string]bool{}
	for _, o := range store.tables["origins"] {
		if o["kind"] == "item" {
			inside[o["old_id"]] = true
		}
	}
	// The store has the relations that each of its projects gives, also one to a project of this compare.
	var relations [][3]string
	before := store.by("origins", "old_id", "kind")
	for _, p := range all {
		if !slices.Contains(pulls, p) && before[p.id] != "project" {
			continue
		}
		for id := range p.items {
			inside[id] = true
		}
		more, err := p.relationRows(others)
		if err != nil {
			return out, fmt.Errorf("%s: %w", p.key, err)
		}
		relations = append(relations, more...)
	}
	gone, err := noTargets(all, relations, others, inside)
	if err != nil {
		return out, err
	}
	for _, p := range pulls {
		plane, err := p.facts(others)
		if err != nil {
			return out, fmt.Errorf("%s: %w", p.key, err)
		}
		for _, r := range relations {
			if p.items[r[0]] != nil || p.items[r[2]] != nil {
				p.relation(plane, r, others, inside, gone)
			}
		}
		plane.set("next number", p.key, strconv.Itoa(max(p.highest, store.used[p.key])+1))
		have := store.facts(p)
		store.references(p, plane, have)
		out.Lines = append(out.Lines, diff(p.key, plane, have)...)
		out.lost(p.key, plane)
		out.Notes = append(out.Notes, fmt.Sprintf("%s: %d declined and duplicate items compared in the store only", p.key,
			len(plane["intake declined"])+len(plane["intake duplicate"])))
	}

	moved := movedItems{workspace: pulls[0].workspace, web: home.web(), keys: map[string]string{}, ids: map[string]string{}}
	var ids []string
	for _, p := range pulls {
		ids = append(ids, p.id)
	}
	places, err := references{home: home}.plan(newRewriter(moved, ids), nil)
	if err != nil {
		return out, err
	}
	for _, place := range slices.Compact(slices.Sorted(slices.Values(append(places.places, places.left...)))) {
		for n := range out.Lines {
			if out.Lines[n].Kind == "other references" {
				out.Lines[n].Differences = append(out.Lines[n].Differences, place+": it names the old account")
				break
			}
		}
	}

	if err := home.stopped(ctx); err == nil {
		out.Notes = append(out.Notes, "The daemon of the home does not run, so there is no read through oversire.")
		return out, nil
	}
	for _, p := range pulls {
		if err := c.show(ctx, p, gone, &out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// show reads each item and epic through the daemon, as a user does. OverSire shows no declined and no duplicate item.
func (c *Compare) show(ctx context.Context, p *planePull, gone map[string]bool, out *Comparison) error {
	read := func(into any, args ...string) error {
		data, err := c.Show(ctx, args...)
		if err == nil {
			err = json.Unmarshal(data, into)
		}
		if err != nil {
			return fmt.Errorf("oversire %s: %w", strings.Join(args, " "), err)
		}
		return nil
	}
	ids := slices.SortedFunc(maps.Keys(p.items), func(a, b string) int {
		return cmp.Compare(number(p.items[a]["sequence_id"]), number(p.items[b]["sequence_id"]))
	})

	// The list has no archived item and no item that waits in the intake.
	listed := map[string]bool{}
	for offset := 0; ; {
		var page struct {
			Data struct {
				Items []struct {
					Key string `json:"key"`
				} `json:"items"`
				Total int `json:"total"`
			} `json:"data"`
		}
		err := read(&page, "item", "list", "--project", p.key, "--limit", "1000", "--offset", strconv.Itoa(offset), "--json")
		if err != nil {
			return err
		}
		for _, item := range page.Data.Items {
			listed[item.Key] = true
		}
		offset += len(page.Data.Items)
		if len(page.Data.Items) == 0 || offset >= page.Data.Total {
			break
		}
	}
	list := ComparedKind{Project: p.key, Kind: "oversire item list", Store: len(listed)}
	for _, id := range ids {
		if text(p.items[id]["archived_at"]) != "" || p.triage(id) != "" {
			continue
		}
		list.Plane++
		key := p.itemKey(p.items[id])
		if !listed[key] {
			list.Differences = append(list.Differences, key+": not in the list")
		}
		delete(listed, key)
	}
	for _, key := range slices.Sorted(maps.Keys(listed)) {
		list.Differences = append(list.Differences, key+": only in the list")
	}

	line := ComparedKind{Project: p.key, Kind: "oversire item show"}
	for _, id := range ids {
		if kind := p.triage(id); kind == "declined" || kind == "duplicate" {
			continue
		}
		line.Plane++
		item := p.items[id]
		key := p.itemKey(item)
		var view wire.ItemView
		err := read(&view, "item", "show", key, "--full", "--json")
		if err != nil && p.triage(id) != "" { // an item of the intake opens there
			var answer struct {
				Data wire.IntakeList `json:"data"`
			}
			err = read(&answer, "intake", "show", key, "--project", p.key, "--json")
			if err == nil && len(answer.Data.Items) == 1 && answer.Data.Items[0].Title == title(item) {
				line.Store++
				continue
			}
		}
		if err != nil {
			line.Differences = append(line.Differences, key+": does not open: "+err.Error())
			continue
		}
		if view.Key == key {
			line.Store++
		} else {
			line.Differences = append(line.Differences, key+": oversire gives "+short80(view.Key))
		}
		comments, err := p.rows("item/" + id + "/comments*.json")
		if err != nil {
			return err
		}
		comments = slices.DeleteFunc(comments, func(r map[string]any) bool { return text(r["deleted_at"]) != "" })
		for _, f := range []struct{ name, want, got string }{
			{"title", title(item), view.Title},
			{"state", p.stateName(item), view.Status},
			{"priority", noPriority(text(item["priority"])), noPriority(strings.ToLower(view.Priority))},
			{"comments", strconv.Itoa(len(comments)), strconv.Itoa(view.CommentCount)},
		} {
			if f.want != f.got {
				line.Differences = append(line.Differences, fmt.Sprintf("%s %s: Plane %s, oversire %s", key, f.name,
					short80(f.want), short80(f.got)))
			}
		}
		relations, err := p.relations(id)
		if err != nil {
			return err
		}
		relations = slices.DeleteFunc(relations, func(r [3]string) bool { return gone[r[0]] || gone[r[2]] })
		if len(relations) > 0 && len(view.Relations) == 0 {
			line.Differences = append(line.Differences, key+": oversire shows no relation")
		}
	}
	epics := ComparedKind{Project: p.key, Kind: "oversire epic show"}
	members := p.epicMembers()
	for _, m := range p.modules {
		if text(m["name"]) == "" {
			continue
		}
		var answer struct {
			Data wire.EpicView `json:"data"`
		}
		if err := read(&answer, "epic", "show", text(m["id"]), "--project", p.key, "--json"); err != nil {
			return err
		}
		view := answer.Data
		epics.Plane++
		if view.Title != "" {
			epics.Store++
		}
		least, most := 0, 0 // an item of more than one module moves to one of them
		for _, of := range members {
			if list := strings.Split(of, "|"); slices.Contains(list, text(m["id"])) {
				most++
				if len(list) == 1 {
					least++
				}
			}
		}
		if n := len(view.Members); view.Title != text(m["name"]) || n < least || n > most {
			epics.Differences = append(epics.Differences, fmt.Sprintf("%s: Plane %s with %d to %d items, oversire %s with %d",
				text(m["id"]), short80(text(m["name"])), least, most, short80(view.Title), n))
		}
	}
	out.Lines = append(out.Lines, list, line, epics)
	return nil
}

// planePull is what Plane answered about one project.
type planePull struct {
	dir, key, id, workspace string
	project                 map[string]any
	items                   map[string]map[string]any // the fields of all rows of the item
	states                  map[string]map[string]any
	highest                 int               // the highest number of all rows, also of a deleted item
	own                     map[string]string // the asset of each id that a second file row of an item can have
	backlog                 string            // the first backlog state
	complete                bool
	labels                  map[string]string
	members                 map[string]map[string]any
	modules                 []map[string]any
	intake                  map[string]map[string]any // by item id
}

// text is a string field, or the id of an object field.
func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case map[string]any:
		return text(v["id"])
	}
	return ""
}

func texts(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s := text(x); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func millis(v any) string {
	at, err := time.Parse(time.RFC3339Nano, text(v))
	if err != nil {
		return ""
	}
	return strconv.FormatInt(at.UnixMilli(), 10)
}

// rows gives the rows of the answers in the files of a pattern.
func (p *planePull) rows(pattern string) ([]map[string]any, error) {
	names, err := filepath.Glob(filepath.Join(p.dir, filepath.FromSlash(pattern)))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
	var out []map[string]any
	for _, name := range names {
		if strings.HasSuffix(name, ".none.json") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var answer any
		if err := json.Unmarshal(data, &answer); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		list, ok := answer.([]any)
		if object, isObject := answer.(map[string]any); isObject {
			results, hasResults := object["results"].([]any)
			page, hasPage := object["data"].([]any)
			list, ok = append(results, page...), hasResults || hasPage
			if !ok {
				list, ok = []any{object}, true // one row, not a list
			}
		}
		if !ok {
			return nil, fmt.Errorf("%s is no answer of Plane", name)
		}
		for _, x := range list {
			if row, ok := x.(map[string]any); ok {
				out = append(out, row)
			}
		}
	}
	return out, nil
}

func readPlane(dir string) (*planePull, error) {
	p := &planePull{dir: dir, items: map[string]map[string]any{}, states: map[string]map[string]any{}, own: map[string]string{},
		labels: map[string]string{}, members: map[string]map[string]any{}, intake: map[string]map[string]any{}}
	mark, err := p.rows(marked)
	if err != nil || len(mark) != 1 {
		return nil, errors.Join(err, fmt.Errorf("%s has no marker", dir))
	}
	p.id, p.workspace = text(mark[0]["projectId"]), text(mark[0]["workspace"])
	p.key, p.complete = text(mark[0]["project"]), mark[0]["complete"] == true
	all := map[string][]map[string]any{}
	for _, pattern := range []string{"projects/*.json", "states/*.json", "labels/*.json", "members/*.json",
		"modules/*.json", "archived-modules/*.json", "items/*.json", "archived/*/*.json", "intake-v1/*.json",
		"intake/*/*.json", "lookup/*.json", "epic-items/*.json"} {
		if all[pattern], err = p.rows(pattern); err != nil {
			return nil, err
		}
	}
	for _, r := range all["projects/*.json"] {
		if text(r["id"]) == p.id {
			p.project, p.key = r, text(r["identifier"])
		}
	}
	for _, r := range all["states/*.json"] {
		p.states[text(r["id"])] = r
		first, ok := p.states[p.backlog]
		if text(r["group"]) == "backlog" && (!ok || number(r["sequence"]) < number(first["sequence"])) {
			p.backlog = text(r["id"])
		}
	}
	for _, r := range all["labels/*.json"] {
		p.labels[text(r["id"])] = text(r["name"])
	}
	for _, r := range all["members/*.json"] {
		p.members[text(r["id"])] = r
	}
	for _, r := range all["modules/*.json"] {
		p.modules = append(p.modules, r)
	}
	for _, r := range all["archived-modules/*.json"] {
		r["archived"] = true
		p.modules = append(p.modules, r)
	}

	rows := slices.Concat(all["items/*.json"], all["archived/*/*.json"])
	for _, in := range slices.Concat(all["intake-v1/*.json"], all["intake/*/*.json"]) {
		detail, _ := in["issue_detail"].(map[string]any)
		id := cmp.Or(text(in["work_item_id"]), text(in["issue"]), text(detail["id"]))
		if id == "" {
			continue
		}
		if p.intake[id] == nil {
			p.intake[id] = in
		} else {
			for _, name := range []string{"status", "duplicate_to"} {
				if p.intake[id][name] == nil {
					p.intake[id][name] = in[name]
				}
			}
		}
		if detail != nil {
			detail["id"] = id
			rows = append(rows, detail)
		}
	}
	rows = slices.Concat(rows, all["lookup/*.json"], all["epic-items/*.json"])
	for _, r := range rows {
		id := text(r["id"])
		if id == "" {
			continue
		}
		item := p.items[id]
		if item == nil {
			item = map[string]any{}
			p.items[id] = item
		}
		for name, value := range r {
			switch name { // the names of v2
			case "state_id":
				name = "state"
			case "parent_id":
				name = "parent"
			case "assignee_ids":
				name = "assignees"
			case "label_ids":
				name = "labels"
			case "created_by_id":
				name = "created_by"
			}
			list, isList := value.([]any)
			if name == "module_ids" {
				have, _ := item[name].([]any)
				item[name] = append(have, list...)
				continue
			}
			have, _ := item[name].([]any)
			if value != nil && value != "" && (item[name] == nil || item[name] == "" || isList && len(have) == 0) {
				item[name] = value
			}
		}
	}
	for _, r := range rows {
		p.highest = max(p.highest, int(number(r["sequence_id"])))
	}
	maps.DeleteFunc(p.items, func(_ string, i map[string]any) bool {
		return number(i["sequence_id"]) == 0 || text(i["deleted_at"]) != ""
	})
	return p, nil
}

func number(v any) float64 {
	n, _ := v.(float64)
	return n
}

func (p *planePull) itemKey(item map[string]any) string {
	return p.key + "-" + strconv.Itoa(int(number(item["sequence_id"])))
}

func title(item map[string]any) string {
	return cmp.Or(strings.TrimSpace(text(item["name"])), "Untitled")
}

func noPriority(s string) string {
	if s == "none" {
		return ""
	}
	return s
}

var stateGroups = []string{"backlog", "unstarted", "started", "completed", "cancelled"}

// triage is the intake status of an item that waits in the intake or did not pass it.
func (p *planePull) triage(id string) string {
	status, known := p.intake[id]["status"].(float64)
	if !known {
		return ""
	}
	return map[float64]string{-2: "pending", -1: "declined", 0: "snoozed", 2: "duplicate"}[status]
}

// state is the state of an item in the store: the intake state of Plane becomes the first backlog state.
func (p *planePull) state(item map[string]any) map[string]any {
	if s, ok := p.states[text(item["state"])]; ok && slices.Contains(stateGroups, text(s["group"])) {
		return s
	}
	return p.states[p.backlog]
}

func (p *planePull) stateName(item map[string]any) string { return text(p.state(item)["name"]) }

// mention is the text of a mention tag.
func (p *planePull) mention(tag string) string {
	attrs := map[string]string{}
	for _, a := range attributeRE.FindAllStringSubmatch(tag, -1) {
		attrs[a[1]] = a[2]
	}
	m := p.members[attrs["entity_identifier"]]
	who := cmp.Or(text(m["display_name"]), strings.TrimSpace(text(m["first_name"])+" "+text(m["last_name"])))
	if entity := attrs["entity_name"]; who == "" && entity != "user_mention" {
		who = entity
	}
	return " @" + cmp.Or(who, "someone") + " "
}

// plain is the text of the HTML that the store has to have.
func (p *planePull) plain(source string) string {
	source = blockRE.ReplaceAllString(source, "")
	source = strings.ReplaceAll(source, "<code></code>", "``") // the editor of Plane splits a fence so
	source = mentionRE.ReplaceAllStringFunc(source, p.mention)
	// A backtick of an inline code is text, so the word after three of them is no language of a fence.
	source = htmlCodeRE.ReplaceAllStringFunc(source, func(code string) string {
		if strings.HasPrefix(code, "<pre") {
			return code
		}
		return strings.ReplaceAll(code, "`", " ")
	})
	return html.UnescapeString(tagRE.ReplaceAllString(source, " "))
}

func plainMarkdown(source string) string {
	lines := strings.Split(source, "\n")
	for i, line := range lines {
		lines[i] = plane.ReplaceCode(line, func(span, code string) string {
			if !strings.Contains(code, "`") {
				return span
			}
			return " " + strings.ReplaceAll(code, "`", " ") + " "
		})
	}
	return html.UnescapeString(mdOnlyRE.ReplaceAllString(strings.Join(lines, "\n"), " "))
}

// fingerprint tells the words of a text. Addresses and item keys do not count: load writes them in a new form. Link
// targets and marks do not count on both sides, because a text of Plane can have Markdown as plain words. The same
// rule holds for an entity: in the code of a store text it is a word, in other text it is not.
func fingerprint(plain string) string {
	plain = mdMarkRE.ReplaceAllString(mdTargetRE.ReplaceAllString(html.UnescapeString(plain), "]"), " ")
	words := wordRE.FindAllString(strings.ToLower(itemKeyRE.ReplaceAllString(urlRE.ReplaceAllString(plain, " "), " ")), -1)
	sum := sha256.Sum256([]byte(strings.Join(words, " ")))
	return fmt.Sprintf("%d words %x", len(words), sum[:4])
}

// relations gives the relations of an item, each as "from kind to" with ids.
func (p *planePull) relations(id string) ([][3]string, error) {
	rows, err := p.rows("item/" + id + "/relations.json")
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var out [][3]string
	for _, other := range texts(rows[0]["blocked_by"]) {
		out = append(out, [3]string{other, "blocks", id})
	}
	for _, other := range texts(rows[0]["blocking"]) {
		out = append(out, [3]string{id, "blocks", other})
	}
	for name, value := range rows[0] {
		for _, other := range texts(value) {
			switch name {
			case "blocked_by", "blocking":
			case "duplicate":
				out = append(out, [3]string{min(id, other), "duplicate", max(id, other)})
			case "relates_to":
				out = append(out, [3]string{min(id, other), "relatesTo", max(id, other)})
			case "start_after":
				out = append(out, [3]string{other, "start_before", id})
			case "finish_after":
				out = append(out, [3]string{other, "finish_before", id})
			case "implemented_by":
				out = append(out, [3]string{other, "implements", id})
			default:
				out = append(out, [3]string{id, name, other})
			}
		}
	}
	return slices.DeleteFunc(out, func(r [3]string) bool { return r[0] == r[2] }), nil
}

// relationRows gives the relations of all items. A parent of another project is a related item in the store. others
// has the items of all pulls.
func (p *planePull) relationRows(others map[string]string) ([][3]string, error) {
	var out [][3]string
	for id, item := range p.items {
		more, err := p.relations(id)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
		if parent := text(item["parent"]); parent != "" && p.items[parent] == nil && others[parent] != "" {
			out = append(out, [3]string{min(id, parent), "relatesTo", max(id, parent)})
		}
	}
	return out, nil
}

// epicMembers gives, by item id, the modules of the item, with "|" between them.
func (p *planePull) epicMembers() map[string]string {
	named := map[string]bool{}
	for _, m := range p.modules {
		if text(m["name"]) != "" {
			named[text(m["id"])] = true
		}
	}
	out := map[string]string{}
	for id, item := range p.items {
		of := slices.DeleteFunc(texts(item["module_ids"]), func(m string) bool { return !named[m] })
		if len(of) > 0 {
			slices.Sort(of)
			out[id] = strings.Join(slices.Compact(of), "|")
		}
	}
	return out
}

// facts gives what Plane has of the project, without the relations.
func (p *planePull) facts(others map[string]string) (facts, error) {
	f := facts{}
	f.set("origins", "project "+p.id, "")
	for id, item := range p.items {
		key := p.itemKey(item)
		state := p.state(item)
		f.set("items", key, "")
		f.set("origins", "item "+id, "")
		f.set("numbers", id, key)
		f.set("titles", key, title(item))
		f.set("bodies", key, fingerprint(p.plain(text(item["description_html"]))))
		f.htmlForm(key, text(item["description_html"]))
		f.set("states", key, text(state["name"]))
		if group := text(state["group"]); group != "completed" && group != "cancelled" && text(item["archived_at"]) == "" {
			f.set("open items", key, "")
		}
		f.set("priorities", key, noPriority(text(item["priority"])))
		for _, l := range texts(item["labels"]) {
			if n, ok := p.labels[l]; ok {
				f.set("labels on items", key+" "+n, "")
			}
		}
		for _, a := range texts(item["assignees"]) {
			f.set("assignees", key+" "+a, "")
		}
		f.set("dates", key, text(item["start_date"])+"|"+text(item["target_date"]))
		if text(item["start_date"])+text(item["target_date"]) == "" {
			delete(f["dates"], key)
		}
		if of := p.items[text(item["parent"])]; of != nil {
			f.set("parents", key, p.itemKey(of))
		}
		if text(item["archived_at"]) != "" {
			f.set("archived items", key, "")
		}
		if in, ok := p.intake[id]; ok {
			if kind := p.triage(id); kind != "" {
				target := ""
				if kind == "duplicate" {
					target = text(in["duplicate_to"])
				}
				f.set("intake "+kind, key, cmp.Or(others[target], target))
			}
			f.set("origins", "intake "+cmp.Or(text(in["id"]), id), "")
		}
		if err := p.details(f, id, key, item); err != nil {
			return nil, err
		}
	}
	for _, m := range p.modules {
		id := text(m["id"])
		if text(m["name"]) == "" {
			continue
		}
		f.set("epics", id, text(m["name"]))
		f.set("origins", "epic "+id, "")
		f.set("epic goals", id, text(m["description"]))
		f.set("epic dates", id, text(m["start_date"])+"|"+text(m["target_date"]))
	}
	for id, of := range p.epicMembers() {
		f.set("epic members", p.itemKey(p.items[id]), of)
	}
	return f, nil
}

// noTargets gives the ids of relation targets that load does not keep: no pull has them, and Plane deleted them or
// they have no key in a project that does not move. It adds to others each key that only the history tells.
func noTargets(all []*planePull, relations [][3]string, others map[string]string,
	inside map[string]bool) (map[string]bool, error) {
	complete := map[string]bool{}
	for _, p := range all {
		complete[p.key] = p.complete
	}
	each := !slices.ContainsFunc(moveProjects, func(key string) bool { return !complete[key] })
	gone := map[string]bool{}
	for _, r := range relations {
		for _, end := range [][2]string{{r[0], r[2]}, {r[2], r[0]}} {
			target, source := end[0], end[1]
			if others[target] != "" || inside[target] {
				continue
			}
			key := ""
			for _, p := range all {
				if p.items[source] == nil {
					continue
				}
				activities, err := p.rows("item/" + source + "/activities*.json")
				if err != nil {
					return nil, err
				}
				for _, a := range activities {
					value := cmp.Or(text(a["new_value"]), text(a["old_value"]))
					if cmp.Or(text(a["new_identifier"]), text(a["old_identifier"])) == target && itemKeyRE.MatchString(value) {
						key = value
					}
				}
			}
			identifier, _, _ := strings.Cut(key, "-")
			switch {
			case key == "" && each, key != "" && slices.Contains(moveProjects, identifier) && complete[identifier]:
				gone[target] = true
			case key != "":
				others[target] = key // the store has the row with this key
			}
		}
	}
	return gone, nil
}

// relation adds one relation. inside has the ids of the items that are in the store.
func (p *planePull) relation(f facts, r [3]string, others map[string]string, inside, gone map[string]bool) {
	name := func(id string) string { return cmp.Or(others[id], "?"+id) }
	entity := name(r[0]) + " " + r[1] + " " + name(r[2])
	stored := r[1] == "blocks" || r[1] == "duplicate" || r[1] == "relatesTo"
	if stored && (gone[r[0]] || gone[r[2]]) {
		f.set("relations with no target", entity, "")
		return
	}
	f.set("relations "+r[1], entity, "")
	switch {
	case !stored:
	case !inside[r[0]] || !inside[r[2]]:
		f.set("relations to a linked item", entity, "")
	case strings.Split(name(r[0]), "-")[0] != strings.Split(name(r[2]), "-")[0]:
		f.set("cross-project relations inside the store", entity, "")
	}
}

// details adds the comments, files, pictures, links and history of one item.
func (p *planePull) details(f facts, id, key string, item map[string]any) error {
	of := "item/" + id + "/"
	comments, err := p.rows(of + "comments*.json")
	if err != nil {
		return err
	}
	sources := []string{text(item["description_html"])}
	for _, m := range comments {
		if text(m["deleted_at"]) != "" {
			continue
		}
		at := key + " " + text(m["id"])
		f.set("comments", at, fingerprint(p.plain(text(m["comment_html"]))))
		f.htmlForm(at, text(m["comment_html"]))
		f.set("comment authors", at, cmp.Or(text(m["actor"]), text(m["created_by"])))
		f.set("comment times", at, millis(m["created_at"]))
		f.set("origins", "comment "+text(m["id"]), "")
		sources = append(sources, text(m["comment_html"]))
	}
	file := func(asset string) error {
		p.own[ownRow(asset, id)] = asset
		f.set("files", asset+" "+key, "")
		f.set("origins", "file "+asset, "")
		value, err := sumOfFile(filepath.Join(p.dir, "files", asset))
		if errors.Is(err, fs.ErrNotExist) {
			value, err = "the pull has no bytes", nil
		}
		f.set("bytes and hashes of files", asset, value)
		return err
	}
	attachments, err := p.rows(of + "attachments*.json")
	if err != nil {
		return err
	}
	for _, a := range attachments {
		if a["is_uploaded"] == false || text(a["deleted_at"]) != "" {
			continue
		}
		if err := file(text(a["id"])); err != nil {
			return err
		}
	}
	for _, source := range sources {
		for _, picture := range htmlSourceRE.FindAllStringSubmatch(blockRE.ReplaceAllString(source, ""), -1) {
			f.set("pictures in texts", key+" "+picture[1], "")
			if err := file(picture[1]); err != nil {
				return err
			}
		}
	}
	links, err := p.rows(of + "links*.json")
	if err != nil {
		return err
	}
	for _, l := range links {
		entity := key + " " + text(l["url"])
		if _, twice := f["links"][entity]; twice || text(l["url"]) == "" {
			continue
		}
		f.set("links", entity, text(l["title"]))
		f.set("origins", "link "+text(l["id"]), "")
	}
	activities, err := p.rows(of + "activities*.json")
	if err != nil {
		return err
	}
	n := 0
	for _, a := range activities {
		if field := text(a["field"]); field != "comment" && (field != "" || text(a["verb"]) == "created") {
			n++
		}
	}
	if n > 0 {
		f.set("old activities", key, strconv.Itoa(n))
	}
	return nil
}

func sumOfFile(path string) (_ string, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	h := sha256.New()
	n, err := io.Copy(h, file)
	return fmt.Sprintf("%d bytes %s", n, hex.EncodeToString(h.Sum(nil))[:16]), err
}

// storeData are the rows of the ticket store and the records of the daemon, all values as text.
type storeData struct {
	files   string // the folder of the bytes
	tables  map[string][]map[string]string
	records []map[string]string
	used    map[string]int // by identifier, the highest number of the events and the read marks
}

func query(ctx context.Context, path, statement string) (_ []map[string]string, err error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		into := make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		row := map[string]string{}
		for i, column := range columns {
			row[column] = values[i].String
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func readStore(ctx context.Context, home homeFolder) (*storeData, error) {
	s := &storeData{files: filepath.Join(home.data, "tickets", "files"), tables: map[string][]map[string]string{},
		used: map[string]int{}}
	core := filepath.Join(home.data, "core.db")
	for _, table := range []string{"projects", "statuses", "labels", "items", "item_labels", "item_people", "comments", "links",
		"relations", "files", "epics", "epic_items", "origins", "old_activity"} {
		var err error
		if s.tables[table], err = query(ctx, core, "SELECT * FROM "+table); err != nil {
			return nil, err
		}
	}
	keys, err := query(ctx, core, `SELECT item FROM events WHERE item IS NOT NULL
		UNION SELECT parent_item FROM events WHERE parent_item IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	records := filepath.Join(home.data, "store.db")
	if _, err := os.Stat(records); err == nil {
		if s.records, err = query(ctx, records, "SELECT collection, id, record FROM records WHERE op = 'put'"); err != nil {
			return nil, err
		}
	}
	for _, r := range s.records {
		if r["collection"] == "read-marks" {
			keys = append(keys, map[string]string{"item": r["id"]})
		}
	}
	for _, r := range keys {
		identifier, n, ok := strings.Cut(strings.ToUpper(r["item"]), "-")
		if v, err := strconv.Atoi(n); ok && err == nil {
			s.used[identifier] = max(s.used[identifier], v)
		}
	}
	return s, nil
}

// by gives one column of a table by another one.
func (s *storeData) by(table, key, value string) map[string]string {
	out := map[string]string{}
	for _, r := range s.tables[table] {
		out[r[key]] = r[value]
	}
	return out
}

// facts gives what the store has of the project of a pull.
func (s *storeData) facts(p *planePull) facts {
	f := facts{}
	projects := s.by("projects", "id", "key")
	items := map[string]map[string]string{} // of this project
	all := map[string]string{}              // the key of each item of the store
	for _, r := range s.tables["items"] {
		all[r["id"]] = projects[r["project_id"]] + "-" + r["number"]
		if r["project_id"] == p.id && r["deleted_at"] == "0" {
			items[r["id"]] = r
		}
	}
	statusName, statusGroup := s.by("statuses", "id", "name"), s.by("statuses", "id", "grp")
	for _, r := range s.tables["projects"] {
		if r["id"] == p.id {
			f.set("next number", p.key, r["next_number"])
		}
	}
	for id, r := range items {
		key := all[id]
		f.set("items", key, "")
		f.set("numbers", id, key)
		f.set("titles", key, r["title"])
		f.set("bodies", key, fingerprint(plainMarkdown(r["body"])))
		f.markdownForm(key, r["body"])
		f.set("states", key, statusName[r["status_id"]])
		if group := statusGroup[r["status_id"]]; group != "completed" && group != "cancelled" && r["archived_at"] == "0" {
			f.set("open items", key, "")
		}
		f.set("priorities", key, r["priority"])
		if r["start_day"]+r["due_day"] != "" {
			f.set("dates", key, r["start_day"]+"|"+r["due_day"])
		}
		if r["parent_id"] != "" {
			f.set("parents", key, all[r["parent_id"]])
		}
		if r["archived_at"] != "0" {
			f.set("archived items", key, "")
		}
		if r["triage"] != "" {
			f.set("intake "+r["triage"], key, cmp.Or(all[r["duplicate_of"]], r["duplicate_of"]))
		}
		for _, picture := range mdSourceRE.FindAllStringSubmatch(r["body"], -1) {
			f.set("pictures in texts", key+" "+cmp.Or(p.own[picture[1]], picture[1]), "")
		}
	}
	// of calls fn with each row of a table that is of an item of the project.
	of := func(table string, fn func(key string, r map[string]string)) {
		for _, r := range s.tables[table] {
			if _, ok := items[r["item_id"]]; ok {
				fn(all[r["item_id"]], r)
			}
		}
	}
	labels := s.by("labels", "id", "name")
	of("item_labels", func(key string, r map[string]string) { f.set("labels on items", key+" "+labels[r["label_id"]], "") })
	of("item_people", func(key string, r map[string]string) { f.set("assignees", key+" "+r["person_id"], "") })
	of("comments", func(key string, r map[string]string) {
		if r["deleted_at"] != "0" {
			return
		}
		at := key + " " + r["id"]
		f.set("comments", at, fingerprint(plainMarkdown(r["body"])))
		f.markdownForm(at, r["body"])
		f.set("comment authors", at, r["author"])
		f.set("comment times", at, r["created_at"])
		for _, picture := range mdSourceRE.FindAllStringSubmatch(r["body"], -1) {
			f.set("pictures in texts", key+" "+cmp.Or(p.own[picture[1]], picture[1]), "")
		}
	})
	of("files", func(key string, r map[string]string) {
		asset := cmp.Or(p.own[r["id"]], r["id"])
		f.set("files", asset+" "+key, "")
		value := "the store has no bytes"
		if len(r["sha256"]) > 2 {
			if got, err := sumOfFile(filepath.Join(s.files, r["sha256"][:2], r["sha256"])); err == nil {
				value = got
			}
		}
		f.set("bytes and hashes of files", asset, value)
	})
	of("links", func(key string, r map[string]string) { f.set("links", key+" "+r["url"], r["title"]) })
	counts := map[string]int{}
	of("old_activity", func(key string, _ map[string]string) { counts[key]++ })
	for key, n := range counts {
		f.set("old activities", key, strconv.Itoa(n))
	}
	for _, r := range s.tables["relations"] {
		a, b := r["item_id"], cmp.Or(r["other_id"], r["other_item"])
		_, mine := items[a]
		if _, ok := items[b]; !mine && !ok {
			continue
		}
		name := func(id string) string { return cmp.Or(all[id], r["other_key"], "?"+id) }
		kind := r["kind"]
		switch {
		case kind == "blockedBy":
			a, kind, b = b, "blocks", a
		case kind != "blocks" && b < a:
			a, b = b, a
		}
		entity := name(a) + " " + kind + " " + name(b)
		f.set("relations "+kind, entity, "")
		switch {
		case r["other_id"] == "":
			f.set("relations to a linked item", entity, "")
		case strings.Split(name(a), "-")[0] != strings.Split(name(b), "-")[0]:
			f.set("cross-project relations inside the store", entity, "")
		}
	}
	epics := map[string]bool{}
	for _, r := range s.tables["epics"] {
		if r["project_id"] == p.id && r["deleted_at"] == "0" {
			epics[r["id"]] = true
			f.set("epics", r["id"], r["title"])
			f.set("epic goals", r["id"], r["goal"])
			f.set("epic dates", r["id"], r["start_day"]+"|"+r["target_day"])
		}
	}
	of("epic_items", func(key string, r map[string]string) { f.set("epic members", key, r["epic_id"]) })
	for _, r := range s.tables["origins"] {
		_, mine := items[r["item_id"]]
		if mine || r["kind"] == "project" && r["old_id"] == p.id || r["kind"] == "epic" && epics[r["old_id"]] {
			f.set("origins", r["kind"]+" "+r["old_id"], "")
		}
	}
	return f
}

// references checks each record of the daemon that names an item of the project: it must name an item of the store.
// The store has no record from before the load, so each one that names the project counts on both sides.
func (s *storeData) references(p *planePull, plane, store facts) {
	projects := s.by("projects", "id", "key")
	items := map[string]string{} // the key of each item of the project
	for _, r := range s.tables["items"] {
		if r["project_id"] == p.id {
			items[r["id"]] = projects[r["project_id"]] + "-" + r["number"]
		}
	}
	found := slices.Collect(maps.Values(items))
	for _, record := range s.records {
		kind := map[string]string{"item-areas": "areas", "pins": "favorites", "suggestions": "suggestions",
			"read-marks": "read marks", "memory": "other references"}[record["collection"]]
		if record["collection"] == "memory" && strings.HasPrefix(record["id"], "vision-") {
			kind = "north stars"
		}
		kind = cmp.Or(kind, "other references")
		var value any
		if json.Unmarshal([]byte(record["record"]), &value) != nil {
			continue
		}
		named, problem := false, ""
		if record["collection"] == "read-marks" && strings.HasPrefix(record["id"], p.key+"-") {
			named = true
			if !slices.Contains(found, record["id"]) {
				problem = "the store has no item " + record["id"]
			}
		}
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case []any:
				for _, x := range v {
					walk(x)
				}
			case map[string]any:
				for _, x := range v {
					walk(x)
				}
				// A ref of the project has its account. A ref of an item has such a ref.
				if account, _ := v["account"].(map[string]any); account != nil && v["id"] == p.id {
					named = true
					if account["provider"] != builtinProvider {
						problem = "a ref has the old account"
					}
				}
				if project, _ := v["project"].(map[string]any); project["id"] == p.id && items[text(v["id"])] != text(v["key"]) {
					named, problem = true, "the store has no item "+text(v["key"])
				}
			case string:
				if strings.Contains(v, "/"+p.id) {
					named = true
					if strings.Contains(v, p.workspace+"/"+p.id) {
						problem = "it names the old account"
					}
				}
			}
		}
		walk(value)
		walk(record["id"])
		if !named {
			continue
		}
		entity := record["collection"] + "/" + record["id"]
		plane.set(kind, entity, "it opens")
		store.set(kind, entity, cmp.Or(problem, "it opens"))
	}
}
