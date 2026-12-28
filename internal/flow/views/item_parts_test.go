package views_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/signedfile"
	"github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

// partsRig is a builtinRig with the item ABC-1 and the actions of the parts of an item. live holds the sessions.
func partsRig(t *testing.T) (r *builtinRig, mux *http.ServeMux, live map[string][]work.SessionFact) {
	r = newBuiltinRig(t, "ABC")
	live = map[string][]work.SessionFact{}
	parts := work.NewItemParts(r.board, func(key string) []work.SessionFact { return live[key] })
	r.book.Add(parts.Actions()...)
	mux = http.NewServeMux()
	for _, route := range webserver.NewImageRoutes(r.board, signedfile.New()).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	return r, mux, live
}

// refused runs a write that must not pass, and gives the reason.
func (r *builtinRig) refused(id, args string) string {
	r.t.Helper()
	res, err := r.run(r.t.Context(), id, args, "")
	if err == nil && res.Status == app.AppCallOK {
		r.t.Fatalf("%s %s passed", id, args)
	}
	if err != nil {
		return err.Error()
	}
	return res.Summary
}

func TestItemParts(t *testing.T) {
	r, mux, _ := partsRig(t)
	r.do("claude s1", "item.comment", `{"key":"ABC-1","body":"first"}`)
	r.do("", "item.link", `{"key":"ABC-1","url":"https://x.test/1"}`)
	file := r.do("", "item.attach", `{"key":"ABC-1","name":"a b.txt","data":"Ynl0ZXM="}`)["id"].(string)
	var comments []work.ItemComment
	if err := json.Unmarshal([]byte(r.read("item.comments", `{"key":"ABC-1"}`)), &comments); err != nil ||
		len(comments) != 1 || comments[0].Body != "first" || comments[0].Agent != "claude s1" {
		t.Fatalf("comments = %+v, %v", comments, err)
	}

	for _, c := range []struct {
		path, want string
	}{
		{"/v1/item-files/" + file + "?key=ABC-1", `200 attachment; filename="a b.txt" bytes`},
		{"/v1/item-files/" + file, "400"},
		{"/v1/item-files/none?key=ABC-1", "404"},
		{"/v1/item-files/" + file + "?key=ABC-9", "404"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, c.path, nil))
		got := http.StatusText(w.Code)
		switch w.Code {
		case http.StatusOK:
			got = "200 " + w.Header().Get("Content-Disposition") + " " + w.Body.String()
		case http.StatusBadRequest:
			got = "400"
		case http.StatusNotFound:
			got = "404"
		}
		if got != c.want {
			t.Errorf("GET %s = %s, want %s", c.path, got, c.want)
		}
	}

	comment := `{"key":"ABC-1","id":"` + comments[0].ID + `"`
	r.changes()
	for _, c := range []struct {
		id, args    string
		read, want  string
		row, before string
	}{
		{id: "item.editComment", args: comment + `,"body":"second"}`, read: "item.comments", before: "first", want: `"edited":true,"body":"second"`, row: "comment.updated"},
		{id: "item.deleteComment", args: comment + `}`, read: "item.comments", before: "second", want: "[]", row: "comment.deleted"},
		{id: "item.removeLink", args: `{"key":"ABC-1","url":"https://x.test/1"}`, read: "item.links", before: "x.test/1", want: "[]", row: "item.updated"},
		{id: "item.removeAttachment", args: `{"key":"ABC-1","id":"` + file + `"}`, read: "item.attachments", before: "a b.txt", want: "[]", row: "item.updated"},
	} {
		if got := r.read(c.read, `{"key":"ABC-1"}`); !strings.Contains(got, c.before) {
			t.Errorf("%s before %s = %s", c.read, c.id, got)
		}
		r.do("", c.id, c.args)
		if got := r.read(c.read, `{"key":"ABC-1"}`); !strings.Contains(got, c.want) {
			t.Errorf("%s after %s = %s, want %s", c.read, c.id, got, c.want)
		}
		if got := r.changes(); len(got) != 1 || !strings.HasPrefix(got[0], c.row+" ") {
			t.Errorf("rows of %s = %q, want %s", c.id, got, c.row)
		}
	}
	if got := r.refused("item.removeLink", `{"key":"ABC-1","url":"https://x.test/9"}`); !strings.Contains(got, "no link") {
		t.Errorf("an unknown link: %s", got)
	}
	if got := r.read("item.find", `{"ref":"abc-1"}`); got != `{"key":"ABC-1"}` {
		t.Errorf("item.find = %s", got)
	}
	if got := r.refused("item.find", `{"ref":"https://plane.test/w/browse/OLD-1"}`); !strings.Contains(got, "no ticket with the address") {
		t.Errorf("an unknown address: %s", got)
	}
}

