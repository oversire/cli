package main

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the driver "sqlite"
)

// The folder of a project, D/<P>. Each file holds the bytes of one answer of Plane.
//
//	pull.json                       the marker: "complete" is true when all data is there
//	project.json
//	projects, states, labels, members, items, counts, modules, archived-modules,
//	epic-items, intake-v1, intake/<status>, archived/<route>:  0001.json, 0002.json, …
//	lookup/<number>.json            an item that no list gave
//	item/<id>/<kind>.json           comments, links, relations, attachments, activities; page 2 is <kind>.2.json
//	files/<asset id>                the bytes of a file or a picture
//
// <name>.none.json is a call that Plane had no data for. A kind with a count of 0 has no file.
const marked = "pull.json"

const (
	clockSkew = 10 * time.Minute // between this machine and Plane
	missAbove = 3                // numbers above the highest one that give nothing
	fileTries = 3                // signed addresses for one file
)

// countFields are the names that a count of an item can have. Which of them Plane gives is not known.
const countFields = "comment_count,comments_count,link_count,links_count,attachment_count,attachments_count"

var (
	countRE   = regexp.MustCompile(`^(comment|link|attachment)s?_count$`)
	idRE      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	pictureRE = regexp.MustCompile(`<(?:img|image-component)\b[^>]*?\ssrc\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	assetRE   = regexp.MustCompile(`^(?:(?:https?://[^/]+)?/api/assets/[^?#]*/)?` +
		`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})/?$`)
)

type marker struct {
	Project   string    `json:"project"`
	ProjectID string    `json:"projectId,omitempty"`
	Workspace string    `json:"workspace"`
	Complete  bool      `json:"complete"`
	Started   time.Time `json:"started"`
	Since     time.Time `json:"since,omitzero"`    // the start of the run before, for --changed
	Cleared   bool      `json:"cleared,omitempty"` // the old lists are gone
	Fresh     bool      `json:"fresh,omitempty"`   // the old answers of the changed items are gone
	Finished  time.Time `json:"finished,omitzero"`
	Items     int       `json:"items,omitempty"`
	Missing   []string  `json:"missing,omitempty"` // the calls that gave no data
}

// Pull copies one project of Plane into a folder. A second Run reads only what is not there.
type Pull struct {
	project  string // the identifier, for example FRITZ
	root     string // D
	dir      string // D/<project>
	events   string // core.db of the daemon, for changed
	changed  bool
	skipOpen bool // changed does not read an open item with no change
	out      io.Writer
	client   *client

	mark             marker
	stage            string
	items            map[string]*item
	closed           map[string]bool // by state id
	done, total      int             // calls for items
	files, fileTotal int
	begin, printed   time.Time
}

func newPull(project, root string, c *client, out io.Writer) *Pull {
	project = strings.ToUpper(project)
	p := &Pull{project: project, root: root, dir: filepath.Join(root, project), client: c, out: out, items: map[string]*item{}}
	c.tick = p.report
	return p
}

func (p *Pull) Run(ctx context.Context) error {
	p.begin = p.client.clock.Now()
	if more, err := p.open(); err != nil || !more {
		return err
	}
	if err := p.lists(ctx); err != nil {
		return err
	}
	if err := p.lookups(ctx); err != nil {
		return err
	}
	if !p.mark.Since.IsZero() && !p.mark.Fresh {
		if err := p.invalidate(ctx); err != nil {
			return err
		}
		p.mark.Fresh = true
		if err := p.keep(); err != nil {
			return err
		}
	}
	// The activities are the last stage.
	first, last := []string{"comments", "links", "relations", "attachments"}, []string{"activities"}
	p.total = p.planned(slices.Concat(first, last))
	if err := p.details(ctx, "items", first); err != nil {
		return err
	}
	failed, err := p.assets(ctx)
	if err != nil {
		return err
	}
	if err := p.details(ctx, "activities", last); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("the storage refused %d files, for example %s. The pull is not complete: run it again",
			len(failed), failed[0])
	}
	return p.finish()
}

// open reads the marker of the run before. It gives false when there is nothing to do.
func (p *Pull) open() (bool, error) {
	var old marker
	data, err := os.ReadFile(p.path(marked))
	found := err == nil
	if found {
		err = json.Unmarshal(data, &old)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read the marker: %w", err)
	}
	fresh := marker{Project: p.project, Workspace: p.client.workspace, Started: p.client.clock.Now().UTC()}
	switch {
	case !found && p.changed:
		return false, fmt.Errorf("%s has no pull of %s. Run pull with no --changed first", p.root, p.project)
	case !found:
		p.mark = fresh
	case old.Workspace != p.client.workspace:
		return false, fmt.Errorf("%s holds the workspace %s", p.dir, old.Workspace)
	case !old.Complete:
		p.mark = old
		p.say("goes on with the pull that started %s", old.Started.Format(time.RFC3339))
	case !p.changed:
		p.say("the pull is complete. Use --changed to read the changes")
		return false, nil
	default:
		p.mark, p.mark.Since = fresh, old.Started
	}
	if err := p.keep(); err != nil {
		return false, err
	}
	if p.mark.Since.IsZero() || p.mark.Cleared {
		return true, nil
	}
	if err := p.clear(); err != nil {
		return false, err
	}
	p.mark.Cleared = true
	return true, p.keep()
}

// clear removes the lists, so --changed reads them again. The numbers that gave nothing stay: Plane uses a number one time.
func (p *Pull) clear() error {
	for _, name := range []string{"projects", "project.json", "states", "labels", "members", "items", "counts",
		"archived", "modules", "archived-modules", "epic-items", "intake-v1", "intake"} {
		if err := os.RemoveAll(p.path(name)); err != nil {
			return err
		}
	}
	found, err := filepath.Glob(p.path("lookup", "*.json"))
	if err != nil {
		return err
	}
	for _, file := range found {
		if !strings.HasSuffix(file, ".none.json") {
			if err := os.Remove(file); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Pull) finish() error {
	p.mark.Complete, p.mark.Finished, p.mark.Items = true, p.client.clock.Now().UTC(), len(p.items)
	p.mark.Missing = nil
	err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "lookup" {
			return fs.SkipDir
		}
		if name, ok := strings.CutSuffix(path, ".none.json"); ok {
			rel, err := filepath.Rel(p.dir, name)
			p.mark.Missing = append(p.mark.Missing, filepath.ToSlash(rel))
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := p.keep(); err != nil {
		return err
	}
	p.say("the pull is complete: %d items, %d files, %d API calls, %d calls with no data (see %s)",
		len(p.items), p.fileTotal, p.client.calls, len(p.mark.Missing), p.path(marked))
	return nil
}

func (p *Pull) keep() error {
	data, err := json.MarshalIndent(p.mark, "", "  ")
	if err != nil {
		return err
	}
	return save(p.path(marked), bytes.NewReader(data))
}

func (p *Pull) path(name ...string) string {
	return filepath.Join(append([]string{p.dir}, name...)...)
}

func (p *Pull) say(format string, args ...any) {
	_, _ = fmt.Fprintf(p.out, p.project+": "+format+"\n", args...) // a lost line does not stop the pull
}

// report writes one progress line, at most one each minute.
func (p *Pull) report(trouble string) {
	now := p.client.clock.Now()
	if now.Sub(p.printed) < time.Minute {
		return
	}
	p.printed = now
	line := fmt.Sprintf("%s, %d items, item calls %d/%d, files %d/%d, %d API calls",
		p.stage, len(p.items), p.done, p.total, p.files, p.fileTotal, p.client.calls)
	if p.total > 0 {
		// Waits and slow answers make a call longer than the gap.
		each := max(p.client.gap, now.Sub(p.begin)/time.Duration(max(p.client.calls, 1)))
		left := time.Duration(p.total-p.done+p.fileTotal-p.files) * each
		line += ", about " + strings.TrimSuffix(left.Round(time.Minute).String(), "0s") + " left"
		if p.fileTotal == 0 {
			line += " plus the files"
		}
	}
	if trouble != "" {
		line += " (" + trouble + ", waits)"
	}
	p.say("%s", line)
}

// one gives the answer of one call: from its file, else from Plane.
func (p *Pull) one(ctx context.Context, name, path string, query url.Values) ([]byte, error) {
	file := p.path(filepath.FromSlash(name) + ".json")
	data, err := os.ReadFile(file)
	if !errors.Is(err, fs.ErrNotExist) {
		return data, err
	}
	if exists(p.path(filepath.FromSlash(name) + ".none.json")) {
		return nil, statusError{path, http.StatusNotFound}
	}
	if data, err = p.client.get(ctx, path, query); err != nil {
		return nil, err
	}
	return data, save(file, bytes.NewReader(data))
}

// none keeps that a call gave no data, so the next run does not ask again.
func (p *Pull) none(name string, cause error) error {
	file := p.path(filepath.FromSlash(name) + ".none.json")
	if exists(file) {
		return nil
	}
	var status statusError
	errors.As(cause, &status)
	return save(file, strings.NewReader(fmt.Sprintf(`{"status":%d}`, status.code)))
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// absent tells that Plane has no data for a call. Plane gives 403, not 404, for a thing that it does not have.
// A bad token gives 403 too, so one more call shows which it is.
func (p *Pull) absent(ctx context.Context, err error) (bool, error) {
	var status statusError
	switch {
	case gone(err):
		return true, nil
	case !errors.As(err, &status) || status.code != http.StatusForbidden:
		return false, err
	}
	_, bad := p.client.get(ctx, p.client.v1()+"projects/"+p.mark.ProjectID+"/", nil)
	return bad == nil, bad
}

// page is one answer of a list: a plain array, {results} of v1 or {data} of v2.
type page struct {
	Results []json.RawMessage `json:"results"`
	Data    []json.RawMessage `json:"data"`
	More    bool              `json:"next_page_results"`
	Cursor  string            `json:"next_cursor"`
	Next    json.RawMessage   `json:"next"`
}

// numbered names the pages of a list that has its own folder.
func numbered(dir string) func(int) string {
	return func(n int) string { return fmt.Sprintf("%s/%04d", dir, n) }
}

// list reads the pages of one list and gives the rows. name gives the file of page n.
func (p *Pull) list(ctx context.Context, name func(n int) string, path string, query url.Values) ([]json.RawMessage, error) {
	q := url.Values{"per_page": {"100"}}
	maps.Copy(q, query)
	size, err := strconv.Atoi(q.Get("per_page"))
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	seen := map[string]bool{}
	for n, offset := 1, 0; ; n++ {
		data, err := p.one(ctx, name(n), path, q)
		if err != nil {
			return out, err
		}
		var got page
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
			err = json.Unmarshal(data, &got.Results)
		} else {
			err = json.Unmarshal(data, &got)
		}
		rows := got.Results
		if rows == nil {
			rows = got.Data
		}
		if err != nil || rows == nil {
			return out, fmt.Errorf("GET %s: the answer has no list (%s)", path, name(n))
		}
		added := false
		for _, row := range rows {
			if !seen[string(row)] {
				seen[string(row)], added = true, true
				out = append(out, row)
			}
		}
		offset += len(rows)
		switch {
		case !added:
			return out, nil
		case got.More && got.Cursor != "" && got.Cursor != q.Get("cursor"):
			q.Set("cursor", got.Cursor)
		// A v2 list names the next page. With no such field, a full page means more.
		case got.Data != nil && string(got.Next) != "null" && (got.Next != nil || len(rows) >= size):
			q.Set("offset", strconv.Itoa(offset))
		default:
			return out, nil
		}
	}
}

type route struct {
	name, path string
	query      url.Values
}

// archiveRoutes are the routes that can give archived items. The pull reads each one that Plane has.
func (p *Pull) archiveRoutes() []route {
	v1 := p.client.v1() + "projects/" + p.mark.ProjectID + "/"
	v2 := p.client.v2() + "projects/" + p.mark.ProjectID + "/"
	return []route{
		{"v1-archived-issues", v1 + "archived-issues/", nil},
		{"v1-archived-work-items", v1 + "archived-work-items/", nil},
		{"v2-archived-work-items", v2 + "archived-work-items/", nil},
		{"v2-archived-at", v2 + "work-items/", url.Values{"archived_at__isnull": {"false"}}},
		{"v2-is-archived", v2 + "work-items/", url.Values{"is_archived": {"true"}}},
	}
}

// find reads the projects and takes the id of the project.
func (p *Pull) find(ctx context.Context) error {
	rows, err := p.list(ctx, numbered("projects"), p.client.v1()+"projects/", nil)
	if err != nil {
		return err
	}
	for _, data := range rows {
		var row struct {
			ID         ident  `json:"id"`
			Identifier string `json:"identifier"`
		}
		if json.Unmarshal(data, &row) == nil && strings.EqualFold(row.Identifier, p.project) && idRE.MatchString(string(row.ID)) {
			p.mark.ProjectID = string(row.ID)
			return nil
		}
	}
	return fmt.Errorf("the workspace %s has no project %s", p.client.workspace, p.project)
}

// lists reads the project data, the epics and the intake, and collects the items.
func (p *Pull) lists(ctx context.Context) error {
	p.stage = "lists"
	if err := p.find(ctx); err != nil {
		return err
	}
	ws1, v1 := p.client.v1(), p.client.v1()+"projects/"+p.mark.ProjectID+"/"
	v2 := p.client.v2() + "projects/" + p.mark.ProjectID + "/"
	if _, err := p.one(ctx, "project", v1, nil); err != nil {
		return err
	}
	read := func(dir, path string, query url.Values) ([]json.RawMessage, error) {
		return p.list(ctx, numbered(dir), path, query)
	}
	// optional reads a list that Plane does not always have.
	optional := func(dir, path string, query url.Values) ([]json.RawMessage, error) {
		rows, err := read(dir, path, query)
		missing, failed := p.absent(ctx, err)
		// Plane gives 400 for a field that it does not have.
		if missing || refused(failed) {
			return rows, p.none(numbered(dir)(1), err)
		}
		return rows, failed
	}
	states, err := read("states", v1+"states/", nil)
	if err != nil {
		return err
	}
	if _, err := read("labels", v1+"labels/", nil); err != nil {
		return err
	}
	if _, err := read("members", ws1+"members/", nil); err != nil {
		return err
	}
	p.closed = map[string]bool{}
	for _, data := range states {
		var state struct {
			ID    ident  `json:"id"`
			Group string `json:"group"`
		}
		if err := json.Unmarshal(data, &state); err != nil {
			return fmt.Errorf("a state of Plane: %w", err)
		}
		p.closed[string(state.ID)] = state.Group == "completed" || state.Group == "cancelled"
	}

	rows, err := read("items", v1+"issues/", url.Values{"expand": {"assignees,labels"}, "order_by": {"created_at"}})
	if err != nil {
		return err
	}
	p.addItems(rows)
	counts, err := optional("counts", v2+"work-items/", url.Values{"fields": {"id," + countFields}, "per_page": {"200"}})
	if err != nil {
		return err
	}
	for _, data := range counts {
		var row struct {
			ID ident `json:"id"`
		}
		if json.Unmarshal(data, &row) == nil && p.items[string(row.ID)] != nil {
			p.items[string(row.ID)].count(data)
		}
	}
	for _, r := range p.archiveRoutes() {
		rows, err := optional("archived/"+r.name, r.path, r.query)
		if err != nil {
			return err
		}
		p.addItems(rows)
	}

	if _, err := read("modules", v2+"modules/", nil); err != nil {
		return err
	}
	if _, err := optional("archived-modules", v1+"archived-modules/", nil); err != nil {
		return err
	}
	if _, err := read("epic-items", v2+"work-items/",
		url.Values{"fields": {"id,module_ids"}, "module_id__isnull": {"false"}, "per_page": {"200"}}); err != nil {
		return err
	}

	// The v1 list has the text. The v2 list gives each status.
	intake, err := optional("intake-v1", v1+"intake-issues/", nil)
	if err != nil {
		return err
	}
	for _, status := range []string{"-2", "-1", "0", "1", "2"} {
		rows, err := optional("intake/"+status, v2+"intake-issues/", url.Values{"status": {status},
			"fields": {"id,name,priority,work_item_id,created_at,created_by_id,source,status,snoozed_till"}})
		if err != nil {
			return err
		}
		intake = append(intake, rows...)
	}
	p.addIntake(intake)
	return nil
}

// ident is an id of Plane: a string, or an object with id.
type ident string

func (i *ident) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(b, []byte("{")) {
		var o struct {
			ID string `json:"id"`
		}
		err := json.Unmarshal(b, &o)
		*i = ident(o.ID)
		return err
	}
	var s *string
	err := json.Unmarshal(b, &s)
	if s != nil {
		*i = ident(*s)
	}
	return err
}

// item is what the pull must know of one work item.
type item struct {
	number  int
	updated time.Time
	open    bool
	counts  map[string]int // by kind; only the counts that a list gave
}

func (i *item) count(row json.RawMessage) {
	var fields map[string]any
	if json.Unmarshal(row, &fields) != nil {
		return
	}
	for name, value := range fields {
		match := countRE.FindStringSubmatch(name)
		n, ok := value.(float64)
		if match == nil || !ok {
			continue
		}
		if i.counts == nil {
			i.counts = map[string]int{}
		}
		i.counts[match[1]+"s"] = max(i.counts[match[1]+"s"], int(n))
	}
}

func (i *item) skips(kind string) bool {
	n, known := i.counts[kind]
	return known && n == 0
}

func newest(times ...string) time.Time {
	var out time.Time
	for _, s := range times {
		if at, err := time.Parse(time.RFC3339Nano, s); err == nil && at.After(out) {
			out = at
		}
	}
	return out
}

// addItems takes the rows of a v1 or v2 item list. The first row of an item wins.
func (p *Pull) addItems(rows []json.RawMessage) {
	for _, data := range rows {
		var row struct {
			ID       ident  `json:"id"`
			Sequence int    `json:"sequence_id"`
			State    ident  `json:"state"`
			StateID  ident  `json:"state_id"`
			Updated  string `json:"updated_at"`
			Activity string `json:"last_activity_at"`
		}
		if json.Unmarshal(data, &row) != nil || !idRE.MatchString(string(row.ID)) {
			continue
		}
		found := p.items[string(row.ID)]
		if found == nil {
			found = &item{number: row.Sequence, updated: newest(row.Updated, row.Activity),
				open: !p.closed[string(cmp.Or(row.State, row.StateID))]}
			p.items[string(row.ID)] = found
		}
		found.count(data)
	}
}

// addIntake adds the items that only the intake gives.
func (p *Pull) addIntake(rows []json.RawMessage) {
	for _, data := range rows {
		var row struct {
			Issue    ident  `json:"issue"`
			WorkItem ident  `json:"work_item_id"`
			Status   *int   `json:"status"`
			Updated  string `json:"updated_at"`
			Detail   struct {
				ID       ident  `json:"id"`
				Sequence int    `json:"sequence_id"`
				Updated  string `json:"updated_at"`
			} `json:"issue_detail"`
		}
		if json.Unmarshal(data, &row) != nil {
			continue
		}
		id := string(cmp.Or(row.WorkItem, row.Issue, row.Detail.ID))
		if !idRE.MatchString(id) {
			continue
		}
		found := p.items[id]
		if found == nil {
			// Pending and snoozed items are open.
			found = &item{updated: newest(row.Updated, row.Detail.Updated),
				open: row.Status != nil && (*row.Status == -2 || *row.Status == 0)}
			p.items[id] = found
		}
		found.number = cmp.Or(found.number, row.Detail.Sequence)
	}
}

func (p *Pull) numbers() (taken map[int]bool, highest int) {
	taken = map[int]bool{}
	for _, i := range p.items {
		taken[i.number] = true
		highest = max(highest, i.number)
	}
	return taken, highest
}

// lookups asks by key for each number that no list gave, such as an archived item.
func (p *Pull) lookups(ctx context.Context) error {
	p.stage = "numbers that no list has"
	taken, highest := p.numbers()
	for n, missed := 1, 0; n <= highest || missed < missAbove; n++ {
		if taken[n] {
			continue
		}
		name := "lookup/" + strconv.Itoa(n)
		data, err := p.one(ctx, name, p.client.v2()+"work-items/"+p.project+"-"+strconv.Itoa(n)+"/", nil)
		missing, failed := p.absent(ctx, err)
		switch {
		case failed != nil:
			return failed
		case !missing:
			missed = 0
			p.addItems([]json.RawMessage{data})
		case n <= highest:
			if err := p.none(name, err); err != nil {
				return err
			}
		default: // a later item can take a number above the highest one, so this is not kept
			missed++
		}
	}
	return nil
}

// invalidate removes the answers of each item that can be different since the run before.
func (p *Pull) invalidate(ctx context.Context) error {
	rows, err := p.eventKeys(ctx)
	if err != nil {
		return fmt.Errorf("--changed reads the event rows of the daemon: %w", err)
	}
	since := p.mark.Since.Add(-clockSkew)
	changed, open := 0, 0
	for id, i := range p.items {
		switch {
		case !i.updated.Before(since) || rows[p.project+"-"+strconv.Itoa(i.number)] || !exists(p.path("item", id)):
			changed++
		case i.open && !p.skipOpen:
			open++
		default:
			continue
		}
		if err := os.RemoveAll(p.path("item", id)); err != nil {
			return err
		}
	}
	p.say("%d items are new or changed since %s, %d more are open", changed, p.mark.Since.Format(time.RFC3339), open)
	return nil
}

// eventKeys gives the keys of the items that got a file, a link or a comment since the run before.
// A change of these does not always change the times of the item.
func (p *Pull) eventKeys(ctx context.Context) (map[string]bool, error) {
	if _, err := os.Stat(p.events); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+p.events+"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	since := p.mark.Since.Add(-clockSkew).UnixMilli() // at is in milliseconds
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT item FROM events WHERE item IS NOT NULL AND at >= ?
		AND kind IN ('item.attachment_added', 'item.link_added', 'comment.created')`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[strings.ToUpper(key)] = true
	}
	return out, rows.Err()
}

func (p *Pull) planned(kinds []string) int {
	n := 0
	for _, i := range p.items {
		for _, kind := range kinds {
			if !i.skips(kind) {
				n++
			}
		}
	}
	return n
}

// itemPath gives the route of one kind of data of an item.
func (p *Pull) itemPath(id, kind string) string {
	project := "projects/" + p.mark.ProjectID + "/"
	switch kind {
	case "relations":
		return p.client.v1() + project + "work-items/" + id + "/relations/"
	case "attachments":
		return p.client.v2() + project + "work-items/" + id + "/attachments/"
	}
	return p.client.v1() + project + "issues/" + id + "/" + kind + "/"
}

// details makes the calls of each item, in the order of the numbers.
func (p *Pull) details(ctx context.Context, stage string, kinds []string) error {
	p.stage = stage
	ids := slices.SortedFunc(maps.Keys(p.items), func(a, b string) int {
		return cmp.Or(cmp.Compare(p.items[a].number, p.items[b].number), cmp.Compare(a, b))
	})
	for _, id := range ids {
		for _, kind := range kinds {
			name := "item/" + id + "/" + kind
			if p.items[id].skips(kind) {
				if err := os.Remove(p.path("item", id, kind+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				continue
			}
			pages := func(n int) string {
				if n == 1 {
					return name
				}
				return name + "." + strconv.Itoa(n)
			}
			var err error
			if kind == "relations" { // an object, not a list
				_, err = p.one(ctx, name, p.itemPath(id, kind), nil)
			} else {
				_, err = p.list(ctx, pages, p.itemPath(id, kind), nil)
			}
			// A pending intake item and a deleted item have no page.
			missing, failed := p.absent(ctx, err)
			if missing {
				failed = p.none(name, err)
			}
			if failed != nil {
				return failed
			}
			p.done++
		}
	}
	return nil
}

// assetIDs gives the files of the attachment lists and the pictures of each text.
func (p *Pull) assetIDs() ([]string, error) {
	out := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		case string:
			for _, m := range pictureRE.FindAllStringSubmatch(v, -1) {
				if asset := assetRE.FindStringSubmatch(m[1] + m[2]); asset != nil {
					out[asset[1]] = true
				}
			}
		}
	}
	err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "files" {
				return fs.SkipDir
			}
			return nil
		}
		// An old activity holds texts that are gone.
		if !strings.HasSuffix(path, ".json") || strings.HasPrefix(d.Name(), "activities") || d.Name() == marked {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		walk(doc)
		if !strings.HasPrefix(d.Name(), "attachments") {
			return nil
		}
		var list struct {
			Data    []attachment `json:"data"`
			Results []attachment `json:"results"`
		}
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
			err = json.Unmarshal(data, &list.Data)
		} else {
			err = json.Unmarshal(data, &list)
		}
		for _, a := range append(list.Data, list.Results...) {
			if (a.Uploaded == nil || *a.Uploaded) && idRE.MatchString(a.ID) {
				out[a.ID] = true
			}
		}
		return err
	})
	return slices.Sorted(maps.Keys(out)), err
}

type attachment struct {
	ID       string `json:"id"`
	Uploaded *bool  `json:"is_uploaded"`
}

// assets gets the bytes of each file. It gives the ids of the files that did not come.
func (p *Pull) assets(ctx context.Context) (failed []string, err error) {
	p.stage = "files"
	ids, err := p.assetIDs()
	if err != nil {
		return nil, err
	}
	p.fileTotal = len(ids)
	for _, id := range ids {
		switch err := p.asset(ctx, id); {
		case errors.Is(err, errExpired):
			failed = append(failed, id)
		case err != nil:
			return nil, fmt.Errorf("file %s: %w", id, err)
		}
		p.files++
	}
	return failed, nil
}

func (p *Pull) asset(ctx context.Context, id string) error {
	to, name := p.path("files", id), "files/"+id
	if exists(to) || exists(to+".none.json") {
		return nil
	}
	var err error
	for range fileTries {
		// The answer holds a signed address for one hour, so it does not go to the disk.
		var data []byte
		if data, err = p.client.get(ctx, p.client.v1()+"assets/"+id+"/", nil); err != nil {
			break
		}
		var answer struct {
			URL string `json:"asset_url"`
		}
		if json.Unmarshal(data, &answer) != nil || answer.URL == "" {
			err = statusError{name, http.StatusNotFound}
			break
		}
		if err = p.client.file(ctx, answer.URL, to); !errors.Is(err, errExpired) {
			break
		}
	}
	missing, failed := p.absent(ctx, err)
	// Plane gives 400 for an asset that had no upload.
	if missing || refused(failed) {
		return p.none(name, err)
	}
	return failed
}
