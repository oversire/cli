package main

import (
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
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/settings"
)

// The places that hold an item id or a project id, and that the load rewrites. Each other place that names a moved
// project with the old account stops the load.
var (
	rewrittenCollections = []string{"item-areas", "pins", "memory", "suggestions", "changed-paths", "queue-lane-state",
		"area-catalog", "area-candidates", "planner-settings", "queue-lanes", "queue-autopilot", "queue-autopilot-items",
		"ai-outputs"}
	rewrittenFiles = []string{"automation/*.json", "groom/*.jsonl", "snaps/*/basket.json", "sessions.json",
		"runbooks/*.json", "usage-state.json"}
	// Folders of the data folder with no record of the daemon: transcripts, caches, logs and the bytes of files.
	skippedDirs = []string{"visor", "tickets", "files", "spool", "provider", "verify", "testmaps", "worker-sessions", "store",
		"drafts", "pagedata", "portable", "inbox", "logs", "old"}
	// catalog.json is a copy that the daemon makes again, orders.json is the history of the done orders, and the
	// vendor accounts stay until the end of the watch.
	skippedFiles = []string{"catalog.json", "orders.json", "vendor-accounts.json", "poll-cursors.json", "records.v1.json"}
)

// relationsFile is a cache by item key. The records of moved items go out of it.
const relationsFile = "relations.json"

// rewriter changes the references of the moved projects from the Plane account to the built-in account.
type rewriter struct {
	moved    movedItems
	projects []string // the ids of the moved projects
	storeKey *regexp.Regexp
	itemURL  *regexp.Regexp
}

func newRewriter(moved movedItems, projects []string) *rewriter {
	quoted := make([]string, len(projects))
	for i, p := range projects {
		quoted[i] = regexp.QuoteMeta(p)
	}
	return &rewriter{moved: moved, projects: projects,
		storeKey: regexp.MustCompile(`\b(plane:)?` + regexp.QuoteMeta(moved.workspace) + `/(` + strings.Join(quoted, "|") + `)`),
		itemURL:  regexp.MustCompile(`^` + moved.planeURL() + `$`)}
}

// text rewrites the store keys in a string, and a string that is the address of a moved item.
func (r *rewriter) text(s string) string {
	if part := r.itemURL.FindStringSubmatch(s); part != nil {
		if key := r.moved.key(part[1], part[2]); key != "" {
			return r.moved.link(key)
		}
	}
	return r.storeKey.ReplaceAllStringFunc(s, func(found string) string {
		part := r.storeKey.FindStringSubmatch(found)
		if part[1] != "" {
			return builtinAccount + "/" + part[2]
		}
		return builtinID + "/" + part[2]
	})
}

// isProject tells if m is the ref of a moved project at Plane.
func (r *rewriter) isProject(m map[string]any) bool {
	account, ok := m["account"].(map[string]any)
	id, _ := m["id"].(string)
	return ok && account["provider"] == planeVendor && account["id"] == r.moved.workspace && slices.Contains(r.projects, id)
}

// value gives a copy of v with the references rewritten.
func (r *rewriter) value(v any) any {
	switch v := v.(type) {
	case string:
		return r.text(v)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = r.value(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[r.text(k)] = r.value(x)
		}
		if r.isProject(v) {
			out["account"] = map[string]any{"provider": builtinProvider, "id": builtinID}
		}
		// The ref of an item has its address.
		if project, ok := v["project"].(map[string]any); ok && r.isProject(project) {
			id, _ := v["id"].(string)
			if key := r.moved.keys[id]; key != "" && v["url"] != nil {
				out["url"] = r.moved.link(key)
			}
		}
		return out
	}
	return v
}

// holds tells if v still names a moved project with the old account.
func (r *rewriter) holds(v any) bool {
	switch v := v.(type) {
	case string:
		return r.storeKey.MatchString(v)
	case []any:
		return slices.ContainsFunc(v, r.holds)
	case map[string]any:
		account, project := false, false
		for k, x := range v {
			if r.storeKey.MatchString(k) || r.holds(x) {
				return true
			}
			account = account || r.oldAccount(x)
			project = project || r.namesProject(x)
		}
		return account && project
	}
	return false
}

