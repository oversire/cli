package bigtimer_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const token = "btk_good"

type obj = map[string]any

// server is a small Big Timer in memory. fixed gives an answer by "METHOD /path" before the routes.
type server struct {
	*httptest.Server
	mu                              sync.Mutex
	scopes                          []string
	pageSize, ticks, seq            int
	members, projects, issues       []obj
	comments, links, changes, audit []obj
	fixed                           map[string]http.HandlerFunc
	requests                        []request
	stream                          chan string // raw text for the open stream; "" ends it
	closed                          chan struct{}
}

type request struct {
	method, path, query string
	header              http.Header
	body                string
}

func newServer(t *testing.T) *server {
	s := &server{
		scopes: []string{"read", "write"}, pageSize: 500, fixed: map[string]http.HandlerFunc{},
		stream: make(chan string), closed: make(chan struct{}, 8),
		members:  []obj{{"uuid": "m1", "name": "Ada", "email": "ada@example.com", "status": "active"}},
		projects: []obj{{"uuid": "p1", "name": "Acme", "issue_prefix": "ACME"}, {"uuid": "p2", "name": "Beta", "issue_prefix": "BETA"}},
	}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// clock is the time of the adapter. A test moves it.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func adapter(t *testing.T, url, tok string, c *clock) *adapterType {
	t.Helper()
	if c.at.IsZero() {
		c.at = time.Unix(1_790_000_000, 0)
	}
	p, err := bigtimer.Descriptor(
		bigtimer.Env{Now: c.now, HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}},
	).Make(vendors.Account{ID: vendors.AccountID{Provider: "bigtimer", ID: "trial"}, Values: map[string]string{"server": url}, Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	return &adapterType{p.(full), p}
}

type full interface {
	source.Tracker
	source.MemberLister
	source.TimelineReader
	source.RelationManager
	source.ItemSearcher
	source.ItemKeyResolver
	source.EpicTracker
	source.EpicUpdater
	vendors.LiveFeeder
	source.SelfAssigner
}

type adapterType struct {
	full
	raw vendors.Adapter
}

func (s *server) project(id string) vendors.ProjectRef {
	for _, p := range s.projects {
		if p["uuid"] == id {
			return vendors.ProjectRef{Account: vendors.AccountID{Provider: "bigtimer", ID: strings.TrimPrefix(s.URL, "http://")}, ID: id, Key: p["issue_prefix"].(string)}
		}
	}
	return vendors.ProjectRef{ID: id}
}

func (s *server) ref(id string) vendors.ItemRef {
	v := s.view(s.find(id))
	return vendors.ItemRef{Project: s.project(v["project_uuid"].(string)), ID: id, Key: v["key"].(string), URL: "bigtimer://issue/" + v["key"].(string)}
}

func (s *server) now() string {
	s.ticks++
	return time.Unix(1_790_000_000+int64(s.ticks), 0).UTC().Format(time.RFC3339)
}

func (s *server) id() string { s.seq++; return "u" + strconv.Itoa(s.seq) }

// log puts the record at the end of the feed. The feed has one row for each record.
func (s *server) log(entity, op string, r obj) {
	s.changes = slices.DeleteFunc(s.changes, func(c obj) bool { return c["id"] == r["uuid"] })
	s.ticks++
	row := obj{"seq": s.ticks, "id": r["uuid"], "entity": entity, "op": op, "uuid": r["uuid"], "version": r["version"]}
	if op == "upsert" {
		row["record"] = maps.Clone(r)
	}
	s.changes = append(s.changes, row)
}

// add makes an issue. with sets more fields, for example kind or epic_uuid.
func (s *server) add(project, title string, with obj) string {
	n := 1
	for _, i := range s.issues {
		if i["project_uuid"] == project {
			n++
		}
	}
	at := s.now()
	i := obj{"uuid": s.id(), "version": 1, "project_uuid": project, "number": n, "title": title, "kind": "issue", "status": "open",
		"created_by": "m1", "updated_by": "m1", "created_at": at, "updated_at": at, "activity_at": at}
	maps.Copy(i, with)
	s.issues = append(s.issues, i)
	s.log("issue", "upsert", i)
	return i["uuid"].(string)
}

func (s *server) change(i obj, fields obj) {
	at := s.now()
	maps.Copy(i, fields)
	i["version"], i["updated_at"], i["activity_at"] = i["version"].(int)+1, at, at
	s.log("issue", "upsert", i)
}

func (s *server) comment(issue, text string) string {
	at := s.now()
	c := obj{"uuid": s.id(), "version": 1, "issue_uuid": issue, "author_uuid": "m1", "body": text, "created_at": at, "updated_at": at}
	s.comments = append(s.comments, c)
	s.log("issue_comment", "upsert", c)
	s.find(issue)["activity_at"] = at
	return c["uuid"].(string)
}

func (s *server) link(kind, from, to string) string {
	l := obj{"uuid": s.id(), "version": 1, "kind": kind, "from_uuid": from, "to_uuid": to, "updated_at": s.now()}
	s.links = append(s.links, l)
	s.log("issue_relation", "upsert", l)
	return l["uuid"].(string)
}

// remove deletes the record with this id and writes its delete row.
func (s *server) remove(id string) {
	for entity, list := range map[string]*[]obj{"issue": &s.issues, "issue_comment": &s.comments, "issue_relation": &s.links} {
		if n := slices.IndexFunc(*list, func(r obj) bool { return r["uuid"] == id }); n >= 0 {
			r := (*list)[n]
			r["version"] = r["version"].(int) + 1
			*list = slices.Delete(*list, n, n+1)
			s.log(entity, "delete", r)
		}
	}
}

func (s *server) find(idOrKey string) obj {
	for _, i := range s.issues {
		if i["uuid"] == idOrKey || s.view(i)["key"] == idOrKey {
			return i
		}
	}
	return nil
}

func (s *server) view(i obj) obj {
	v := maps.Clone(i)
	for _, p := range s.projects {
		if p["uuid"] == i["project_uuid"] {
			v["key"] = fmt.Sprintf("%s-%d", p["issue_prefix"], i["number"])
		}
	}
	return v
}

func (s *server) page(w http.ResponseWriter, rows []obj, cursor, limit string) {
	size, err := strconv.Atoi(limit)
	if err != nil || size > s.pageSize {
		size = s.pageSize
	}
	start, _ := strconv.Atoi(cursor)
	rows = rows[min(start, len(rows)):]
	var next any
	if len(rows) > size {
		rows, next = rows[:size], strconv.Itoa(start+size)
	}
	reply(w, 200, obj{"items": rows, "next_cursor": next})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	reply(w, status, obj{"code": code, "detail": detail})
}

// input reads a body and refuses an unknown key, as the server does.
func input(w http.ResponseWriter, body string, keys string) (obj, bool) {
	var in obj
	err := json.Unmarshal([]byte(body), &in)
	for k := range in {
		if !slices.Contains(strings.Fields(keys), k) {
			err = fmt.Errorf("unknown key %s", k)
		}
	}
	if err != nil {
		problem(w, 400, "validation", err.Error())
	}
	return in, err == nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header, string(body)})
	if h := s.fixed[r.Method+" "+r.URL.Path]; h != nil {
		s.mu.Unlock()
		h(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		s.mu.Unlock()
		problem(w, 401, "unauthorized", "Bad token.")
		return
	}
	if r.URL.Path == "/v1/stream" {
		s.mu.Unlock()
		s.serveStream(w, r)
		return
	}
	defer s.mu.Unlock()
	s.route(w, r, string(body))
}

