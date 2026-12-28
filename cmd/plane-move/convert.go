package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
)

// The rows of the ticket store, by table, in the form of the lines of tracker.Store.Export.
type (
	row    = map[string]any
	tables map[string][]row
)

const (
	planeVendor = "plane"
	planeWeb    = "https://app.plane.so"
	maxBytes    = 100 << 20 // the largest file of the store
)

var (
	// Plane names the language on <code>, and Markdown reads it from <pre>.
	codeLanguageRE    = regexp.MustCompile(`<pre(?:\s[^>]*)?><code class="(language-[A-Za-z0-9_+#-]+)"[^>]*>`)
	markdownPictureRE = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)\)`)
	// A code block of Markdown. With a backtick after its first run, a line is inline code.
	codeRE = regexp.MustCompile("(?ms)^[> \t]*```+[^`\n]*$.*?(?:^[> \t]*```[ \t]*$|\\z)")
	// The marker lines of the block that OverSire writes into a description.
	blockMarkers = [][2]string{
		{"OverSire block ▾", "OverSire block ▴"},
		{"Cat Eye block ▾", "Cat Eye block ▴"},
	}
	epicStates = map[string]provider.EpicState{
		"planned": provider.EpicPlanned, "in-progress": provider.EpicActive, "paused": provider.EpicPaused,
		"completed": provider.EpicDone, "cancelled": provider.EpicCanceled,
	}
	// lostKinds are kinds of Plane that the store does not have. The second name is the relation as the other item has it.
	lostKinds = [][2]string{{"start_before", "start_after"}, {"finish_before", "finish_after"}, {"implements", "implemented_by"}}
	// relationKinds are those that the store has.
	relationKinds = []struct{ plane, kind string }{
		{"blocked_by", tracker.BlockedBy}, {"blocking", tracker.Blocks},
		{"duplicate", tracker.Duplicate}, {"relates_to", tracker.RelatesTo},
	}
	// activityKinds are the names of the fields in the history.
	activityKinds = map[string]string{
		"state": "Status", "priority": "Priority", "name": "Title", "labels": "Labels", "target_date": "Due",
		"start_date": "Start", "assignees": "Assignees", "parent": "Parent", "description": "Description",
	}
)

// movedItems are the items that are in the built-in store after the load.
type movedItems struct {
	workspace, web string
	keys           map[string]string // id to key
	ids            map[string]string // key to id
}

func (m movedItems) add(id, key string) { m.keys[id], m.ids[key] = key, id }

func (m movedItems) link(key string) string { return m.web + "/ui/item/" + key }

// planeURL matches an address of an item at Plane: by its key, or by its id.
func (m movedItems) planeURL() string {
	return regexp.QuoteMeta(planeWeb+"/"+m.workspace+"/") + `(?:browse/([A-Za-z][A-Za-z0-9]*-[0-9]+)|` +
		`projects/[0-9a-fA-F-]{36}/(?:issues|work-items|intake-issues)/([0-9a-fA-F-]{36}))/?`
}

// key gives the key of a moved item of the two parts that planeURL found.
func (m movedItems) key(key, id string) string {
	if _, ok := m.ids[strings.ToUpper(key)]; ok {
		return strings.ToUpper(key)
	}
	return m.keys[id]
}

// links gives the text with the addresses of moved items as links to their pages in OverSire.
func (m movedItems) links(text string) string {
	if !strings.Contains(text, planeWeb) {
		return text
	}
	var code []string
	hide := func(found string) string { // the text of code stays as it is
		code = append(code, "\x00"+strconv.Itoa(len(code))+"\x00", found)
		return code[len(code)-2]
	}
	lines := strings.Split(codeRE.ReplaceAllStringFunc(text, hide), "\n")
	for i, line := range lines {
		lines[i] = plane.ReplaceCode(line, func(span, _ string) string { return hide(span) })
	}
	text = strings.Join(lines, "\n")
	named := regexp.MustCompile(`\[([^\]]*)\]\(` + m.planeURL() + `\)`)
	text = named.ReplaceAllStringFunc(text, func(found string) string {
		part := named.FindStringSubmatch(found)
		key := m.key(part[2], part[3])
		if key == "" {
			return found
		}
		label := part[1]
		if label == "" || strings.HasPrefix(label, planeWeb) {
			label = key
		}
		return "[" + label + "](" + m.link(key) + ")"
	})
	// An address in a link that stays has "](" before it.
	bare := regexp.MustCompile(`(\]\()?` + m.planeURL())
	text = bare.ReplaceAllStringFunc(text, func(found string) string {
		part := bare.FindStringSubmatch(found)
		key := m.key(part[2], part[3])
		if key == "" || part[1] != "" {
			return found
		}
		return "[" + key + "](" + m.link(key) + ")"
	})
	return strings.NewReplacer(code...).Replace(text)
}

// converter turns the pulled projects into rows.
type converter struct {
	workspace string
	moved     movedItems
	agents    map[string]string // the event id of an item or a comment, to the agent name
	used      map[string]int    // by identifier, the highest number of the events and the read marks
	elsewhere map[string]foreignItem
	complete  map[string]bool   // the identifiers of the projects with a complete pull
	named     map[string]string // an item id to its key, as the history of an item tells it
	people    map[string]string // id to name
	user      string            // the id of the person that is the user of the store
	projects  []*rawProject

	out     tables
	blobs   map[string]string // the file of the pull, to its hash
	files   map[string]bool   // the ids of the file rows
	owners  map[string]string // the item of the file row of an asset, by asset id
	notes   []string
	sortEnd int // the last sort number of the epics
}

