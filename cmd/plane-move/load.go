package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/config"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
)

const (
	builtinProvider = provider.BuiltinID
	builtinID       = provider.BuiltinAccount
	builtinAccount  = builtinProvider + ":" + builtinID
)

// loadTables are the tables of an export of the ticket store, in the order of an insert.
var loadTables = []string{"people", "projects", "statuses", "labels", "items", "item_labels", "item_people", "comments",
	"relations", "links", "epics", "epic_updates", "epic_items", "files", "origins", "old_activity", "item_changes"}

// homeFolder is the folder of one daemon home: its config folder and its data folder.
type homeFolder struct {
	paths config.Paths
	data  string
	cfg   config.Config
	real  bool // the home of the installed daemon
}

func openHome(path string) (homeFolder, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return homeFolder{}, err
	}
	h := homeFolder{paths: config.Paths{Dir: abs}}
	cfg, ok, err := h.paths.LoadConfig()
	if err == nil && !ok {
		err = fmt.Errorf("%s has no config.json: give the folder of a daemon home, as plane-move copy makes it", abs)
	}
	if err != nil {
		return homeFolder{}, err
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return homeFolder{}, err
	}
	realConfig := config.Paths{Dir: filepath.Join(user, ".config", "oversire", "daemon")}
	realData := filepath.Join(user, ".local", "share", "oversire")
	installed, _, err := realConfig.LoadConfig()
	if err != nil {
		return homeFolder{}, err
	}
	h.cfg, h.data = cfg, cfg.DataDir
	if h.data == "" {
		h.data = filepath.Join(abs, "data")
		if sameFolder(abs, realConfig.Dir) {
			h.data = realData
		}
	}
	h.real = sameFolder(abs, realConfig.Dir) || sameFolder(h.data, realData) ||
		installed.DataDir != "" && sameFolder(h.data, installed.DataDir)
	return h, nil
}

func sameFolder(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return os.SameFile(x, y)
}

// web is the address of the browser UI of the home.
func (h homeFolder) web() string {
	serve := h.cfg.ServeOrDefault()
	return fleet.NewWebBase(nil, serve.ListenPort(), serve.UseTailscale(), os.Hostname).Get()
}

// stopped gives an error when a daemon has a database of the home open.
func (h homeFolder) stopped(ctx context.Context) error {
	for _, name := range []string{"core.db", "store.db"} {
		if err := backup.Unused(ctx, filepath.Join(h.data, name)); err != nil {
			return fmt.Errorf("%s: %w", filepath.Join(h.data, name), err)
		}
	}
	return nil
}

// ticketData is the databases of a home that the daemon does not run.
type ticketData struct {
	core, telemetry *corestore.DB
	tickets         *tracker.Store
	records         *fleet.Records // nil when the home has none
}

func openData(ctx context.Context, data string) (_ *ticketData, err error) {
	d := &ticketData{}
	defer func() {
		if err != nil {
			err = errors.Join(err, d.close())
		}
	}()
	if d.core, err = corestore.Open(ctx, filepath.Join(data, "core.db")); err != nil {
		return nil, err
	}
	if d.telemetry, err = corestore.Open(ctx, filepath.Join(data, "telemetry.db")); err != nil {
		return nil, err
	}
	rows, err := events.New(ctx, d.core, d.telemetry, time.Now)
	if err != nil {
		return nil, err
	}
	d.tickets = tracker.New(d.core, rows.Log(), filepath.Join(data, "tickets", "files"), time.Now)
	m := d.tickets.Module()
	if err = d.core.Migrate(ctx, m.Name, m.Schema); err != nil {
		return nil, fmt.Errorf("the ticket store: %w", err)
	}
	path := filepath.Join(data, "store.db")
	switch _, err = os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return d, nil
	case err == nil:
		d.records, err = fleet.Open(path, webserver.RecordShapes(), time.Now)
	}
	return d, err
}