func (r *rewriter) oldAccount(v any) bool {
	switch v := v.(type) {
	case string:
		return v == r.moved.workspace || v == planeVendor+":"+r.moved.workspace
	case map[string]any:
		return v["id"] == r.moved.workspace && (v["provider"] == nil || v["provider"] == planeVendor)
	}
	return false
}

func (r *rewriter) namesProject(v any) bool {
	switch v := v.(type) {
	case string:
		return slices.ContainsFunc(r.projects, func(p string) bool { return strings.Contains(v, p) })
	case []any:
		return slices.ContainsFunc(v, func(x any) bool { s, ok := x.(string); return ok && r.namesProject(s) })
	}
	return false
}

func decodeJSON(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}

func encodeJSON(v any, indent string) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	err := e.Encode(v)
	return b.Bytes(), err
}

// document rewrites one JSON file, or each line of a file of JSON lines. A part with no change keeps its bytes.
func (r *rewriter) document(name string, data []byte) (out []byte, values []any, err error) {
	parts, indent := [][]byte{data}, "  "
	if strings.HasSuffix(name, ".jsonl") {
		parts, indent = bytes.SplitAfter(data, []byte("\n")), ""
	}
	for _, part := range parts {
		if len(bytes.TrimSpace(part)) == 0 {
			out = append(out, part...)
			continue
		}
		old, err := decodeJSON(part)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		changed := r.value(old)
		values = append(values, changed)
		if reflect.DeepEqual(old, changed) {
			out = append(out, part...)
			continue
		}
		line, err := encodeJSON(changed, indent)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, line...)
	}
	return out, values, nil
}

// relationsCache drops the records of moved items, and of the items that relate to them. It also drops a record that
// names a moved project: Plane can have an item that the pull does not have.
func (r *rewriter) relationsCache(data []byte) ([]byte, []any, error) {
	found, err := decodeJSON(data)
	records, ok := found.(map[string]any)
	if err != nil || !ok {
		return nil, nil, cmp.Or(err, errors.New(relationsFile+" is not an object"))
	}
	moved := func(key string) bool { return r.moved.ids[strings.ToUpper(key)] != "" }
	n := len(records)
	maps.DeleteFunc(records, func(key string, record any) bool {
		if moved(key) || r.holds(record) {
			return true
		}
		m, _ := record.(map[string]any)
		relations, _ := m["relations"].([]any)
		return slices.ContainsFunc(relations, func(x any) bool {
			relation, _ := x.(map[string]any)
			item, _ := relation["item"].(map[string]any)
			other, _ := item["key"].(string)
			return moved(other)
		})
	})
	if len(records) == n {
		return data, []any{records}, nil
	}
	out, err := encodeJSON(records, "  ")
	return out, []any{records}, err
}

// projectSettings rewrites the value of the settings section "projects". others are the projects of the workspace
// that do not move: they stay tracked when "allOf" loses the workspace.
func (r *rewriter) projectSettings(value map[string]any, others []string) map[string]any {
	out := r.value(value).(map[string]any)
	all, _ := out["allOf"].([]any)
	if !slices.Contains(all, any(r.moved.workspace)) {
		return out
	}
	out["allOf"] = slices.DeleteFunc(all, func(x any) bool { return x == r.moved.workspace })
	picked, _ := out["picked"].([]any)
	add := func(key string) {
		if !slices.Contains(picked, any(key)) {
			picked = append(picked, key)
		}
	}
	for _, p := range r.projects {
		add(builtinID + "/" + p)
	}
	for _, p := range others {
		add(r.moved.workspace + "/" + p)
	}
	out["picked"] = picked
	return out
}

// references are the places of one daemon home that name items and projects.
type references struct {
	home    homeFolder
	records *fleet.Records // nil when the daemon never made it
	drop    bool           // the records of moved items go out of the relations cache
}

// plan is the rewrite of one home, and the places that it cannot rewrite.
type plan struct {
	places []string // the records and files that change
	left   []string // the places that still name a moved project with the old account
	writes []func(context.Context) error
}