// userID gives the member that is the user of the store: the one with this name, else the user that the store has, else
// the one person. It gives "" when no member is a person.
func (c *converter) userID(name string, old tables) (string, error) {
	members := map[string]memberRow{}
	for _, p := range c.projects {
		for _, m := range p.members {
			members[string(m.ID)] = m
		}
	}
	var persons []string
	for _, id := range slices.Sorted(maps.Keys(members)) {
		m := members[id]
		if name != "" && slices.ContainsFunc([]string{id, m.DisplayName, m.name(), m.Email},
			func(v string) bool { return strings.EqualFold(name, v) }) {
			return id, nil
		}
		if !m.Bot {
			persons = append(persons, id)
		}
	}
	if name != "" {
		return "", fmt.Errorf("no member of the projects is %q", name)
	}
	for _, r := range old["people"] {
		if id, _ := r["id"].(string); isUser(r) && slices.Contains(persons, id) {
			return id, nil
		}
	}
	switch len(persons) {
	case 0:
		return "", nil
	case 1:
		return persons[0], nil
	}
	return "", errors.New("the projects have more than one person: give --user with a name or an address")
}

// foreignItem is an item of a pulled project that does not move now.
type foreignItem struct{ project, key string }

func (c *converter) note(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

func (c *converter) add(table string, r row) { c.out[table] = append(c.out[table], r) }

func (c *converter) origin(kind, id, key, url, item string) {
	c.add("origins", row{"kind": kind, "vendor": planeVendor, "account": c.workspace, "old_id": id, "old_key": key,
		"url": url, "item_id": item})
}

func (c *converter) person(id string) string {
	if id == "" {
		return ""
	}
	if _, ok := c.people[id]; !ok {
		c.people[id] = "unknown " + short(id)
	}
	return id
}

func short(id string) string { return id[:min(len(id), 8)] }

func millisOf(times ...string) int64 {
	for _, s := range times {
		if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return at.UnixMilli()
		}
	}
	return 0
}

// convert makes the rows of all projects. The same folders and the same store give the same rows.
func (c *converter) convert() error {
	c.out, c.blobs, c.files = tables{}, map[string]string{}, map[string]bool{}
	for _, p := range c.projects {
		if err := c.project(p); err != nil {
			return fmt.Errorf("%s: %w", p.identifier, err)
		}
	}
	c.relations()
	for _, id := range slices.Sorted(maps.Keys(c.people)) {
		user := 0
		if id == c.user {
			user = 1
		}
		c.add("people", row{"id": id, "name": c.people[id], "user": user})
	}
	return nil
}

func (c *converter) project(p *rawProject) error {
	info := p.info
	description := info.Description
	if description == "" {
		description = plane.Markdown(info.DescriptionHTML, c.name)
	}
	next := max(c.used[p.identifier], p.highest)
	c.add("projects", row{"id": p.id, "account": builtinAccount, "key": p.identifier, "old_keys": "[]",
		"name": cmp.Or(info.Name, p.identifier), "description": description, "next_number": next + 1,
		"lead": c.person(string(info.Lead)), "default_assignee": c.person(string(info.DefaultAssignee)), "logo": info.logo(),
		"features": "{}", "change_seq": 0, "archived_at": millisOf(info.ArchivedAt),
		"created_at": millisOf(info.CreatedAt), "updated_at": millisOf(info.UpdatedAt, info.CreatedAt)})
	c.origin("project", p.id, p.identifier, planeWeb+"/"+c.workspace+"/projects/"+p.id+"/", "")

	statuses := map[string]bool{}
	var first, backlog string
	slices.SortStableFunc(p.states, func(a, b stateRow) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for _, s := range p.states {
		switch s.Group {
		case tracker.GroupBacklog, tracker.GroupUnstarted, tracker.GroupStarted, tracker.GroupCompleted, tracker.GroupCancelled:
		default:
			continue // the intake state of Plane
		}
		c.add("statuses", row{"id": string(s.ID), "project_id": p.id, "name": s.Name, "color": s.Color, "grp": s.Group,
			"sort": len(statuses)})
		statuses[string(s.ID)] = true
		first = cmp.Or(first, string(s.ID))
		if s.Group == tracker.GroupBacklog {
			backlog = cmp.Or(backlog, string(s.ID))
		}
	}
	labels := map[string]bool{}
	for _, l := range p.labels {
		c.add("labels", row{"id": string(l.ID), "project_id": p.id, "name": l.Name, "color": l.Color})
		labels[string(l.ID)] = true
	}

	ids := slices.SortedFunc(maps.Keys(p.items), func(a, b string) int {
		return cmp.Or(cmp.Compare(p.items[a].Sequence, p.items[b].Sequence), cmp.Compare(a, b))
	})
	for _, id := range ids {
		if err := c.item(p, p.items[id], statuses, labels, cmp.Or(backlog, first)); err != nil {
			return fmt.Errorf("%s: %w", p.key(p.items[id]), err)
		}
	}
	c.epics(p)
	return nil
}

// name is the name of a mentioned user.
func (c *converter) name(id string) string { return c.people[id] }

// fileID is the id of the file row of an asset on an item. A row has one item, so each other item that shows the asset
// gets a row of its own.
func (c *converter) fileID(asset, item string) string {
	if owner := c.owners[asset]; owner != "" && owner != item {
		return ownRow(asset, item)
	}
	c.owners[asset] = item
	return asset
}

// ownRow is the id of a second file row of an asset. It does not change.
func ownRow(asset, item string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("plane-move/file/"+asset+"/"+item)).String()
}