func TestDeleteRestoreArchive(t *testing.T) {
	r, mux, _ := partsRig(t)
	r.changes()
	for _, c := range []struct {
		id, args, row string
		listed        bool
	}{
		{"item.archive", `{"key":"ABC-1"}`, "item.archived", false},
		{"item.archive", `{"key":"ABC-1","on":false}`, "item.archived", true},
		{"item.delete", `{"key":"ABC-1"}`, "item.deleted", false},
		{"item.restore", `{"key":"abc-1"}`, "item.restored", true},
	} {
		r.do("", c.id, c.args)
		if got := strings.Contains(r.read("item.list", `{"project":"ABC"}`), `"ABC-1"`); got != c.listed {
			t.Errorf("after %s %s: listed = %t", c.id, c.args, got)
		}
		if got := r.changes(); !slices.ContainsFunc(got, func(row string) bool { return strings.HasPrefix(row, c.row+" ") }) || len(got) != 1 {
			t.Errorf("rows of %s %s = %q, want %s", c.id, c.args, got, c.row)
		}
	}
	if got := r.refused("item.delete", `{"key":"ABC-9"}`); !strings.Contains(got, "no item ABC-9") {
		t.Errorf("an unknown item: %s", got)
	}
	r.do("", "item.create", `{"project":"ABC","title":"Child","parent":"ABC-1"}`)
	if got := r.refused("item.delete", `{"key":"ABC-1"}`); !strings.HasPrefix(got, "ABC-1 has sub-items.") {
		t.Errorf("an item with sub-items: %s", got)
	}
	r.do("", "item.update", `{"key":"ABC-2","parent":""}`)

	// The page of a deleted item reads it in full, with its files.
	file := r.do("", "item.attach", `{"key":"ABC-1","name":"a.txt","data":"Ynl0ZXM="}`)["id"].(string)
	r.do("claude s1", "item.delete", `{"key":"ABC-1"}`)
	got := r.read("item.get", `{"key":"abc-1","full":true}`)
	for _, want := range []string{`"title":"One"`, `"name":"a.txt"`, `"agent":"claude s1","at":"`, `"until":"`,
		`"can":["commentEdit","linkRemove","attachmentRemove","itemRemove"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("a deleted item = %s, want %s", got, want)
		}
	}
	if strings.Contains(got, "did not load") {
		t.Errorf("a deleted item has a false note: %s", got)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/item-files/"+file+"?key=ABC-1", nil))
	if w.Body.String() != "bytes" {
		t.Errorf("a file of a deleted item: %d %s", w.Code, w.Body)
	}
}

func TestDeleteLiveSession(t *testing.T) {
	r, _, live := partsRig(t)
	live["ABC-1"] = []work.SessionFact{{Agent: "claude", Machine: "mba", State: string(sessionbook.PhaseWorking)}}
	for _, id := range []string{"item.delete", "item.archive"} {
		if got := r.refused(id, `{"key":"ABC-1"}`); !strings.Contains(got, "live claude session on mba") {
			t.Errorf("%s: %s", id, got)
		}
	}
	live["ABC-1"][0].State = string(sessionbook.PhaseDone)
	r.do("", "item.delete", `{"key":"ABC-1"}`)
}

func TestAddStatus(t *testing.T) {
	r, _, _ := partsRig(t)
	r.do("", "project.addStatus", `{"project":"ABC","name":"Later","group":"backlog"}`)
	r.do("", "item.setStatus", `{"key":"ABC-1","status":"Later"}`)
	if v := r.view("ABC-1"); v.Status != "Later" {
		t.Errorf("status = %s", v.Status)
	}
}