// plan reads each place and writes nothing.
func (f references) plan(r *rewriter, others []string) (plan, error) {
	var p plan
	if err := f.planRecords(r, &p); err != nil {
		return p, err
	}
	if err := f.planSettings(r, others, &p); err != nil {
		return p, err
	}
	err := f.planFiles(r, &p)
	slices.Sort(p.places)
	slices.Sort(p.left)
	return p, err
}

func (f references) planRecords(r *rewriter, p *plan) error {
	if f.records == nil {
		return nil
	}
	device := func() string { return f.home.cfg.Machine() }
	for _, name := range fleet.Synced() {
		records, err := f.records.Records(name)
		if err != nil {
			return err
		}
		collection := fleet.NewCollection[json.RawMessage](f.records, name, device)
		for _, id := range slices.Sorted(maps.Keys(records)) {
			old, err := decodeJSON(records[id])
			if err != nil {
				return fmt.Errorf("%s/%s: %w", name, id, err)
			}
			// Only the hub writes the work orders. A done one is history.
			if name == "work-orders" && !openOrder(old) {
				continue
			}
			newID, changed := id, old
			if slices.Contains(rewrittenCollections, name) {
				newID, changed = r.text(id), r.value(old)
			}
			if r.holds(map[string]any{newID: changed}) {
				p.left = append(p.left, "record "+name+"/"+id)
			}
			if newID == id && reflect.DeepEqual(old, changed) {
				continue
			}
			data, err := encodeJSON(changed, "")
			if err != nil {
				return fmt.Errorf("%s/%s: %w", name, id, err)
			}
			p.places = append(p.places, "record "+name+"/"+id)
			p.writes = append(p.writes, func(context.Context) error {
				if err := collection.Put(newID, data); err != nil {
					return fmt.Errorf("write %s/%s: %w", name, newID, err)
				}
				if newID == id {
					return nil
				}
				if err := collection.Delete(id); err != nil {
					return fmt.Errorf("delete %s/%s: %w", name, id, err)
				}
				return nil
			})
		}
	}
	return nil
}

type noRows struct{}

// Add writes no row: the load makes no event.
func (noRows) Add(context.Context, event.Draft) {}