// text is the Markdown of a body or a comment of an item, and the asset ids of its pictures.
func (c *converter) text(item, html string) (string, []string) {
	var pictures []string
	html = codeLanguageRE.ReplaceAllString(html, `<pre class="$1"><code>`)
	out := markdownPictureRE.ReplaceAllStringFunc(plane.Markdown(html, c.name), func(found string) string {
		part := markdownPictureRE.FindStringSubmatch(found)
		asset := assetRE.FindStringSubmatch(part[2])
		if asset == nil {
			return found
		}
		pictures = append(pictures, asset[1])
		return "![" + part[1] + "](" + c.fileID(asset[1], item) + ")"
	})
	return c.moved.links(out), pictures
}

// withoutBlock removes the block of OverSire from the raw HTML: the store has no such block.
func (c *converter) withoutBlock(key, html string) string {
	for _, marker := range blockMarkers {
		for {
			at := strings.Index(html, marker[0])
			if at < 0 {
				break
			}
			open := strings.LastIndex(html[:at], "<p")
			end := strings.Index(html[at:], marker[1])
			shut := -1
			if end >= 0 {
				shut = strings.Index(html[at+end:], "</p>")
			}
			if open < 0 || shut < 0 {
				c.note("%s: the OverSire block has no end, so it stays in the description", key)
				break
			}
			html = html[:open] + html[at+end+shut+len("</p>"):]
		}
	}
	return html
}

func (c *converter) item(p *rawProject, i *itemRow, statuses, labels map[string]bool, backlog string) error {
	id, key := string(i.ID), p.key(i)
	html := ""
	if i.HTML != nil {
		html = *i.HTML
	} else {
		c.note("%s: the pull has no description", key)
	}
	body, pictures := c.text(id, c.withoutBlock(key, html))

	status := string(i.State)
	in, isIntake := p.intake[id]
	if !statuses[status] {
		if !isIntake || in.code() == intakeAccepted {
			c.note("%s: the state is not known, so it takes the first backlog state", key)
		}
		status = backlog
	}
	triage, snoozed, duplicate := "", int64(0), ""
	if isIntake {
		triage = in.triage()
		if triage == "snoozed" {
			snoozed = millisOf(in.SnoozedTill)
		}
		if triage == "duplicate" {
			if other := string(in.DuplicateTo); c.moved.keys[other] != "" {
				duplicate = other
			} else {
				c.note("%s: the item that it duplicates is not in this load, so the duplicate has no target", key)
			}
		}
		c.origin("intake", string(cmp.Or(in.IntakeID, i.ID)), key, c.itemURL(key), id)
	}

	parent := string(i.Parent)
	switch {
	case parent == "":
	case p.items[parent] != nil:
	case c.moved.keys[parent] != "" || c.elsewhere[parent].key != "":
		c.note("%s: the parent %s is of another project, so it is a related item", key,
			cmp.Or(c.moved.keys[parent], c.elsewhere[parent].key))
		p.relations = append(p.relations, relation{id, tracker.RelatesTo, parent, millisOf(i.CreatedAt)})
		parent = ""
	default:
		c.note("%s: the parent %s is not in a pull", key, short(parent))
		parent = ""
	}

	author := c.person(string(i.CreatedBy))
	created := millisOf(i.CreatedAt)
	updated := cmp.Or(millisOf(i.UpdatedAt), created)
	priority := i.Priority
	if priority == "none" {
		priority = ""
	}
	c.add("items", row{"id": id, "project_id": p.id, "number": i.Sequence,
		"title": cmp.Or(strings.TrimSpace(i.Name), "Untitled"), "body": body, "status_id": status, "priority": priority,
		"estimate": "", "start_day": i.StartDate, "due_day": i.TargetDate, "parent_id": parent, "triage": triage,
		"snoozed_until": snoozed, "duplicate_of": duplicate, "revision": 1, "text_revision": 1, "text_by": "", "text_at": 0,
		"author": author, "author_agent": c.agents[planeVendor+":"+id+":created"],
		"updated_by": cmp.Or(c.person(string(i.UpdatedBy)), author), "updated_agent": "", "created_at": created,
		"updated_at": updated, "activity_at": max(updated, millisOf(i.ActivityAt)), "archived_at": millisOf(i.ArchivedAt),
		"deleted_at": 0})
	c.origin("item", id, key, c.itemURL(key), id)
	seen := map[string]bool{}
	for _, l := range i.Labels {
		if labels[string(l)] && !seen[string(l)] {
			c.add("item_labels", row{"item_id": id, "label_id": string(l)})
			seen[string(l)] = true
		}
	}
	for _, a := range i.Assignees {
		if a != "" && !seen[string(a)] {
			c.add("item_people", row{"item_id": id, "person_id": c.person(string(a))})
			seen[string(a)] = true
		}
	}
	return c.details(p, i, pictures)
}

func (c *converter) itemURL(key string) string {
	return planeWeb + "/" + c.workspace + "/browse/" + key + "/"
}

