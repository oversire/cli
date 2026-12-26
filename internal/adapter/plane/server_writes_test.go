package plane_test

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The writes of the Plane in memory. It keeps each call as "METHOD path body".

// storage is the second server: it takes the files of the attachments.
func (s *server) storage(t *testing.T) string {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(h.Close)
	return h.URL + "/upload?signature=secret"
}

// now is later at each change.
func (s *server) now() string {
	s.ticks++
	return time.Date(2026, 10, 16, 12, 0, s.ticks, 0, time.UTC).Format(time.RFC3339)
}

func (s *server) newID(prefix string) (string, int) {
	s.made++
	return prefix + strconv.Itoa(s.made), 100 + s.made
}

func (s *server) row(path, id string) obj {
	n := slices.IndexFunc(s.lists[path], func(o obj) bool { return o["id"] == id })
	if n < 0 {
		return nil
	}
	return s.lists[path][n]
}

// touch moves the times of an item and adds an activity.
func (s *server) touch(id, field string, value any) {
	at := s.now()
	if row := s.row(p1+"issues/", id); row != nil {
		row["updated_at"], row["last_activity_at"] = at, at
	}
	path := p1 + "issues/" + id + "/activities/"
	s.lists[path] = append(s.lists[path], obj{"id": "act" + at, "verb": "updated", "field": field, "new_value": value,
		"actor": "u1", "created_at": at})
}

func (s *server) add(path string, o obj) { s.lists[path] = append(s.lists[path], o) }

func (s *server) newItem(body obj) obj {
	id, n := s.newID("n")
	at := s.now()
	o := obj{"id": id, "name": "", "sequence_id": n, "state": "s1", "priority": "none", "created_at": at,
		"updated_at": at, "last_activity_at": at}
	maps.Copy(o, body)
	return o
}

var backwards = map[string]string{"blocked_by": "blocking", "blocking": "blocked_by", "duplicate": "duplicate", "relates_to": "relates_to"}

func (s *server) relations(id string) map[string][]string {
	path := p1 + "work-items/" + id + "/relations/"
	found, ok := s.objects[path].(map[string][]string)
	if !ok {
		found = map[string][]string{}
		s.objects[path] = found
	}
	return found
}

