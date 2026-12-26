package plane

import (
	"cmp"
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var keyRE = regexp.MustCompile(`^[A-Za-z0-9]+-[0-9]+$`)

// ItemByKey finds the item of the workspace with this key, in any project.
func (t *tracker) ItemByKey(ctx context.Context, key string) (vendors.ItemRef, error) {
	notFound := &vendors.Error{Kind: vendors.ErrNotFound}
	if !keyRE.MatchString(key) {
		return vendors.ItemRef{}, notFound
	}
	upper := strings.ToUpper(key)
	if r, ok := t.keptRef(func(_, other string) bool { return strings.ToUpper(other) == upper }); ok {
		return r, nil
	}
	var r struct {
		ID        ref `json:"id"`
		Sequence  int `json:"sequence_id"`
		ProjectID ref `json:"project_id"`
		Project   ref `json:"project"`
	}
	err := t.get(ctx, t.api.v2()+"/work-items/"+upper+"/", nil, &r)
	switch {
	case gone(err):
		return vendors.ItemRef{}, notFound
	case err != nil:
		return vendors.ItemRef{}, err
	case r.ID == "" || r.Sequence == 0:
		return vendors.ItemRef{}, vendors.Decoding("Plane gave no work item")
	}
	prefix := upper[:strings.LastIndex(upper, "-")]
	pid := string(cmp.Or(r.ProjectID, r.Project))
	if pid == "" {
		if _, err := t.listProjects(ctx); err != nil {
			return vendors.ItemRef{}, err
		}
		t.mu.Lock()
		for id, s := range t.projects {
			if strings.ToUpper(s.identifier) == prefix {
				pid = id
			}
		}
		t.mu.Unlock()
		if pid == "" {
			return vendors.ItemRef{}, notFound
		}
	}
	var identifier string
	t.with(pid, func(s *project) { identifier = cmp.Or(s.identifier, prefix) })
	out := t.newRef(vendors.ProjectRef{Account: t.account, ID: pid, Key: identifier}, string(r.ID),
		identifier+"-"+strconv.Itoa(r.Sequence))
	t.keepRef(out)
	return out, nil
}

// SearchItems: a kept item comes in full. Another hit has only the id, the title and the key.
func (t *tracker) SearchItems(ctx context.Context, query string, projects []vendors.ProjectRef, limit int) ([]source.Item, error) {
	text := strings.TrimSpace(query)
	out := []source.Item{}
	if text == "" || limit <= 0 || projects != nil && len(projects) == 0 {
		return out, nil
	}
	only := map[string]bool{}
	for _, p := range projects {
		only[p.ID] = true
	}
	var r struct {
		Issues []searchHit `json:"issues"`
	}
	if err := t.get(ctx, t.api.v1()+"/work-items/search/", searchQuery(text, projects, only, limit), &r); err != nil {
		return nil, err
	}
	if r.Issues == nil {
		return nil, vendors.Decoding("the answer of Plane has no list")
	}
	for _, hit := range r.Issues {
		pid := string(hit.ProjectID)
		if len(out) == limit || hit.ID == "" || pid == "" || hit.Sequence == 0 || len(only) > 0 && !only[pid] {
			continue
		}
		out = append(out, t.found(pid, hit))
	}
	return out, nil
}

type searchHit struct {
	ID         ref     `json:"id"`
	Name       *string `json:"name"`
	Identifier string  `json:"project__identifier"`
	ProjectID  ref     `json:"project_id"`
	Sequence   int     `json:"sequence_id"`
}

// searchQuery: only holds the ids of projects. The search of Plane takes one project or all.
func searchQuery(text string, projects []vendors.ProjectRef, only map[string]bool, limit int) url.Values {
	q := url.Values{"search": {text}, "workspace_search": {"true"}, "limit": {strconv.Itoa(limit)}}
	switch {
	case len(only) == 1:
		q.Set("project_id", projects[0].ID)
		q.Set("workspace_search", "false")
	case len(only) > 1:
		q.Set("limit", strconv.Itoa(max(limit, 50))) // more rows leave room for the filter
	}
	return q
}

// found gives the kept item of a hit, else an item with the id, the title and the key.
func (t *tracker) found(projectID string, hit searchHit) source.Item {
	var item source.Item
	var kept bool
	t.with(projectID, func(s *project) {
		s.identifier = cmp.Or(hit.Identifier, s.identifier)
		item, kept = s.items[string(hit.ID)]
	})
	if kept {
		return item
	}
	key := hit.Identifier + "-" + strconv.Itoa(hit.Sequence)
	item = source.Item{ID: string(hit.ID), Key: key, Title: key, URL: t.api.itemURL(key),
		Fields: map[string]string{}, Assignees: []string{}, Labels: []string{}}
	if hit.Name != nil {
		item.Title = *hit.Name
	}
	return item
}