func (d *ticketData) close() error {
	var errs []error
	if d.records != nil {
		errs = append(errs, d.records.Close())
	}
	for _, db := range []*corestore.DB{d.telemetry, d.core} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

// export is the rows that the store has now, and the schema number of its lines.
func (d *ticketData) export(ctx context.Context) (tables, int, error) {
	var b bytes.Buffer
	if _, err := d.tickets.Export(ctx, &b); err != nil {
		return nil, 0, err
	}
	dec := json.NewDecoder(&b)
	dec.UseNumber()
	out, schema := tables{}, 0
	for {
		var line exportLine
		if err := dec.Decode(&line); errors.Is(err, io.EOF) {
			return out, schema, nil
		} else if err != nil {
			return nil, 0, fmt.Errorf("the export of the store: %w", err)
		}
		switch {
		case line.Table != "" && !slices.Contains(loadTables, line.Table):
			return nil, 0, fmt.Errorf("the store has the table %s, which plane-move does not know", line.Table)
		case line.Table != "":
			out[line.Table] = append(out[line.Table], line.Row)
		case line.Schema != 0:
			schema = line.Schema
		}
	}
}

// exportLine is one line of tracker.Store.Export.
type exportLine struct {
	Format int            `json:"format,omitempty"`
	Schema int            `json:"schema,omitempty"`
	Table  string         `json:"table,omitempty"`
	Row    row            `json:"row,omitempty"`
	Counts tracker.Counts `json:"counts,omitempty"`
}

// replace puts the rows into the store in place of all rows of the built-in tracker.
func (d *ticketData) replace(ctx context.Context, rows tables, schema int) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	lines := []exportLine{{Format: 1, Schema: schema}}
	counts := tracker.Counts{}
	for _, table := range loadTables {
		for _, r := range rows[table] {
			lines = append(lines, exportLine{Table: table, Row: r})
			counts[table]++
		}
	}
	for _, line := range append(lines, exportLine{Counts: counts}) {
		if err := enc.Encode(line); err != nil {
			return err
		}
	}
	_, err := d.tickets.Import(ctx, &b)
	return err
}