func (s *server) write(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body obj
	_ = json.Unmarshal(raw, &body)
	var text bytes.Buffer
	if body != nil {
		e := json.NewEncoder(&text)
		e.SetEscapeHTML(false)
		_ = e.Encode(body)
	}
	s.writes = append(s.writes, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+text.String()))
	status, out := s.apply(r.Method, r.URL.Path, body)
	if s.lost != "" && strings.Contains(r.URL.Path, s.lost) {
		status = 500 // the change is in Plane, the answer is lost
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

// apply changes the data. parts is the path below the project.
func (s *server) apply(method, path string, body obj) (int, any) {
	if rest, ok := strings.CutPrefix(path, v2+"/webhooks/"); ok {
		if method == "POST" {
			id, _ := s.newID("h")
			s.add(v2+"/webhooks/", obj{"id": id, "url": body["url"], "is_active": true})
			return 201, obj{"id": id, "secret_key": "s3cret"}
		}
		id := strings.TrimSuffix(rest, "/")
		if s.row(v2+"/webhooks/", id) == nil {
			return 404, obj{}
		}
		s.lists[v2+"/webhooks/"] = slices.DeleteFunc(s.lists[v2+"/webhooks/"], func(o obj) bool { return o["id"] == id })
		return 204, nil
	}
	rest, ok := strings.CutPrefix(path, p1)
	if !ok {
		rest = strings.TrimPrefix(path, p1v2)
	}
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	switch {
	case rest == "":
		maps.Copy(s.objects[p1].(obj), body)
		return 200, s.objects[p1]
	case rest == "issues/":
		o := s.newItem(body)
		s.add(p1+"issues/", o)
		return 201, o
	case rest == "labels/":
		id, _ := s.newID("l")
		body["id"] = id
		s.add(p1+"labels/", body)
		return 201, body
	case parts[0] == "issues" && len(parts) == 2:
		if s.row(p1+"issues/", parts[1]) == nil {
			return 404, obj{}
		}
		maps.Copy(s.row(p1+"issues/", parts[1]), body)
		for field, value := range body {
			s.touch(parts[1], field, value)
		}
		return 200, obj{}
	case parts[0] == "issues" && len(parts) == 3:
		id, _ := s.newID("c")
		body["id"], body["actor"], body["created_at"] = id, "u1", s.now()
		s.add(p1+rest, body)
		s.touch(parts[1], parts[2], nil)
		return 201, body
	case rest == "intake-issues/":
		work := s.newItem(body["issue"].(obj))
		w := work["id"].(string)
		id, _ := s.newID("n")
		s.pending[w] = work
		row := obj{"id": id, "work_item_id": w, "issue": w, "name": work["name"], "status": -2, "created_at": s.now(),
			"issue_detail": work}
		s.add(p1v2+"intake-issues/", row)
		s.add(p1+"intake-issues/", row)
		s.objects[p1+"intake-issues/"+w+"/"] = obj{"issue_detail": work}
		return 201, row
	case parts[0] == "intake-issues" && method == "DELETE":
		for _, list := range []string{p1 + "intake-issues/", p1v2 + "intake-issues/"} {
			s.lists[list] = slices.DeleteFunc(s.lists[list], func(o obj) bool { return o["work_item_id"] == parts[1] })
		}
		delete(s.pending, parts[1])
		return 204, nil
	case parts[0] == "intake-issues":
		for _, o := range s.lists[p1v2+"intake-issues/"] {
			if o["work_item_id"] == parts[1] {
				o["status"] = body["status"]
			}
		}
		if work, ok := s.pending[parts[1]]; ok && body["status"] == 1.0 {
			delete(s.pending, parts[1])
			s.add(p1+"issues/", work)
		}
		return 200, obj{}
	case parts[0] == "work-items" && parts[len(parts)-1] == "remove":
		id, other := parts[1], body["related_issue"].(string)
		for _, pair := range [][2]string{{id, other}, {other, id}} {
			for kind, ids := range s.relations(pair[0]) {
				s.relations(pair[0])[kind] = slices.DeleteFunc(ids, func(x string) bool { return x == pair[1] })
			}
		}
		s.touch(id, "relations", nil)
		return 204, nil
	case parts[0] == "work-items" && parts[2] == "relations":
		kind := body["relation_type"].(string)
		for _, other := range body["issues"].([]any) {
			from, to := s.relations(parts[1]), s.relations(other.(string))
			from[kind] = append(from[kind], other.(string))
			to[backwards[kind]] = append(to[backwards[kind]], parts[1])
		}
		s.touch(parts[1], "relations", nil)
		return 201, obj{}
	case parts[0] == "work-items" && len(parts) == 3:
		id, _ := s.newID("f")
		s.add(p1v2+rest, obj{"id": id, "name": body["name"], "size": body["size"], "content_type": body["type"],
			"created_at": s.now(), "is_uploaded": false})
		s.objects[v1+"/assets/"+id+"/"] = obj{"asset_url": "https://files.x.dev/" + id}
		return 201, obj{"asset_id": id, "upload_data": obj{"url": s.upload, "fields": obj{"key": id}}}
	case parts[0] == "work-items":
		s.row(p1v2+"work-items/"+parts[1]+"/attachments/", parts[3])["is_uploaded"] = true
		s.touch(parts[1], "attachment", nil)
		return 200, obj{}
	case rest == "modules/":
		id, _ := s.newID("mod")
		body["id"] = id
		s.add(p1v2+"modules/", body)
		return 201, body
	case parts[0] == "modules" && len(parts) == 2:
		maps.Copy(s.row(p1v2+"modules/", parts[1]), body)
		return 200, obj{}
	case parts[0] == "modules":
		for _, action := range []string{"add", "remove"} {
			ids, _ := body[action].([]any)
			for _, id := range ids {
				s.member(id.(string), parts[1], action == "add")
			}
		}
		return 200, obj{}
	}
	return 404, obj{"detail": "no route " + method + " " + path}
}

func (s *server) member(item, module string, in bool) {
	row := s.row(p1v2+"work-items/", item)
	if row == nil {
		row = obj{"id": item, "module_ids": []string{}}
		s.add(p1v2+"work-items/", row)
	}
	ids := slices.DeleteFunc(slices.Clone(row["module_ids"].([]string)), func(m string) bool { return m == module })
	if in {
		ids = append(ids, module)
	}
	row["module_ids"] = ids
	s.touch(item, "modules", nil)
}

// read gives the objects that the writes made. false: no such route.
func (s *server) read(path, search string) (any, bool) {
	if path == v1+"/work-items/search/" {
		hits := []obj{}
		for _, row := range s.lists[p1+"issues/"] {
			if strings.Contains(row["name"].(string), search) {
				hits = append(hits, obj{"id": row["id"], "name": row["name"], "sequence_id": row["sequence_id"], "project_id": "P1"})
			}
		}
		return obj{"issues": hits}, true
	}
	if key, ok := strings.CutPrefix(path, v2+"/work-items/"); ok {
		for _, row := range s.lists[p1+"issues/"] {
			if "ENG-"+strconv.Itoa(row["sequence_id"].(int))+"/" == key {
				return obj{"id": row["id"], "sequence_id": row["sequence_id"], "project_id": "P1"}, true
			}
		}
		return nil, false
	}
	for _, list := range []struct{ prefix, in string }{{p1v2 + "modules/", p1v2 + "modules/"}, {p1v2 + "work-items/", p1v2 + "work-items/"},
		{p1 + "work-items/", p1 + "issues/"}} {
		if id, ok := strings.CutPrefix(path, list.prefix); ok && strings.Count(id, "/") == 1 {
			row := s.row(list.in, strings.TrimSuffix(id, "/"))
			if row == nil && list.prefix == p1v2+"work-items/" && s.row(p1+"issues/", strings.TrimSuffix(id, "/")) != nil {
				return obj{"module_ids": []string{}}, true // an item with no module
			}
			return row, row != nil
		}
	}
	// A new item has no comments, links, activities or attachments.
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if n := len(parts); s.lists[path] == nil && s.row(p1+"issues/", parts[n-2]) != nil {
		if strings.HasPrefix(path, v2) {
			return obj{"data": []obj{}}, true
		}
		return []obj{}, true
	}
	return nil, false
}

// written gives the writes since the last call.
func (s *server) written() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.writes
	s.writes = nil
	return out
}