// details makes the rows of the comments, links, files, relations and activities of one item.
func (c *converter) details(p *rawProject, i *itemRow, pictures []string) error {
	id, key := string(i.ID), p.key(i)
	comments, err := detailRows[commentRow](p, id, "comments")
	if err != nil {
		return err
	}
	slices.SortStableFunc(comments, func(a, b commentRow) int { return cmp.Compare(millisOf(a.CreatedAt), millisOf(b.CreatedAt)) })
	for _, m := range comments {
		if m.DeletedAt != "" {
			continue
		}
		body, more := c.text(id, m.HTML)
		pictures = append(pictures, more...)
		c.add("comments", row{"id": string(m.ID), "item_id": id, "body": body,
			"author": c.person(string(cmp.Or(m.Actor, m.CreatedBy))), "agent": c.agents[planeVendor+"-comment:"+string(m.ID)],
			"created_at": millisOf(m.CreatedAt), "edited_at": millisOf(m.EditedAt), "deleted_at": 0})
		c.origin("comment", string(m.ID), key, c.itemURL(key), id)
	}

	links, err := detailRows[linkRow](p, id, "links")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, l := range links {
		if l.URL == "" || seen[l.URL] {
			continue
		}
		seen[l.URL] = true
		c.add("links", row{"id": string(l.ID), "item_id": id, "url": l.URL, "title": l.Title})
		c.origin("link", string(l.ID), key, l.URL, id)
	}

	attachments, err := detailRows[attachmentRow](p, id, "attachments")
	if err != nil {
		return err
	}
	slices.SortStableFunc(attachments, func(a, b attachmentRow) int {
		return cmp.Or(cmp.Compare(millisOf(a.CreatedAt), millisOf(b.CreatedAt)), cmp.Compare(a.ID, b.ID))
	})
	for _, a := range attachments {
		if a.Uploaded != nil && !*a.Uploaded || a.DeletedAt != "" {
			continue
		}
		err := c.file(p, key, a.ID, row{"item_id": id, "name": cmp.Or(a.Name, a.Attributes.Name),
			"mime": cmp.Or(a.ContentType, a.Attributes.Type), "inline": 0, "created_at": millisOf(a.CreatedAt)})
		if err != nil {
			return err
		}
	}
	for _, asset := range pictures {
		err := c.file(p, key, asset, row{"item_id": id, "name": "", "mime": "", "inline": 1,
			"created_at": millisOf(i.CreatedAt)})
		if err != nil {
			return err
		}
	}

	if err := p.readRelations(id, millisOf(i.CreatedAt)); err != nil {
		return err
	}
	return c.history(p, id)
}

// file adds the row of one file of an item, when the pull has its bytes. Two texts of an item share the row.
func (c *converter) file(p *rawProject, key, asset string, r row) error {
	item := r["item_id"].(string)
	id := c.fileID(asset, item)
	if c.files[id] || !idRE.MatchString(asset) {
		return nil
	}
	path := filepath.Join(p.dir, "files", asset)
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		c.note("%s: the pull has no bytes of the file %s", key, short(asset))
		return nil
	} else if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // it only reads
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	h := sha256.New()
	_, _ = h.Write(head[:n]) // a hash does not fail
	rest, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	size := int64(n) + rest
	if size > maxBytes {
		c.note("%s: the file %s is larger than 100 MB, so it does not move", key, short(asset))
		return nil
	}
	sniffed, _, _ := strings.Cut(http.DetectContentType(head[:n]), ";")
	if r["mime"] == "" {
		r["mime"] = sniffed
	}
	if r["name"] == "" {
		ext := ""
		if kind, sub, ok := strings.Cut(sniffed, "/"); ok && kind == "image" {
			ext = "." + strings.TrimSuffix(sub, "+xml")
		}
		r["name"] = "picture-" + short(asset) + ext
	}
	r["id"], r["size"], r["sha256"], r["deleted_at"] = id, size, hex.EncodeToString(h.Sum(nil)), 0
	c.add("files", r)
	c.files[id], c.blobs[path] = true, r["sha256"].(string)
	if id == asset {
		c.origin("file", asset, key, c.itemURL(key), item)
	}
	return nil
}

func (c *converter) history(p *rawProject, id string) error {
	activities, err := detailRows[activityRow](p, id, "activities")
	if err != nil {
		return err
	}
	slices.SortStableFunc(activities, func(a, b activityRow) int { return cmp.Compare(millisOf(a.CreatedAt), millisOf(b.CreatedAt)) })
	states := map[string]string{}
	for _, s := range p.states {
		states[string(s.ID)] = s.Name
	}
	value := func(text string, of ident) string {
		return cmp.Or(text, states[string(of)], c.people[string(of)])
	}
	for _, a := range activities {
		if key := cmp.Or(a.NewValue, a.OldValue); key != "" && itemKeyRE.FindString(key) == key {
			c.named[string(cmp.Or(a.NewIdentifier, a.OldIdentifier))] = key
		}
		kind, body := "created", ""
		if a.Field != nil {
			if *a.Field == "comment" {
				continue // the comments are there
			}
			kind = cmp.Or(activityKinds[*a.Field], *a.Field)
			to, from := value(a.NewValue, a.NewIdentifier), value(a.OldValue, a.OldIdentifier)
			switch {
			case *a.Field == "description":
			case to != "":
				body = to
			case from != "":
				body = "removed " + from
			}
		} else if a.Verb != "created" {
			continue
		}
		actor := string(a.Actor)
		c.add("old_activity", row{"item_id": id, "at": millisOf(a.CreatedAt), "actor": c.people[c.person(actor)],
			"kind": kind, "body": body})
	}
	return nil
}

