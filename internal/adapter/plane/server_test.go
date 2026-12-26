package plane_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	token = "plane_api_test"
	v1    = "/api/v1/workspaces/acme"
	v2    = "/api/v2/workspaces/acme"
	p1    = v1 + "/projects/P1/"
	p1v2  = v2 + "/projects/P1/"
)

type obj = map[string]any

type reply struct {
	status int
	body   string
}

// server is a Plane in memory. lists and objects are by path. server_writes_test.go has the writes.
type server struct {
	mu      sync.Mutex
	url     string
	lists   map[string][]obj
	objects map[string]any
	fails   map[string]reply // by a part of "path?query"
	calls   []string         // "path?query"
	writes  []string         // "METHOD path body"
	pending map[string]obj   // the work items of the intake
	lost    string           // by a part of the path: the write happens, the answer is a 500
	upload  string           // the address of the storage
	ticks   int
	made    int
}

func at(hour int) string { return fmt.Sprintf("2026-10-16T%02d:00:00Z", hour) }

func item(id string, n int, state string, hour int, more ...any) obj {
	o := obj{"id": id, "name": "Item " + id, "sequence_id": n, "state": state, "priority": "none",
		"created_at": at(1), "updated_at": at(hour), "last_activity_at": at(hour), "description_html": "<p>Body</p>"}
	for i := 0; i < len(more); i += 2 {
		o[more[i].(string)] = more[i+1]
	}
	return o
}

func newServer(t *testing.T) *server {
	ada := obj{"id": "u1", "display_name": "Ada", "email": "ada@x.dev"}
	s := &server{fails: map[string]reply{}, pending: map[string]obj{}, lists: map[string][]obj{
		v1 + "/projects/": {
			{"id": "P1", "name": "Engine", "identifier": "ENG", "archived_at": nil},
			{"id": "P2", "name": "Attic", "identifier": "OLD", "archived_at": at(1)},
		},
		p1 + "states/": {{"id": "s2", "name": "Done", "group": "completed", "sequence": 2},
			{"id": "s1", "name": "Todo", "color": "#888888", "group": "unstarted", "sequence": 1}},
		p1 + "labels/":             {{"id": "l1", "name": "bug", "color": "#EF4444"}},
		p1 + "members/":            {ada},
		p1 + "intake-issues/":      {},
		v2 + "/webhooks/":          {},
		p1 + "issues/":             {item("i1", 1, "s1", 10), item("i2", 2, "s2", 9, "parent", "i1")},
		p1 + "issues/i1/comments/": {{"id": "c1", "actor": "u2", "created_at": at(11), "comment_html": "<p>Hi</p>"}},
		p1 + "issues/i1/links/":    {{"id": "k1", "url": "https://x.dev"}},
		p1 + "issues/i1/activities/": {{"id": "a1", "verb": "created", "actor": "u1", "created_at": at(2)},
			{"id": "a2", "verb": "updated", "field": "state", "old_value": "Todo", "created_at": at(3)}},
		p1v2 + "work-items/":                {{"id": "i1", "module_ids": []string{"m1"}}},
		p1v2 + "modules/":                   {{"id": "m1", "name": "Alpha", "status": "in-progress", "sort_order": 1}},
		p1v2 + "intake-issues/":             {{"id": "n1", "work_item_id": "w9", "name": "Ask", "status": -2}},
		p1v2 + "work-items/i1/attachments/": {{"id": "f1", "name": "a.png", "size": 3, "created_at": at(2), "is_uploaded": true}},
	}, objects: map[string]any{
		"/api/v1/users/me/":             ada,
		v1 + "/members/":                []obj{{"member": ada}, {"member": obj{"id": "u2", "display_name": "Bot", "is_bot": true}}},
		p1:                              obj{"id": "P1", "name": "Engine", "identifier": "ENG", "module_view": true},
		p1 + "work-items/i1/relations/": obj{"blocked_by": []string{"i2"}},
		p1 + "work-items/i2/relations/": obj{"blocking": []string{"i1"}},
		v1 + "/assets/f1/":              obj{"asset_url": "https://files.x.dev/f1"},
	}}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	s.url = h.URL
	s.upload = s.storage(t)
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	call := r.URL.Path + "?" + query
	s.calls = append(s.calls, call)
	send := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("X-Api-Key") != token {
		send(401, obj{"detail": "Given API token is not valid"})
		return
	}
	for part, f := range s.fails {
		if strings.Contains(call, part) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte(f.body))
			return
		}
	}
	path := r.URL.Path
	if r.Method != http.MethodGet {
		s.write(w, r)
		return
	}
	if path == p1+"issues/w9/" {
		send(404, obj{"error": "Work item is pending intake", "error_code": "WORK_ITEM_PENDING_INTAKE"})
		return
	}
	if o, ok := s.objects[path]; ok {
		send(200, o)
		return
	}
	if id, ok := strings.CutPrefix(path, p1+"issues/"); ok && strings.Count(id, "/") == 1 {
		for _, row := range s.lists[p1+"issues/"] {
			if row["id"] == strings.TrimSuffix(id, "/") {
				send(200, row)
				return
			}
		}
	}
	list, ok := s.lists[path]
	if !ok {
		if o, found := s.read(path, q.Get("search")); found {
			send(200, o)
			return
		}
		send(404, obj{"detail": "no route " + path})
		return
	}
	if status := q.Get("status"); status != "" {
		list = slices.DeleteFunc(slices.Clone(list), func(o obj) bool { return fmt.Sprint(o["status"]) != status })
	}
	size, _ := strconv.Atoi(q.Get("per_page"))
	if strings.HasPrefix(path, v2) {
		offset, _ := strconv.Atoi(q.Get("offset"))
		end := min(len(list), offset+cmp.Or(size, len(list)))
		out := obj{"data": list[min(offset, len(list)):end], "next": nil}
		if end < len(list) {
			out["next"] = "more"
		}
		send(200, out)
		return
	}
	if size == 0 {
		size = 1000
	}
	n := 0
	if cursor := q.Get("cursor"); cursor != "" {
		per := 0
		if _, err := fmt.Sscanf(cursor, "%d:%d", &per, &n); err != nil || per != size {
			send(400, obj{"detail": "bad cursor"})
			return
		}
	}
	start, end := min(n*size, len(list)), min((n+1)*size, len(list))
	send(200, obj{"results": list[start:end], "next_page_results": end < len(list), "next_cursor": fmt.Sprintf("%d:%d", size, n+1)})
}

func (s *server) set(path string, rows ...obj) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists[path] = append([]obj{}, rows...)
}

func (s *server) object(path string, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[path] = v
}

func (s *server) fail(part string, status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails[part] = reply{status, body}
}

// taken gives the calls since the last take.
func (s *server) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.calls
	s.calls = nil
	return out
}