func (f references) planSettings(r *rewriter, others []string, p *plan) error {
	path := f.home.paths.Settings()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	doc, err := decodeJSON(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	root, _ := doc.(map[string]any)
	sections, _ := root["sections"].(map[string]any)
	entry, _ := sections[string(settings.Projects)].(map[string]any)
	value, ok := entry["value"].(map[string]any)
	changed := false
	if ok {
		next := r.projectSettings(value, others)
		changed, entry["value"] = !reflect.DeepEqual(value, next), next
	}
	if r.holds(doc) {
		p.left = append(p.left, "settings")
	}
	if !changed {
		return nil
	}
	book, err := settings.Open(settings.Options{Path: path, Machine: f.home.cfg.Machine(), Rows: noRows{}})
	if err != nil {
		return err
	}
	p.places = append(p.places, "settings projects")
	p.writes = append(p.writes, func(ctx context.Context) error {
		who := event.Actor{Type: event.ActorHuman, Name: "plane-move", Via: "cli", Machine: f.home.cfg.Machine()}
		_, err := book.Edit(ctx, who, settings.Projects, func(value map[string]any) error {
			next := r.projectSettings(value, others)
			clear(value)
			maps.Copy(value, next)
			return nil
		})
		return err
	})
	return nil
}

// files gives the JSON files of the daemon: the top of the config folder, and the records of the data folder.
func (f references) files() ([]string, error) {
	var out []string
	keep := func(path string) {
		ext := filepath.Ext(path)
		if (ext == ".json" || ext == ".jsonl") && !slices.Contains(skippedFiles, filepath.Base(path)) &&
			path != f.home.paths.Settings() {
			out = append(out, path)
		}
	}
	top, err := os.ReadDir(f.home.paths.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range top {
		if e.Type().IsRegular() {
			keep(filepath.Join(f.home.paths.Dir, e.Name()))
		}
	}
	err = filepath.WalkDir(f.home.data, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != f.home.data && slices.Contains(skippedDirs, d.Name()):
			return fs.SkipDir
		case d.Type().IsRegular() && filepath.Dir(path) != f.home.paths.Dir:
			keep(path)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return out, err
}

func (f references) planFiles(r *rewriter, p *plan) error {
	paths, err := f.files()
	if err != nil {
		return err
	}
	for _, path := range paths {
		rel, err := filepath.Rel(f.home.data, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var out []byte
		var values []any
		switch {
		case rel == relationsFile && f.drop:
			out, values, err = r.relationsCache(data)
		case slices.ContainsFunc(rewrittenFiles, func(pattern string) bool { ok, _ := filepath.Match(pattern, rel); return ok }):
			out, values, err = r.document(rel, data)
		default:
			// A file that the load does not rewrite is only searched. A file that is no JSON has no reference.
			if r.storeKey.Match(data) || r.holdsDocument(rel, data) {
				p.left = append(p.left, "file "+path)
			}
			continue
		}
		if err != nil {
			return err
		}
		if slices.ContainsFunc(values, r.holds) {
			p.left = append(p.left, "file "+path)
		}
		if bytes.Equal(out, data) {
			continue
		}
		p.places = append(p.places, "file "+rel)
		p.writes = append(p.writes, func(context.Context) error { return config.WriteFile(path, out, 0o600) })
	}
	return nil
}

func (r *rewriter) holdsDocument(name string, data []byte) bool {
	parts := [][]byte{data}
	if strings.HasSuffix(name, ".jsonl") {
		parts = bytes.Split(data, []byte("\n"))
	}
	return slices.ContainsFunc(parts, func(part []byte) bool {
		v, err := decodeJSON(part)
		return err == nil && r.holds(v)
	})
}

// unknown is the error for the places with the old account that the load does not rewrite.
func (p plan) unknown(workspace string) error {
	if len(p.left) == 0 {
		return nil
	}
	return fmt.Errorf("%d places name a moved project with the account %s, and the load does not know them:\n  %s",
		len(p.left), workspace, strings.Join(p.left, "\n  "))
}

// apply writes the rewrite.
func (p plan) apply(ctx context.Context) error {
	for _, write := range p.writes {
		if err := write(ctx); err != nil {
			return err
		}
	}
	return nil
}

// openOrder tells if a work order is not done and can still start.
func openOrder(record any) bool {
	m, _ := record.(map[string]any)
	switch orders.State(fmt.Sprint(m["state"])) {
	case orders.StateHeld, orders.StateQueued, orders.StateSent, orders.StateAcked:
		return true
	}
	return false
}

// Refs searches a home for places that name a moved project with the old account. It writes nothing.
type Refs struct {
	Home string
	Out  io.Writer
}

func (c *Refs) Run(ctx context.Context) (err error) {
	home, err := openHome(c.Home)
	if err != nil {
		return err
	}
	if err := home.stopped(ctx); err != nil {
		return err
	}
	data, err := openData(ctx, home.data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, data.close()) }()
	rows, _, err := data.export(ctx)
	if err != nil {
		return err
	}
	moved := movedItems{web: home.web(), keys: map[string]string{}, ids: map[string]string{}}
	var projects []string
	for _, o := range rows["origins"] {
		if o["kind"] == "project" && o["vendor"] == planeVendor {
			id, _ := o["old_id"].(string)
			moved.workspace, _ = o["account"].(string)
			projects = append(projects, id)
		}
	}
	if len(projects) == 0 {
		return errors.New("the store has no project that moved from Plane")
	}
	found, err := references{home: home, records: data.records}.plan(newRewriter(moved, projects), nil)
	if err != nil {
		return err
	}
	places := slices.Compact(slices.Sorted(slices.Values(append(found.places, found.left...))))
	for _, place := range places {
		if _, err := fmt.Fprintln(c.Out, place); err != nil {
			return err
		}
	}
	if len(places) > 0 {
		return fmt.Errorf("%d places name a moved project with the account %s", len(places), moved.workspace)
	}
	_, err = fmt.Fprintln(c.Out, "no place names a moved project with the old account")
	return err
}