// relations makes one row for each pair. An item that does not move stays a linked item. A pair of a kind that the
// store does not have gets a note.
func (c *converter) relations() {
	var all []relation
	noted := map[relation]bool{}
	name := func(id string) string { return cmp.Or(c.moved.keys[id], c.elsewhere[id].key, short(id)) }
	for _, p := range c.projects {
		all = append(all, p.relations...)
		for _, r := range p.lost {
			r.at = 0 // the two items of a pair have their own times
			if !noted[r] {
				c.note("%s %s %s: the store has no relation of this kind, so it does not move", name(r.item), r.kind, name(r.other))
				noted[r] = true
			}
		}
	}
	for _, r := range all {
		if c.moved.keys[r.other] != "" {
			c.add("relations", pairRow(r.item, r.kind, r.other, r.at))
			continue
		}
		other := c.elsewhere[r.other]
		if other.key == "" {
			key, stays := c.unpulled(r)
			if !stays {
				continue
			}
			other.key = key
		}
		url := ""
		if other.key != "" {
			url = c.itemURL(other.key)
		}
		c.add("relations", row{"id": relationID(r.item, r.kind, r.other), "item_id": r.item, "kind": r.kind, "other_id": "",
			"other_account": planeVendor + ":" + c.workspace, "other_project": other.project, "other_item": r.other,
			"other_key": other.key, "other_url": url, "created_at": r.at})
	}
}

// unpulled tells the key of a target that no pull has, and if its row stays. A row goes when the target can be only
// in a project with a complete pull, so Plane deleted it, or when it is in no project that moves and has no key.
func (c *converter) unpulled(r relation) (key string, stays bool) {
	key, source := c.named[r.other], c.moved.keys[r.item]
	identifier, _, _ := strings.Cut(key, "-")
	all := !slices.ContainsFunc(moveProjects, func(p string) bool { return !c.complete[p] })
	switch {
	case key != "" && (!slices.Contains(moveProjects, identifier) || !c.complete[identifier]):
		return key, true
	case key != "" || all:
		c.note("%s: the %s relation to %s does not move: no pull has the item", source, r.kind, cmp.Or(key, short(r.other)))
		return "", false
	}
	c.note("%s: the %s relation to %s stays with no key: not each project that moves has a complete pull", source, r.kind,
		short(r.other))
	return "", true
}

// pairRow is the one row of a relation of two built-in items, as the store keeps it: "A blockedBy B" is
// "B blocks A", and a kind with no direction has the smaller id first.
func pairRow(item, kind, other string, at any) row {
	switch {
	case kind == tracker.BlockedBy:
		item, kind, other = other, tracker.Blocks, item
	case kind != tracker.Blocks && other < item:
		item, other = other, item
	}
	return row{"id": relationID(item, kind, other), "item_id": item, "kind": kind, "other_id": other, "other_account": "",
		"other_project": "", "other_item": "", "other_key": "", "other_url": "", "created_at": at}
}

func relationID(item, kind, other string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("plane-move/"+item+"/"+kind+"/"+other)).String()
}

func (c *converter) epics(p *rawProject) {
	order := func(m moduleRow) (int, float64, int64) {
		archived, sort := 0, 0.0
		if m.ArchivedAt != "" {
			archived = 1
		}
		if m.SortOrder != nil {
			sort = *m.SortOrder
		}
		return archived, sort, millisOf(m.CreatedAt)
	}
	slices.SortStableFunc(p.modules, func(a, b moduleRow) int {
		aa, as, at := order(a)
		ba, bs, bt := order(b)
		return cmp.Or(cmp.Compare(aa, ba), cmp.Compare(as, bs), cmp.Compare(at, bt), cmp.Compare(a.ID, b.ID))
	})
	rank := map[string]int{}
	for _, m := range p.modules {
		id := string(m.ID)
		if _, twice := rank[id]; twice || m.Name == "" {
			continue
		}
		rank[id] = len(rank)
		key := provider.Epic{ID: id, Project: session.ProjectRef{
			Account: vendors.AccountID{Provider: planeVendor, ID: c.workspace}, ID: p.id}}.EventKey()
		created := millisOf(m.CreatedAt)
		c.sortEnd++
		c.add("epics", row{"id": id, "project_id": p.id, "title": m.Name, "goal": m.Description,
			"state": string(cmp.Or(epicStates[m.Status], provider.EpicPlanned)), "lead": c.person(string(cmp.Or(m.LeadID, m.Lead))),
			"start_day": m.StartDate, "target_day": m.TargetDate, "health": "", "event_key": key, "sort": c.sortEnd,
			"created_at": created, "updated_at": cmp.Or(millisOf(m.UpdatedAt), created),
			"archived_at": millisOf(m.ArchivedAt), "deleted_at": 0})
		c.origin("epic", id, "", planeWeb+"/"+c.workspace+"/projects/"+p.id+"/modules/"+id+"/", "")
	}
	for _, id := range slices.SortedFunc(maps.Keys(p.items), func(a, b string) int {
		return cmp.Or(cmp.Compare(p.items[a].Sequence, p.items[b].Sequence), cmp.Compare(a, b))
	}) {
		i := p.items[id]
		var of []string
		for _, m := range i.Modules {
			if _, ok := rank[string(m)]; ok && !slices.Contains(of, string(m)) {
				of = append(of, string(m))
			}
		}
		if len(of) == 0 {
			continue
		}
		slices.SortFunc(of, func(a, b string) int { return cmp.Compare(rank[a], rank[b]) })
		if len(of) > 1 {
			c.note("%s is in %d epics, and it moves to the first one; it leaves %s", p.key(i), len(of), strings.Join(of[1:], ", "))
		}
		c.add("epic_items", row{"item_id": id, "epic_id": of[0], "linked_at": millisOf(i.CreatedAt)})
	}
}