func (s *server) serveStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	for {
		w.(http.Flusher).Flush()
		select {
		case text := <-s.stream:
			if text == "" {
				return
			}
			_, _ = io.WriteString(w, text)
		case <-r.Context().Done():
			s.closed <- struct{}{}
			return
		}
	}
}

func (s *server) route(w http.ResponseWriter, r *http.Request, body string) {
	q := r.URL.Query()
	parts := append(strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/"), "/"), "", "")
	resource, id, sub := parts[0], parts[1], parts[2]
	var i obj
	if resource == "issues" && id != "" {
		if i = s.find(id); i == nil {
			problem(w, 404, "not_found", "No issue.")
			return
		}
	}
	of := func(list []obj) []obj {
		return slices.DeleteFunc(slices.Clone(list), func(c obj) bool { return c["issue_uuid"] != i["uuid"] })
	}
	switch r.Method + " " + resource + " " + sub {
	case "GET me ":
		reply(w, 200, obj{"member": s.members[0], "token": obj{"scopes": s.scopes}})
	case "GET members ":
		reply(w, 200, obj{"items": s.members})
	case "GET projects ":
		s.page(w, s.projects, q.Get("cursor"), q.Get("limit"))
	case "GET changes ":
		s.feed(w, q.Get("since"), q.Get("limit"))
	case "GET issues ":
		if id == "" {
			s.list(w, r)
			return
		}
		reply(w, 200, s.view(i))
	case "POST issues ":
		if in, ok := input(w, body, "project_uuid title details status parent_uuid kind start_date due_date size"); ok {
			made := s.add(in["project_uuid"].(string), in["title"].(string), in)
			reply(w, 201, s.view(s.find(made)))
		}
	case "PATCH issues ":
		if in, ok := input(w, body, "title details status size start_date due_date parent_uuid epic_uuid"); ok {
			if title, ok := in["title"]; ok && title != i["title"] {
				old, _ := json.Marshal(i["title"])
				next, _ := json.Marshal(title)
				s.audit = append(s.audit, obj{"version": i["version"].(int) + 1, "field": "title", "old": string(old), "new": string(next),
					"actor_uuid": "m1", "channel": "cli", "at": s.now(), "issue_uuid": i["uuid"]})
			}
			s.change(i, in)
			reply(w, 200, s.view(i))
		}
	case "POST issues assign":
		if in, ok := input(w, body, "member"); ok {
			s.change(i, obj{"assignee_uuid": in["member"]})
			reply(w, 200, s.view(i))
		}
	case "GET issues history":
		reply(w, 200, obj{"transitions": []obj{}, "changes": of(s.audit)})
	case "GET issues comments":
		reply(w, 200, obj{"items": of(s.comments)})
	case "POST issues comments":
		if in, ok := input(w, body, "body health"); ok {
			s.comment(i["uuid"].(string), in["body"].(string))
			if h := in["health"]; h != nil {
				i["health"] = h
			}
			reply(w, 201, obj{})
		}
	case "GET issues relations":
		reply(w, 200, obj{"relations": s.linksOf(i)})
	case "POST issues relations":
		if in, ok := input(w, body, "kind issue"); ok {
			kind, from, to := in["kind"].(string), i["uuid"].(string), in["issue"].(string)
			switch kind {
			case "blocked_by":
				kind, from, to = "blocks", to, from
			case "duplicate_of":
				kind = "duplicates"
			}
			s.link(kind, from, to)
			reply(w, 201, obj{})
		}
	case "DELETE issues relations":
		s.remove(parts[3])
		w.WriteHeader(204)
	default:
		problem(w, 404, "not_found", "No route.")
	}
}

// linksOf gives the links as the issue sees them.
func (s *server) linksOf(i obj) []obj {
	out := []obj{}
	for _, l := range s.links {
		kind, other := l["kind"].(string), l["to_uuid"]
		switch i["uuid"] {
		case l["from_uuid"]:
			kind = cmp.Or(map[string]string{"duplicates": "duplicate_of"}[kind], kind)
		case l["to_uuid"]:
			kind, other = cmp.Or(map[string]string{"blocks": "blocked_by", "duplicates": "duplicated_by"}[kind], kind), l["from_uuid"]
		default:
			continue
		}
		out = append(out, obj{"uuid": l["uuid"], "kind": kind, "issue": s.view(s.find(other.(string)))})
	}
	return out
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows := []obj{}
	for _, i := range s.issues {
		v := s.view(i)
		match := func(param, field string) bool {
			return !q.Has(param) || slices.Contains(strings.Split(q.Get(param), ","), v[field].(string))
		}
		if match("project", "project_uuid") && match("kind", "kind") && match("status", "status") &&
			strings.Contains(strings.ToLower(v["title"].(string)), strings.ToLower(q.Get("q"))) &&
			v["activity_at"].(string) >= q.Get("updated_since") {
			rows = append(rows, v)
		}
	}
	if q.Get("order") == "activity" {
		slices.SortStableFunc(rows, func(a, b obj) int { return cmp.Compare(b["activity_at"].(string), a["activity_at"].(string)) })
	}
	s.page(w, rows, q.Get("cursor"), q.Get("limit"))
}

func (s *server) feed(w http.ResponseWriter, since, limit string) {
	after, _ := strconv.Atoi(since)
	size, _ := strconv.Atoi(limit)
	rows, head := []obj{}, 0
	for _, c := range s.changes {
		if head = c["seq"].(int); head > after {
			rows = append(rows, c)
		}
	}
	next, more := head, len(rows) > size
	if more {
		rows = rows[:size]
		next = rows[size-1]["seq"].(int)
	}
	reply(w, 200, obj{"changes": rows, "next": next, "head": head, "more": more, "server_time": "2027-01-15T08:00:00Z"})
}

// calls gives "METHOD /path" of the requests since the last call, and drops them.
func (s *server) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.requests {
		out = append(out, strings.TrimSpace(r.method+" "+r.path+" "+r.body))
	}
	s.requests = nil
	return out
}