// eventFacts are what the event rows of the daemon know of the Plane items: the agent of a row, and the highest number
// of each identifier.
func (d *ticketData) eventFacts(ctx context.Context) (agents map[string]string, used map[string]int, err error) {
	agents, used = map[string]string{}, map[string]int{}
	db := d.core.Read(ctx)
	rows, err := db.QueryContext(ctx, `SELECT id, actor FROM events WHERE actor_type = 'agent'
		AND (id LIKE 'plane-comment:%' OR id LIKE 'plane:%:created')`)
	if err != nil {
		return nil, nil, fmt.Errorf("the event rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var actor *string
		if err := rows.Scan(&id, &actor); err != nil {
			return nil, nil, fmt.Errorf("the event rows: %w", err)
		}
		if actor != nil {
			agents[id] = *actor
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("the event rows: %w", err)
	}
	keys, err := db.QueryContext(ctx, `SELECT item FROM events WHERE item IS NOT NULL
		UNION SELECT parent_item FROM events WHERE parent_item IS NOT NULL`)
	if err != nil {
		return nil, nil, fmt.Errorf("the event rows: %w", err)
	}
	defer func() { _ = keys.Close() }()
	for keys.Next() {
		var key string
		if err := keys.Scan(&key); err != nil {
			return nil, nil, fmt.Errorf("the event rows: %w", err)
		}
		count(used, key)
	}
	return agents, used, keys.Err()
}

// count keeps the highest number of each identifier of the keys.
func count(used map[string]int, key string) {
	identifier, number, ok := strings.Cut(strings.ToUpper(key), "-")
	if n, err := strconv.Atoi(number); ok && err == nil {
		used[identifier] = max(used[identifier], n)
	}
}

// moveProjects are the six projects that move from Plane.
var moveProjects = []string{"CAR", "FRITZ", "OVERSIRE", "SLING", "TOWERTAIL", "TREBI"}

// Load puts pulled projects into the ticket store of a home. It never calls Plane.
type Load struct {
	Projects        []string // identifiers
	Dir, Home, User string
	Real            bool
	In              io.Reader
	Terminal        bool // In is a terminal of a person
	Out             io.Writer
}

// Report tells what a load did.
type Report struct {
	Projects []ProjectCount
	Places   []string // the references that the load rewrote
	Notes    []string // what the user must accept
}

type ProjectCount struct {
	Key                                              string
	Items, Comments, Files, Epics, Relations, Linked int
}

func (r Report) print(out io.Writer) error {
	var b strings.Builder
	for _, p := range r.Projects {
		fmt.Fprintf(&b, "%s: %d items, %d comments, %d files, %d epics, %d relations, %d of them to a linked item\n",
			p.Key, p.Items, p.Comments, p.Files, p.Epics, p.Relations, p.Linked)
	}
	fmt.Fprintf(&b, "%d references rewritten\n", len(r.Places))
	for _, place := range r.Places {
		fmt.Fprintf(&b, "  %s\n", place)
	}
	fmt.Fprintf(&b, "%d notes\n", len(r.Notes))
	for _, note := range r.Notes {
		fmt.Fprintf(&b, "  %s\n", note)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// Run checks each condition before it writes. The same folders give the same store.
func (l *Load) Run(ctx context.Context) (report Report, err error) {
	home, err := openHome(l.Home)
	if err != nil {
		return report, err
	}
	switch {
	case home.real && !l.Real:
		return report, errors.New("this is the data of the installed daemon. Make a copy with plane-move copy, or use --real")
	case l.Real && !l.Terminal:
		return report, errors.New("--real needs a terminal. A person runs it")
	}
	raw, workspace, err := l.read()
	if err != nil {
		return report, err
	}
	if err := home.stopped(ctx); err != nil {
		return report, err
	}
	if l.Real {
		if err := l.confirm(raw); err != nil {
			return report, err
		}
	}
	data, err := openData(ctx, home.data)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, data.close()) }()

	old, schema, err := data.export(ctx)
	if err != nil {
		return report, err
	}
	c, err := l.converter(ctx, home, data, workspace, raw, old)
	if err != nil {
		return report, err
	}
	var ids []string
	for _, p := range raw {
		ids = append(ids, p.id)
	}
	moved := slices.Clone(ids)
	for _, r := range old["projects"] {
		id, _ := r["id"].(string)
		if !slices.Contains(ids, id) {
			moved = append(moved, id)
		} else if l.Real {
			return report, fmt.Errorf("the store has the project %v already: a second load drops each change of it", r["key"])
		}
	}
	rewrite := newRewriter(c.moved, moved)
	if err := openOrders(data.records, rewrite); err != nil {
		return report, err
	}
	others, err := l.otherProjects(ids)
	if err != nil {
		return report, err
	}
	places, err := references{home: home, records: data.records, drop: true}.plan(rewrite, others)
	if err != nil {
		return report, err
	}
	if err := places.unknown(workspace); err != nil {
		return report, err
	}

	if err := c.convert(); err != nil {
		return report, err
	}
	for _, path := range slices.Sorted(maps.Keys(c.blobs)) {
		if err := c.keep(ctx, data.tickets, path); err != nil {
			return report, err
		}
	}
	old.setUser(c.user)
	all := merge(old, c, ids)
	if err := data.replace(ctx, all, schema); err != nil {
		return report, err
	}
	if err := places.apply(ctx); err != nil {
		return report, fmt.Errorf("the tickets are loaded, but the rewrite of the references stopped: %w", err)
	}
	report.Places, report.Notes = places.places, append(c.notes, blockerCycles(all)...)
	for _, p := range raw {
		report.Projects = append(report.Projects, countProject(all, p))
	}
	return report, nil
}

// Check gives an error for what would stop the load: an open order, or a place with the old account that the load
// does not know. It writes nothing and reads a copy of the records, so the daemon can run.
func (l *Load) Check(ctx context.Context) (err error) {
	home, err := openHome(l.Home)
	if err != nil {
		return err
	}
	raw, workspace, err := l.read()
	if err != nil {
		return err
	}
	moved := movedItems{workspace: workspace, web: home.web(), keys: map[string]string{}, ids: map[string]string{}}
	var ids []string
	for _, p := range raw {
		ids = append(ids, p.id)
		for id, item := range p.items {
			moved.add(id, p.identifier+"-"+strconv.Itoa(item.Sequence))
		}
	}
	dir, err := os.MkdirTemp("", "plane-move-check-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	var records *fleet.Records
	snapshot := filepath.Join(dir, "store.db")
	if err := snapshotDatabase(ctx, filepath.Join(home.data, "store.db"), snapshot); err != nil {
		return err
	}
	if _, err := os.Stat(snapshot); err == nil {
		if records, err = fleet.Open(snapshot, webserver.RecordShapes(), time.Now); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, records.Close()) }()
	}
	rewrite := newRewriter(moved, ids)
	if err := openOrders(records, rewrite); err != nil {
		return err
	}
	others, err := l.otherProjects(ids)
	if err != nil {
		return err
	}
	places, err := references{home: home, records: records, drop: true}.plan(rewrite, others)
	if err != nil {
		return err
	}
	if err := places.unknown(workspace); err != nil {
		return err
	}
	_, err = fmt.Fprintf(l.Out, "No open order. The load knows each of the %d places that it rewrites.\n", len(places.places))
	return err
}

// read reads the pulls of the projects. All must be complete and of one workspace.
func (l *Load) read() ([]*rawProject, string, error) {
	var out []*rawProject
	workspace := ""
	for _, name := range l.Projects {
		name = strings.ToUpper(name)
		p, err := readProject(filepath.Join(l.Dir, name), name)
		if err != nil {
			return nil, "", err
		}
		if workspace != "" && workspace != p.workspace {
			return nil, "", fmt.Errorf("the pulls are of the workspaces %s and %s", workspace, p.workspace)
		}
		workspace = p.workspace
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, "", errors.New("give --project")
	}
	return out, workspace, nil
}

// confirm asks the person for the name of each project that moves for real.
func (l *Load) confirm(projects []*rawProject) error {
	in := bufio.NewScanner(l.In)
	for _, p := range projects {
		if _, err := fmt.Fprintf(l.Out, "This moves the tickets of %s into the real data. Type %s to go on: ",
			p.info.Name, p.identifier); err != nil {
			return err
		}
		if !in.Scan() || strings.TrimSpace(in.Text()) != p.identifier {
			return fmt.Errorf("the name is not %s. Nothing changed", p.identifier)
		}
	}
	return nil
}

// converter makes the converter with what the store, the daemon and the other pulls know.
func (l *Load) converter(ctx context.Context, home homeFolder, data *ticketData, workspace string, raw []*rawProject,
	old tables) (*converter, error) {
	c := &converter{workspace: workspace, projects: raw, elsewhere: map[string]foreignItem{}, people: map[string]string{},
		complete: map[string]bool{}, named: map[string]string{},
		moved: movedItems{workspace: workspace, web: home.web(), keys: map[string]string{}, ids: map[string]string{}}}
	var err error
	if c.agents, c.used, err = data.eventFacts(ctx); err != nil {
		return nil, err
	}
	if data.records != nil {
		marks, err := data.records.Records("read-marks")
		if err != nil {
			return nil, err
		}
		for key := range marks {
			count(c.used, key)
		}
	}
	// A file row that is there keeps its item, also when a later load brings a second one.
	c.owners = map[string]string{}
	for _, r := range old["files"] {
		id, _ := r["id"].(string)
		c.owners[id], _ = r["item_id"].(string)
	}
	keys := map[any]string{}
	for _, r := range old["projects"] {
		keys[r["id"]], _ = r["key"].(string)
	}
	for _, r := range old["items"] {
		id, _ := r["id"].(string)
		if number, ok := r["number"].(json.Number); ok {
			c.moved.add(id, keys[r["project_id"]]+"-"+number.String())
		}
	}
	for _, r := range old["epics"] {
		// The epics that this load replaces do not count, so that a second load gives the same numbers.
		if slices.ContainsFunc(raw, func(p *rawProject) bool { return p.id == r["project_id"] }) {
			continue
		}
		if n, ok := r["sort"].(json.Number); ok {
			sort, err := n.Int64()
			if err != nil {
				return nil, err
			}
			c.sortEnd = max(c.sortEnd, int(sort))
		}
	}
	if err := l.pulled(raw, func(p *rawProject) {
		c.complete[p.identifier] = p.complete
		for id, i := range p.items {
			c.elsewhere[id] = foreignItem{p.id, p.key(i)}
		}
	}); err != nil {
		return nil, err
	}
	for _, p := range raw {
		c.complete[p.identifier] = true // read takes no other pull
		for id, i := range p.items {
			c.moved.add(id, p.key(i))
		}
		for _, m := range p.members {
			c.people[string(m.ID)] = cmp.Or(m.name(), "unknown "+short(string(m.ID)))
		}
	}
	c.user, err = c.userID(l.User, old)
	return c, err
}

// pulled gives each project of the folder that has a pull and does not load now.
func (l *Load) pulled(loaded []*rawProject, keep func(*rawProject)) error {
	found, err := filepath.Glob(filepath.Join(l.Dir, "*", marked))
	if err != nil {
		return err
	}
	for _, path := range found {
		dir := filepath.Dir(path)
		if slices.ContainsFunc(loaded, func(p *rawProject) bool { return sameFolder(p.dir, dir) }) {
			continue
		}
		mark, err := loadMarker(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		p := &rawProject{dir: dir, identifier: mark.Project, id: mark.ProjectID, complete: mark.Complete}
		if err := p.readItems(); err != nil {
			return err
		}
		keep(p)
	}
	return nil
}

// otherProjects gives the ids of the projects of the workspace that do not move.
func (l *Load) otherProjects(moved []string) ([]string, error) {
	var out []string
	for _, name := range l.Projects {
		rows, err := pulledRows[projectInfo](filepath.Join(l.Dir, strings.ToUpper(name), "projects", "*.json"))
		if err != nil {
			return nil, err
		}
		for _, p := range rows {
			if id := string(p.ID); !slices.Contains(moved, id) && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// openOrders refuses a move while an order of a moved project can still start.
func openOrders(records *fleet.Records, r *rewriter) error {
	if records == nil {
		return nil
	}
	orders, err := records.Records("work-orders")
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(orders)) {
		order, err := decodeJSON(orders[id])
		if err != nil {
			return fmt.Errorf("work-orders/%s: %w", id, err)
		}
		if openOrder(order) && (r.holds(order) || r.namesProject(string(orders[id]))) {
			return fmt.Errorf("the work order %s is not done. Wait until it ends, or cancel it", id)
		}
	}
	return nil
}

// keep puts the bytes of one file of the pull into the store.
func (c *converter) keep(ctx context.Context, tickets *tracker.Store, path string) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	sha, _, err := tickets.PutBytes(ctx, f)
	if err == nil && sha != c.blobs[path] {
		err = fmt.Errorf("%s changed during the load", path)
	}
	return err
}

// merge gives the rows of the store with the loaded projects in place of their rows from before.
func merge(old tables, c *converter, loaded []string) tables {
	dropped := map[any]bool{} // the ids of the projects, items and epics that the new rows replace
	for _, id := range loaded {
		dropped[id] = true
	}
	for _, table := range []string{"items", "epics"} {
		for _, r := range old[table] {
			if dropped[r["project_id"]] {
				dropped[r["id"]] = true
			}
		}
	}
	kept := tables{}
	for table, rows := range old {
		for _, r := range rows {
			var gone bool
			switch table {
			case "people":
			case "projects":
				gone = dropped[r["id"]]
			case "statuses", "labels", "items", "epics":
				gone = dropped[r["project_id"]]
			case "epic_updates":
				gone = dropped[r["epic_id"]]
			case "origins":
				gone = r["item_id"] != "" && dropped[r["item_id"]] || dropped[r["old_id"]]
			default:
				gone = dropped[r["item_id"]]
			}
			if !gone {
				kept[table] = append(kept[table], r)
			}
		}
	}
	// A linked item that is here now is a built-in item.
	for n, r := range kept["relations"] {
		other, _ := r["other_item"].(string)
		if r["other_id"] == "" && r["other_account"] == planeVendor+":"+c.workspace && c.moved.keys[other] != "" {
			item, _ := r["item_id"].(string)
			kind, _ := r["kind"].(string)
			kept["relations"][n] = pairRow(item, kind, other, r["created_at"])
		}
	}
	unique := map[string][]string{
		"people": {"id"}, "relations": {"item_id", "kind", "other_id", "other_account", "other_item"},
		"files": {"id"}, "links": {"item_id", "url"}, "origins": {"kind", "vendor", "account", "old_id"},
		"item_people": {"item_id", "person_id"},
	}
	out := tables{}
	for _, table := range loadTables {
		rows := append(kept[table], c.out[table]...)
		columns, once := unique[table]
		seen := map[string]int{}
		for _, r := range rows {
			if !once {
				out[table] = append(out[table], r)
				continue
			}
			var key strings.Builder
			for _, column := range columns {
				fmt.Fprintf(&key, "%v\x00", r[column])
			}
			if n, ok := seen[key.String()]; !ok {
				seen[key.String()] = len(out[table])
				out[table] = append(out[table], r)
			} else if table == "people" {
				out[table][n]["name"] = r["name"] // Plane has the newer name
			}
		}
	}
	return out
}

func isUser(person row) bool { return fmt.Sprint(person["user"]) == "1" }

// setUser makes the person with id the user of the store. The rows of a different user go to this person.
func (t tables) setUser(id string) {
	if id == "" {
		return
	}
	replaced := map[any]bool{}
	var people []row
	for _, r := range t["people"] {
		switch {
		case r["id"] == id:
			r["user"] = 1
		case isUser(r):
			replaced[r["id"]] = true
			continue
		}
		people = append(people, r)
	}
	t["people"] = people
	for table, columns := range map[string][]string{"projects": {"lead", "default_assignee"}, "items": {"author", "updated_by"},
		"item_people": {"person_id"}, "comments": {"author"}, "epics": {"lead"}, "epic_updates": {"author"}} {
		for _, r := range t[table] {
			for _, column := range columns {
				if replaced[r[column]] {
					r[column] = id
				}
			}
		}
	}
}

// blockerCycles gives one note for each item that blocks itself through a chain. The store loads it as it is.
func blockerCycles(rows tables) []string {
	keys, blocks := map[string]string{}, map[string][]string{}
	projects := map[any]string{}
	for _, r := range rows["projects"] {
		projects[r["id"]], _ = r["key"].(string)
	}
	for _, r := range rows["items"] {
		id, _ := r["id"].(string)
		keys[id] = fmt.Sprintf("%s-%v", projects[r["project_id"]], r["number"])
	}
	for _, r := range rows["relations"] {
		from, _ := r["item_id"].(string)
		if to, _ := r["other_id"].(string); r["kind"] == tracker.Blocks && to != "" {
			blocks[from] = append(blocks[from], to)
		}
	}
	var notes []string
	done, path := map[string]bool{}, []string{}
	var visit func(id string)
	visit = func(id string) {
		if n := slices.Index(path, id); n >= 0 {
			var cycle []string
			for _, x := range path[n:] {
				cycle = append(cycle, keys[x])
			}
			notes = append(notes, "a cycle of blockers: "+strings.Join(cycle, ", "))
			return
		}
		if done[id] {
			return
		}
		path = append(path, id)
		for _, to := range blocks[id] {
			visit(to)
		}
		path, done[id] = path[:len(path)-1], true
	}
	for _, id := range slices.SortedFunc(maps.Keys(blocks), func(a, b string) int { return cmp.Compare(keys[a], keys[b]) }) {
		visit(id)
	}
	return notes
}

func countProject(rows tables, p *rawProject) ProjectCount {
	out := ProjectCount{Key: p.identifier}
	items := map[any]bool{}
	for _, r := range rows["items"] {
		if r["project_id"] == p.id {
			items[r["id"]] = true
		}
	}
	out.Items = len(items)
	for _, r := range rows["epics"] {
		if r["project_id"] == p.id {
			out.Epics++
		}
	}
	for _, r := range rows["comments"] {
		if items[r["item_id"]] {
			out.Comments++
		}
	}
	for _, r := range rows["files"] {
		if items[r["item_id"]] {
			out.Files++
		}
	}
	for _, r := range rows["relations"] {
		if items[r["item_id"]] || items[r["other_id"]] {
			out.Relations++
			if r["other_id"] == "" {
				out.Linked++
			}
		}
	}
	return out
}