// rawProject is what the pull has of one project.
type rawProject struct {
	dir, identifier, id string
	complete            bool
	workspace           string
	info                projectInfo
	states              []stateRow
	labels              []labelRow
	members             []memberRow
	items               map[string]*itemRow
	modules             []moduleRow
	intake              map[string]intakeRow // by item id
	relations           []relation
	lost                []relation // relations of a kind that the store does not have
	highest             int        // the highest number of all rows, also of a deleted item
}

type relation struct {
	item, kind, other string
	at                int64
}

func (p *rawProject) key(i *itemRow) string { return p.identifier + "-" + strconv.Itoa(i.Sequence) }

type projectInfo struct {
	ID              ident           `json:"id"`
	Identifier      string          `json:"identifier"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	DescriptionHTML string          `json:"description_html"`
	Lead            ident           `json:"project_lead"`
	DefaultAssignee ident           `json:"default_assignee"`
	LogoProps       json.RawMessage `json:"logo_props"`
	ArchivedAt      string          `json:"archived_at"`
	CreatedAt       string          `json:"created_at"`
	UpdatedAt       string          `json:"updated_at"`
}

// logo is the logo of the store. Plane gives an emoji as decimal code points with "-" between them.
func (i projectInfo) logo() string {
	var props struct {
		InUse string `json:"in_use"`
		Emoji struct {
			Value string `json:"value"`
		} `json:"emoji"`
		Icon struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"icon"`
	}
	if json.Unmarshal(i.LogoProps, &props) != nil {
		return "" // only the look of the project is lost
	}
	var logo tracker.Logo
	switch props.InUse {
	case "emoji":
		var value []rune
		for part := range strings.SplitSeq(props.Emoji.Value, "-") {
			if n, err := strconv.ParseInt(part, 10, 32); err == nil && n > 0 {
				value = append(value, rune(n))
			}
		}
		logo = tracker.Logo{Kind: "emoji", Value: string(value)}
	case "icon":
		logo = tracker.Logo{Kind: "icon", Value: props.Icon.Name, Color: props.Icon.Color}
	}
	if logo.Value == "" {
		return ""
	}
	out, _ := json.Marshal(logo) // strings always marshal
	return string(out)
}

type stateRow struct {
	ID       ident   `json:"id"`
	Name     string  `json:"name"`
	Color    string  `json:"color"`
	Group    string  `json:"group"`
	Sequence float64 `json:"sequence"`
}

type labelRow struct {
	ID    ident  `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

type memberRow struct {
	ID          ident  `json:"id"`
	DisplayName string `json:"display_name"`
	FirstName   string `json:"first_name"`
	LastName    string `json:"last_name"`
	Email       string `json:"email"`
	Bot         bool   `json:"is_bot"`
}

func (m memberRow) name() string {
	return cmp.Or(m.DisplayName, strings.TrimSpace(m.FirstName+" "+m.LastName))
}

// itemRow holds the fields of an item in each shape of Plane: v1, v2 and the detail of the intake.
type itemRow struct {
	ID          ident   `json:"id"`
	Name        string  `json:"name"`
	Sequence    int     `json:"sequence_id"`
	HTML        *string `json:"description_html"`
	Priority    string  `json:"priority"`
	State       ident   `json:"state"`
	StateID     ident   `json:"state_id"`
	Assignees   []ident `json:"assignees"`
	AssigneeIDs []ident `json:"assignee_ids"`
	Labels      []ident `json:"labels"`
	LabelIDs    []ident `json:"label_ids"`
	Parent      ident   `json:"parent"`
	ParentID    ident   `json:"parent_id"`
	StartDate   string  `json:"start_date"`
	TargetDate  string  `json:"target_date"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
	ActivityAt  string  `json:"last_activity_at"`
	ArchivedAt  string  `json:"archived_at"`
	DeletedAt   string  `json:"deleted_at"`
	CreatedBy   ident   `json:"created_by"`
	CreatedByID ident   `json:"created_by_id"`
	UpdatedBy   ident   `json:"updated_by"`
	UpdatedByID ident   `json:"updated_by_id"`
	Modules     []ident `json:"module_ids"`
}

