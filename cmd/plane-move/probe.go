package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Probe asks Plane what the pull cannot know before: the counts and the routes of archived data.
// The raw answers go to D/probe.
func (p *Pull) Probe(ctx context.Context) error {
	p.dir, p.stage = filepath.Join(p.root, "probe"), "probe"
	if err := os.RemoveAll(p.dir); err != nil {
		return err
	}
	p.begin, p.printed = p.client.clock.Now(), p.client.clock.Now()
	if err := p.find(ctx); err != nil {
		return err
	}
	ws2 := p.client.v2()
	v1 := p.client.v1() + "projects/" + p.mark.ProjectID + "/"
	v2 := ws2 + "projects/" + p.mark.ProjectID + "/"
	// read gives the rows of a list, or the HTTP status that Plane gave in their place.
	read := func(name, path string, query url.Values) (probed, error) {
		rows, err := p.list(ctx, numbered(name), path, query)
		var status statusError
		if errors.As(err, &status) && status.code != http.StatusUnauthorized {
			return probed{status: status.code}, nil
		}
		out := probed{}
		for _, data := range rows {
			var row probeRow
			if json.Unmarshal(data, &row) == nil {
				row.raw = data
				out.rows = append(out.rows, row)
			}
		}
		return out, err
	}

	items, err := read("items-v1", v1+"issues/", url.Values{"expand": {"assignees,labels"}})
	if err != nil {
		return err
	}
	p.say("counts in the v1 list: %s", items.counts())
	for _, query := range []struct{ name, fields string }{{"counts-v2-default", ""}, {"counts-v2-fields", "id," + countFields}} {
		q := url.Values{}
		if query.fields != "" {
			q.Set("fields", query.fields)
		}
		got, err := read(query.name, v2+"work-items/", q)
		if err != nil {
			return err
		}
		p.say("counts in the v2 list (%s): %s", strings.TrimPrefix(query.name, "counts-v2-"), got.counts())
	}
	p.say("v1 list: %s", items.summary(nil))
	known := map[string]bool{}
	taken := map[int]bool{}
	highest := 0
	for _, r := range items.rows {
		known[string(r.ID)], taken[r.Sequence] = true, true
		highest = max(highest, r.Sequence)
	}
	for _, r := range p.archiveRoutes() {
		got, err := read("archived/"+r.name, r.path, r.query)
		if err != nil {
			return err
		}
		p.say("route %s: %s", r.name, got.summary(known))
	}

	asked := []string{}
	for n := 1; n < highest && len(asked) < 5; n++ {
		if taken[n] {
			continue
		}
		key := p.project + "-" + strconv.Itoa(n)
		data, err := p.one(ctx, "lookup/"+key, ws2+"work-items/"+key+"/", nil)
		var status statusError
		var row probeRow
		switch {
		case errors.As(err, &status) && status.code != http.StatusUnauthorized:
			asked = append(asked, fmt.Sprintf("%s HTTP %d", key, status.code))
		case err != nil:
			return err
		case json.Unmarshal(data, &row) == nil && row.ArchivedAt != nil:
			asked = append(asked, key+" archived")
		default:
			asked = append(asked, key+" present, not archived")
		}
	}
	p.say("key lookup of numbers that the v1 list does not have: %s", orNone(asked))

	for _, list := range []struct{ name, path string }{{"modules-v2", v2 + "modules/"}, {"archived-modules-v1", v1 + "archived-modules/"}} {
		got, err := read(list.name, list.path, nil)
		if err != nil {
			return err
		}
		p.say("%s: %s", list.name, got.summary(nil))
	}
	return p.probeItem(ctx, items.rows)
}

// probeItem asks each route of one item, so a wrong route shows before the long pull.
func (p *Pull) probeItem(ctx context.Context, rows []probeRow) error {
	if len(rows) == 0 {
		return nil
	}
	// The item with the largest counts shows if a count agrees with its list.
	total := func(r probeRow) (n int) {
		i := item{}
		i.count(r.raw)
		for _, c := range i.counts {
			n += c
		}
		return n
	}
	best := slices.MaxFunc(rows, func(a, b probeRow) int { return total(a) - total(b) })
	counted := item{}
	counted.count(best.raw)
	out := []string{}
	for _, kind := range []string{"comments", "links", "relations", "attachments", "activities"} {
		name := "item-" + kind
		var got []json.RawMessage
		var err error
		if kind == "relations" {
			_, err = p.one(ctx, name, p.itemPath(string(best.ID), kind), nil)
		} else {
			got, err = p.list(ctx, numbered(name), p.itemPath(string(best.ID), kind), nil)
		}
		var status statusError
		switch {
		case errors.As(err, &status) && status.code != http.StatusUnauthorized:
			out = append(out, fmt.Sprintf("%s HTTP %d", kind, status.code))
			continue
		case err != nil:
			return err
		}
		text := kind + " ok"
		if kind != "relations" {
			text += fmt.Sprintf(" (%d rows", len(got))
			if n, ok := counted.counts[kind]; ok {
				text += fmt.Sprintf(", count %d", n)
			}
			text += ")"
		}
		out = append(out, text)
	}
	p.say("calls for %s-%d: %s", p.project, best.Sequence, strings.Join(out, ", "))
	p.say("%d API calls. The raw answers are in %s", p.client.calls, p.dir)
	return nil
}

type probeRow struct {
	ID         ident   `json:"id"`
	Sequence   int     `json:"sequence_id"`
	ArchivedAt *string `json:"archived_at"`
	raw        json.RawMessage
}

type probed struct {
	status int // not 0: Plane gave no list
	rows   []probeRow
}

// counts names the count fields of the rows.
func (p probed) counts() string {
	if p.status != 0 {
		return "HTTP " + strconv.Itoa(p.status)
	}
	names := map[string]bool{}
	for _, r := range p.rows {
		var fields map[string]any
		if json.Unmarshal(r.raw, &fields) != nil {
			continue
		}
		for name, value := range fields {
			if _, number := value.(float64); number && countRE.MatchString(name) {
				names[name] = true
			}
		}
	}
	return orNone(slices.Sorted(maps.Keys(names)))
}

// summary counts the rows and the archived ones. With known, it also counts the rows that known does not have.
func (p probed) summary(known map[string]bool) string {
	if p.status != 0 {
		return "HTTP " + strconv.Itoa(p.status)
	}
	archived, others := 0, 0
	for _, r := range p.rows {
		if r.ArchivedAt != nil {
			archived++
		}
		if known != nil && !known[string(r.ID)] {
			others++
		}
	}
	out := fmt.Sprintf("%d rows, %d with archived_at", len(p.rows), archived)
	if known != nil {
		out += fmt.Sprintf(", %d not in the v1 list", others)
	}
	return out
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
