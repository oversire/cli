package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

// Changes prints what changed in one project of the ticket store after a time, as Markdown.
// When the move goes back, a person uses it to enter the changes at Plane. It only reads.
type Changes struct {
	Project, Home string
	Since         time.Time
	Out           io.Writer

	core    string
	project string // the id of the project
}

// Run prints one part for each item and epic that has an event after Since.
func (c *Changes) Run(ctx context.Context) error {
	home, err := openHome(c.Home)
	if err != nil {
		return err
	}
	c.core = filepath.Join(home.data, "core.db")
	found, err := c.query(ctx, "SELECT id FROM projects WHERE key = '%s'", c.Project)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("the store of %s has no project %s", c.Home, c.Project)
	}
	c.project = found[0]["id"]

	events, err := c.query(ctx, `SELECT e.at, e.kind, COALESCE(e.item, '') item, COALESCE(p.name, e.actor) actor, e.summary, c.changes
		FROM events e LEFT JOIN item_changes c ON c.event_id = e.id LEFT JOIN people p ON p.id = e.actor
		WHERE e.provider = 'oversire' AND e.project = '%s' AND e.at >= %d ORDER BY e.at, e.seq`,
		strings.ToLower(c.Project), c.Since.UnixMilli())
	if err != nil {
		return err
	}
	var subjects []string // in the order of the first change
	of := map[string][]map[string]string{}
	for _, e := range events {
		if _, ok := of[e["item"]]; !ok {
			subjects = append(subjects, e["item"])
		}
		of[e["item"]] = append(of[e["item"]], e)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Changes of %s after %s\n\n%d items and epics, %d events.\n",
		c.Project, c.Since.UTC().Format(time.RFC3339), len(subjects), len(events))
	for _, subject := range subjects {
		identifier, number, ok := strings.Cut(subject, "-")
		n, err := strconv.Atoi(number)
		switch {
		case ok && err == nil && identifier == c.Project:
			err = c.item(ctx, &b, subject, n, of[subject])
		default:
			err = c.other(ctx, &b, subject, of[subject])
		}
		if err != nil {
			return err
		}
	}
	_, err = io.WriteString(c.Out, b.String())
	return err
}

// query reads the database of the store. Each value of the format is a number, an id or a checked identifier.
func (c *Changes) query(ctx context.Context, format string, values ...any) ([]map[string]string, error) {
	return query(ctx, c.core, fmt.Sprintf(format, values...))
}

// item prints the present values of an item, and what is new in it.
func (c *Changes) item(ctx context.Context, b *strings.Builder, key string, number int, events []map[string]string) error {
	found, err := c.query(ctx, `SELECT i.id, i.title, i.body, i.priority, i.estimate, i.start_day, i.due_day, i.created_at,
		i.text_at, i.archived_at, i.deleted_at, s.name status,
		(SELECT pp.key || '-' || p.number FROM items p JOIN projects pp ON pp.id = p.project_id WHERE p.id = i.parent_id) parent,
		(SELECT group_concat(l.name, ', ') FROM item_labels x JOIN labels l ON l.id = x.label_id WHERE x.item_id = i.id) labels,
		(SELECT group_concat(p.name, ', ') FROM item_people x JOIN people p ON p.id = x.person_id WHERE x.item_id = i.id) assignees
		FROM items i LEFT JOIN statuses s ON s.id = i.status_id WHERE i.project_id = '%s' AND i.number = %d`, c.project, number)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return c.other(ctx, b, key, events)
	}
	it, since := found[0], c.Since.UnixMilli()
	after := func(value string) bool {
		ms, _ := strconv.ParseInt(value, 10, 64) // no value is 0
		return ms != 0 && ms >= since
	}
	mark := ""
	switch {
	case after(it["deleted_at"]):
		mark = " (deleted)"
	case after(it["created_at"]):
		mark = " (new)"
	case after(it["archived_at"]):
		mark = " (archived)"
	}
	fmt.Fprintf(b, "\n## %s: %s%s\n\n", key, it["title"], mark)
	for _, field := range []string{"status", "priority", "estimate", "start_day", "due_day", "parent", "labels", "assignees"} {
		if it[field] != "" {
			fmt.Fprintf(b, "- %s: %s\n", strings.ReplaceAll(field, "_", " "), it[field])
		}
	}
	c.events(b, events)
	if after(it["created_at"]) || after(it["text_at"]) {
		c.text(b, "Description", it["body"])
	}

	comments, err := c.query(ctx, `SELECT c.body, c.created_at, c.edited_at, c.deleted_at, COALESCE(p.name, c.author) author
		FROM comments c LEFT JOIN people p ON p.id = c.author WHERE c.item_id = '%s'
		AND (c.created_at >= %d OR c.edited_at >= %d OR c.deleted_at >= %d) ORDER BY c.created_at`, it["id"], since, since, since)
	if err != nil {
		return err
	}
	for _, m := range comments {
		what := "edited"
		switch {
		case after(m["deleted_at"]):
			what = "deleted"
		case after(m["created_at"]):
			what = "new"
		}
		c.text(b, fmt.Sprintf("Comment of %s, %s (%s)", m["author"], when(m["created_at"]), what), m["body"])
	}

	files, err := c.query(ctx, `SELECT name, sha256, created_at, deleted_at FROM files
		WHERE item_id = '%s' AND (created_at >= %d OR deleted_at >= %d) ORDER BY created_at`, it["id"], since, since)
	if err != nil {
		return err
	}
	store := tracker.New(nil, nil, filepath.Join(filepath.Dir(c.core), "tickets", "files"), time.Now)
	for _, f := range files {
		if after(f["deleted_at"]) {
			fmt.Fprintf(b, "\nRemoved file: %s\n", f["name"])
		} else {
			fmt.Fprintf(b, "\nNew file: %s, at `%s`\n", f["name"], store.Path(f["sha256"]))
		}
	}

	// A link has no time: an item with a new link gets all its links.
	if slices.ContainsFunc(events, func(e map[string]string) bool { return e["kind"] == "item.link_added" }) {
		links, err := c.query(ctx, "SELECT url, title FROM links WHERE item_id = '%s' ORDER BY rowid", it["id"])
		if err != nil {
			return err
		}
		b.WriteString("\nLinks:\n")
		for _, l := range links {
			fmt.Fprintf(b, "- %s %s\n", l["url"], l["title"])
		}
	}
	relations, err := c.query(ctx, `SELECT r.kind, COALESCE(pp.key || '-' || o.number, r.other_key) other FROM relations r
		LEFT JOIN items o ON o.id = r.other_id LEFT JOIN projects pp ON pp.id = o.project_id
		WHERE r.item_id = '%s' AND r.created_at >= %d ORDER BY r.created_at`, it["id"], since)
	if err != nil {
		return err
	}
	for _, r := range relations {
		fmt.Fprintf(b, "\nNew relation: %s %s\n", r["kind"], r["other"])
	}
	return nil
}