// take adds what the item does not have yet from one row. The first row of an item is the fullest one.
func (i *itemRow) take(more itemRow) {
	i.Name, i.Priority = cmp.Or(i.Name, more.Name), cmp.Or(i.Priority, more.Priority)
	i.Sequence = cmp.Or(i.Sequence, more.Sequence)
	i.State = cmp.Or(i.State, more.State, more.StateID)
	i.Parent = cmp.Or(i.Parent, more.Parent, more.ParentID)
	i.CreatedBy = cmp.Or(i.CreatedBy, more.CreatedBy, more.CreatedByID)
	i.UpdatedBy = cmp.Or(i.UpdatedBy, more.UpdatedBy, more.UpdatedByID)
	i.StartDate, i.TargetDate = cmp.Or(i.StartDate, more.StartDate), cmp.Or(i.TargetDate, more.TargetDate)
	i.CreatedAt, i.UpdatedAt = cmp.Or(i.CreatedAt, more.CreatedAt), cmp.Or(i.UpdatedAt, more.UpdatedAt)
	i.ActivityAt, i.ArchivedAt = cmp.Or(i.ActivityAt, more.ActivityAt), cmp.Or(i.ArchivedAt, more.ArchivedAt)
	i.DeletedAt = cmp.Or(i.DeletedAt, more.DeletedAt)
	if i.HTML == nil {
		i.HTML = more.HTML
	}
	if len(i.Assignees) == 0 {
		i.Assignees = append(more.Assignees, more.AssigneeIDs...)
	}
	if len(i.Labels) == 0 {
		i.Labels = append(more.Labels, more.LabelIDs...)
	}
	i.Modules = append(i.Modules, more.Modules...)
}

const (
	intakeDeclined  = -1
	intakeSnoozed   = 0
	intakeAccepted  = 1
	intakeDuplicate = 2
)

type intakeRow struct {
	ID          ident    `json:"id"`
	Issue       ident    `json:"issue"`
	WorkItem    ident    `json:"work_item_id"`
	Status      *int     `json:"status"`
	SnoozedTill string   `json:"snoozed_till"`
	DuplicateTo ident    `json:"duplicate_to"`
	Detail      *itemRow `json:"issue_detail"`
	IntakeID    ident    `json:"-"`
}

func (i intakeRow) code() int {
	if i.Status == nil {
		return intakeAccepted
	}
	return *i.Status
}

// triage is the state of the store. An accepted item is a normal item.
func (i intakeRow) triage() string {
	switch i.code() {
	case intakeAccepted:
		return ""
	case intakeDeclined:
		return "declined"
	case intakeSnoozed:
		return "snoozed"
	case intakeDuplicate:
		return "duplicate"
	}
	return "pending"
}

type commentRow struct {
	ID        ident  `json:"id"`
	HTML      string `json:"comment_html"`
	Actor     ident  `json:"actor"`
	CreatedBy ident  `json:"created_by"`
	CreatedAt string `json:"created_at"`
	EditedAt  string `json:"edited_at"`
	DeletedAt string `json:"deleted_at"`
}

type linkRow struct {
	ID    ident  `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

type attachmentRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Attributes struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"attributes"`
	ContentType string `json:"content_type"`
	Uploaded    *bool  `json:"is_uploaded"`
	CreatedAt   string `json:"created_at"`
	DeletedAt   string `json:"deleted_at"`
}

type activityRow struct {
	Verb          string  `json:"verb"`
	Field         *string `json:"field"`
	OldValue      string  `json:"old_value"`
	NewValue      string  `json:"new_value"`
	OldIdentifier ident   `json:"old_identifier"`
	NewIdentifier ident   `json:"new_identifier"`
	Actor         ident   `json:"actor"`
	CreatedAt     string  `json:"created_at"`
}

type moduleRow struct {
	ID          ident    `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Status      string   `json:"status"`
	SortOrder   *float64 `json:"sort_order"`
	StartDate   string   `json:"start_date"`
	TargetDate  string   `json:"target_date"`
	LeadID      ident    `json:"lead_id"`
	Lead        ident    `json:"lead"`
	ArchivedAt  string   `json:"archived_at"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

// pulledRows decodes the rows of the answers in the files that match the pattern, in the order of the names.
func pulledRows[T any](pattern string) ([]T, error) {
	names, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	// "comments.10.json" comes after "comments.2.json".
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
	var out []T
	for _, name := range names {
		if strings.HasSuffix(name, ".none.json") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var page struct {
			Results []T `json:"results"`
			Data    []T `json:"data"`
		}
		if strings.HasPrefix(strings.TrimSpace(string(data)), "[") {
			err = json.Unmarshal(data, &page.Results)
		} else {
			err = json.Unmarshal(data, &page)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(append(out, page.Results...), page.Data...)
	}
	return out, nil
}

// detailRows gives the rows of one kind of data of an item, from all pages.
func detailRows[T any](p *rawProject, id, kind string) ([]T, error) {
	first, err := pulledRows[T](filepath.Join(p.dir, "item", id, kind+".json"))
	if err != nil {
		return nil, err
	}
	more, err := pulledRows[T](filepath.Join(p.dir, "item", id, kind+".*.json"))
	return append(first, more...), err
}

func (p *rawProject) readRelations(id string, at int64) error {
	data, err := os.ReadFile(filepath.Join(p.dir, "item", id, "relations.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var found map[string]json.RawMessage
	if err := json.Unmarshal(data, &found); err != nil {
		return fmt.Errorf("relations of %s: %w", id, err)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		var others []ident
		if err := json.Unmarshal(found[name], &others); err != nil {
			return fmt.Errorf("relations of %s: %s: %w", id, name, err)
		}
		kind, lost, inverse := name, true, false
		for _, k := range relationKinds {
			if k.plane == name {
				kind, lost = k.kind, false
			}
		}
		for _, k := range lostKinds {
			if k[1] == name {
				kind, inverse = k[0], true
			}
		}
		for _, other := range others {
			r := relation{id, kind, string(other), at}
			if inverse {
				r.item, r.other = r.other, r.item
			}
			switch {
			case other == "" || string(other) == id:
			case lost:
				p.lost = append(p.lost, r)
			default:
				p.relations = append(p.relations, r)
			}
		}
	}
	return nil
}

// readItems reads each row of an item that the pull has, the fullest rows first.
func (p *rawProject) readItems() error {
	p.items, p.intake = map[string]*itemRow{}, map[string]intakeRow{}
	var rows []itemRow
	read := func(pattern string) error {
		found, err := pulledRows[itemRow](filepath.Join(p.dir, pattern))
		rows = append(rows, found...)
		return err
	}
	for _, pattern := range []string{"items/*.json", "archived/v1-*/*.json"} {
		if err := read(pattern); err != nil {
			return err
		}
	}
	intake, err := pulledRows[intakeRow](filepath.Join(p.dir, "intake-v1", "*.json"))
	if err != nil {
		return err
	}
	byStatus, err := pulledRows[intakeRow](filepath.Join(p.dir, "intake", "*", "*.json"))
	if err != nil {
		return err
	}
	for _, in := range append(intake, byStatus...) {
		var detail itemRow
		if in.Detail != nil {
			detail = *in.Detail
		}
		id := cmp.Or(in.WorkItem, in.Issue, detail.ID)
		if id == "" {
			continue
		}
		old, known := p.intake[string(id)]
		if !known {
			old, old.IntakeID = in, in.ID
		}
		old.Status = cmp.Or(old.Status, in.Status)
		old.SnoozedTill, old.DuplicateTo = cmp.Or(old.SnoozedTill, in.SnoozedTill), cmp.Or(old.DuplicateTo, in.DuplicateTo)
		p.intake[string(id)] = old
		if detail.Sequence > 0 {
			detail.ID = id
			rows = append(rows, detail)
		}
	}
	if err := read("archived/v2-*/*.json"); err != nil {
		return err
	}
	lookups, err := filepath.Glob(filepath.Join(p.dir, "lookup", "*.json"))
	if err != nil {
		return err
	}
	for _, name := range lookups {
		if strings.HasSuffix(name, ".none.json") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		var found itemRow
		if err := json.Unmarshal(data, &found); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		rows = append(rows, found)
	}
	members, err := pulledRows[itemRow](filepath.Join(p.dir, "epic-items", "*.json"))
	if err != nil {
		return err
	}
	for _, more := range append(rows, members...) {
		id := string(more.ID)
		if !idRE.MatchString(id) {
			continue
		}
		found := p.items[id]
		if found == nil {
			found = &itemRow{ID: more.ID}
			p.items[id] = found
		}
		found.take(more)
	}
	// A number that Plane used is never used again.
	for _, r := range append(rows, members...) {
		p.highest = max(p.highest, r.Sequence)
	}
	// A row with no number is only a reference, and a deleted item does not move.
	maps.DeleteFunc(p.items, func(_ string, i *itemRow) bool { return i.Sequence == 0 || i.DeletedAt != "" })
	return nil
}

func loadMarker(dir string) (mark marker, err error) {
	data, err := os.ReadFile(filepath.Join(dir, marked))
	if err != nil {
		return mark, err
	}
	if err := json.Unmarshal(data, &mark); err != nil {
		return mark, fmt.Errorf("%s: %w", marked, err)
	}
	return mark, nil
}

// readProject reads the folder of one complete pull.
func readProject(dir, identifier string) (*rawProject, error) {
	p := &rawProject{dir: dir, identifier: identifier}
	mark, err := loadMarker(dir)
	if err != nil {
		return nil, fmt.Errorf("%s has no pull: %w", dir, err)
	}
	if !mark.Complete {
		return nil, fmt.Errorf("the pull of %s is not complete. Run pull again", identifier)
	}
	projects, err := pulledRows[projectInfo](filepath.Join(dir, "projects", "*.json"))
	if err != nil {
		return nil, err
	}
	n := slices.IndexFunc(projects, func(i projectInfo) bool { return string(i.ID) == mark.ProjectID })
	if n < 0 {
		return nil, fmt.Errorf("the pull of %s has no project row", identifier)
	}
	p.id, p.workspace, p.info = mark.ProjectID, mark.Workspace, projects[n]
	p.identifier = p.info.Identifier
	for _, read := range []func() error{
		func() (err error) {
			p.states, err = pulledRows[stateRow](filepath.Join(dir, "states", "*.json"))
			return
		},
		func() (err error) {
			p.labels, err = pulledRows[labelRow](filepath.Join(dir, "labels", "*.json"))
			return
		},
		func() (err error) {
			p.members, err = pulledRows[memberRow](filepath.Join(dir, "members", "*.json"))
			return
		},
		func() (err error) {
			p.modules, err = pulledRows[moduleRow](filepath.Join(dir, "modules", "*.json"))
			return
		},
		func() error {
			archived, err := pulledRows[moduleRow](filepath.Join(dir, "archived-modules", "*.json"))
			for _, m := range archived {
				m.ArchivedAt = cmp.Or(m.ArchivedAt, m.UpdatedAt, m.CreatedAt)
				p.modules = append(p.modules, m)
			}
			return err
		},
		p.readItems,
	} {
		if err := read(); err != nil {
			return nil, err
		}
	}
	return p, nil
}