// other prints an epic, or an event with no item of this project.
func (c *Changes) other(ctx context.Context, b *strings.Builder, subject string, events []map[string]string) error {
	epics, err := c.query(ctx, `SELECT e.title, e.goal, e.state, e.start_day, e.target_day, e.health,
		(SELECT group_concat(pp.key || '-' || i.number, ', ') FROM epic_items x JOIN items i ON i.id = x.item_id
		JOIN projects pp ON pp.id = i.project_id WHERE x.epic_id = e.id) members
		FROM epics e WHERE e.project_id = '%s' AND e.event_key = '%s'`, c.project, strings.ReplaceAll(subject, "'", "''"))
	if err != nil {
		return err
	}
	if len(epics) == 0 {
		fmt.Fprintf(b, "\n## %s\n\n", subject)
		c.events(b, events)
		return nil
	}
	e := epics[0]
	fmt.Fprintf(b, "\n## Epic: %s\n\n", e["title"])
	for _, field := range []string{"state", "health", "start_day", "target_day", "members"} {
		if e[field] != "" {
			fmt.Fprintf(b, "- %s: %s\n", strings.ReplaceAll(field, "_", " "), e[field])
		}
	}
	c.events(b, events)
	if e["goal"] != "" {
		c.text(b, "Goal", e["goal"])
	}
	return nil
}

func (c *Changes) events(b *strings.Builder, events []map[string]string) {
	b.WriteString("\nEvents:\n")
	for _, e := range events {
		fmt.Fprintf(b, "- %s %s: %s", when(e["at"]), e["actor"], e["summary"])
		var fields []tracker.FieldChange
		if json.Unmarshal([]byte(e["changes"]), &fields) == nil {
			for _, f := range fields {
				if f.From != "" || f.To != "" {
					fmt.Fprintf(b, " (%s: %q to %q)", f.Field, f.From, f.To)
				}
			}
		}
		b.WriteString("\n")
	}
}

// text prints a Markdown text in a fence, thus its headings stay a part of it.
func (c *Changes) text(b *strings.Builder, title, body string) {
	fence := "~~~~"
	for strings.Contains(body, fence) {
		fence += "~"
	}
	fmt.Fprintf(b, "\n%s:\n\n%smarkdown\n%s\n%s\n", title, fence, strings.TrimRight(body, "\n"), fence)
}

// when gives a time of the store, in milliseconds, as a person reads it.
func when(value string) string {
	ms, _ := strconv.ParseInt(value, 10, 64) // the column is a number
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}
