package artifact_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
)

// api sends a request of a loopback caller to the /v1 routes of the service of e. agent is the
// value of the agent header; "" is a person.
func api(t *testing.T, e *env, method, path, body, agent string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(webserver.AgentHeader, agent)
	r = r.WithContext(webserver.WithCaller(r.Context(), webserver.Caller{Loopback: true}))
	w := httptest.NewRecorder()
	v1Mux(e).ServeHTTP(w, r)
	return w
}

// commentOf decodes the comment of the answer of a route.
func commentOf(t *testing.T, w *httptest.ResponseRecorder) artifacts.Comment {
	t.Helper()
	var com artifacts.Comment
	if err := json.Unmarshal(w.Body.Bytes(), &com); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return com
}

// commentsOf decodes the comments of the answer of a list route.
func commentsOf(t *testing.T, w *httptest.ResponseRecorder) []artifacts.Comment {
	t.Helper()
	var out artifacts.CommentsListResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return out.Comments
}

// commentIDs gives the ids of a list of comments, separated by a space.
func commentIDs(list []artifacts.Comment) string {
	ids := make([]string, len(list))
	for i, com := range list {
		ids[i] = com.ID
	}
	return strings.Join(ids, " ")
}

// TestCommentRoutesV1: the /v1 comment routes. An agent adds an open comment and a person a
// pending one. ls filters by state and version. A reply names a saved version. Only a person
// resolves a thread.
func TestCommentRoutesV1(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>v2</p>"}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	path := "/v1/artifacts/" + rec.ID + "/comments"
	// With no version, the comment goes on the latest saved version.
	w := api(t, e, http.MethodPost, path, `{"oid":"cta-start","text":"What is this?"}`, "claude s1")
	if com := commentOf(t, w); w.Code != http.StatusCreated || com.ID != "c1" || com.State != artifacts.CommentOpen || com.Version != 2 ||
		com.AuthorKind != artifacts.AuthorAgent || com.Author != "claude s1" {
		t.Fatalf("%d %+v", w.Code, com)
	}
	// A person adds a pending comment on v1. Through the API a person is "you".
	w = api(t, e, http.MethodPost, path, `{"version":1,"oid":"cta-start","text":"Move this."}`, "")
	if com := commentOf(t, w); w.Code != http.StatusCreated || com.ID != "c2" || com.State != artifacts.CommentPending || com.Version != 1 || com.Author != "you" {
		t.Fatalf("%d %+v", w.Code, com)
	}
	// A comment needs a place, a saved version, and a board of the canvas of that version.
	for name, tc := range map[string]struct {
		body string
		code int
		want string
	}{
		"no place":   {`{"text":"x"}`, http.StatusBadRequest, "Give the place"},
		"no board":   {`{"board":"nope.html","text":"x"}`, http.StatusBadRequest, "is not a board"},
		"no version": {`{"oid":"cta-start","text":"x","version":9}`, http.StatusNotFound, "No version 9"},
	} {
		if w := api(t, e, http.MethodPost, path, tc.body, "claude s1"); w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// ls filters by state and version, by id or by name.
	for name, tc := range map[string]struct{ query, ids string }{
		"all":     {"", "c1 c2"},
		"open":    {"?state=open", "c1"},
		"pending": {"?state=pending&version=1", "c2"},
		"v2":      {"?version=2", "c1"},
		"name":    {"", "c1 c2"},
	} {
		p := path + tc.query
		if name == "name" {
			p = "/v1/artifacts/ui-preview/comments"
		}
		w := api(t, e, http.MethodGet, p, "", "")
		var out artifacts.CommentsListResult
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK || commentIDs(out.Comments) != tc.ids {
			t.Errorf("%s: %d %v %s", name, w.Code, err, w.Body)
		}
	}
	for query, code := range map[string]int{"?state=bogus": http.StatusBadRequest, "?version=0": http.StatusBadRequest, "?version=9": http.StatusNotFound} {
		if w := api(t, e, http.MethodGet, path+query, "", ""); w.Code != code {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
	// A reply names a saved version. The answer sets the thread to addressed.
	if w := api(t, e, http.MethodPost, "/v1/artifact-comments/c1/reply", `{"text":"It is the start button.","addressed":9}`, "claude s1"); w.Code != http.StatusNotFound {
		t.Errorf("a reply to an unknown version: %d %s", w.Code, w.Body)
	}
	w = api(t, e, http.MethodPost, "/v1/artifact-comments/c1/reply", `{"text":"It is the start button.","addressed":2}`, "claude s1")
	if com := commentOf(t, w); w.Code != http.StatusCreated || com.ID != "c3" || com.ParentID != "c1" || com.Addressed != 2 {
		t.Fatalf("%d %+v", w.Code, com)
	}
	if root, _ := e.comments.Get(context.Background(), "c1"); root.State != artifacts.CommentAddressed || root.Addressed != 2 {
		t.Fatalf("the root is not addressed: %+v", root)
	}
	// Only a person resolves a thread. A reply does not resolve.
	if w := api(t, e, http.MethodPost, "/v1/artifact-comments/c1/resolve", "", "claude s1"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "only a person resolves") {
		t.Errorf("the resolve of an agent: %d %s", w.Code, w.Body)
	}
	for path, code := range map[string]int{"/v1/artifact-comments/c3/resolve": http.StatusConflict, "/v1/artifact-comments/c9/resolve": http.StatusNotFound, "/v1/artifact-comments/c9/reply": http.StatusNotFound} {
		if w := api(t, e, http.MethodPost, path, `{"text":"x"}`, ""); w.Code != code {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if com := commentOf(t, api(t, e, http.MethodPost, "/v1/artifact-comments/c1/resolve", "", "")); com.ID != "c1" || com.State != artifacts.CommentResolved {
		t.Fatalf("the resolve of a person: %+v", com)
	}
}

// TestWebCommentRoutes: the comment routes of the owner page. The link token is the right to
// change the comments of its artifact. A page in progress takes no comment. The stream of the
// tray gets one comments frame after a reply. The submit makes one batch.
func TestWebCommentRoutes(t *testing.T) {
	e := newEnv(t, 0)
	one, two := putPage(t, e, "one"), putPage(t, e, "two")
	base, other := "/artifacts/"+one.LinkToken+"/comments", "/artifacts/"+two.LinkToken+"/comments"
	// The person of the browser writes a pending comment on the open version.
	w := post(t, e, base, `{"version":1,"anchor":{"element":{"oid":"cta-start","tag":"button","text":"Get started"}},"text":"Move this."}`)
	if com := commentOf(t, w); w.Code != http.StatusCreated || com.ID != "c1" || com.State != artifacts.CommentPending || com.AuthorKind != artifacts.AuthorUser ||
		com.Author != e.comments.Owner() || com.Anchor.Element == nil || com.Anchor.Element.Text != "Get started" {
		t.Fatalf("%d %+v", w.Code, com)
	}
	// A page in progress has version 0 and takes no comment.
	if w := post(t, e, base, `{"version":0,"anchor":{"element":{"oid":"x"}},"text":"x"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "state in progress") {
		t.Errorf("a comment on a state in progress: %d %s", w.Code, w.Body)
	}
	// A comment of another artifact answers 404. The other artifact has its own empty list.
	for op, body := range map[string]string{"/edit": `{"text":"x"}`, "/delete": "", "/resolve": ""} {
		if w := post(t, e, other+"/c1"+op, body); w.Code != http.StatusNotFound {
			t.Errorf("the %s of a comment of another artifact: %d %s", op, w.Code, w.Body)
		}
	}
	if w := get(t, e, other); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"comments":[]}` {
		t.Errorf("the list of the other artifact: %d %s", w.Code, w.Body)
	}
	// The person edits the pending comment. The submit sends it as one batch. A second submit
	// has no pending comment.
	if com := commentOf(t, post(t, e, base+"/c1/edit", `{"text":"Move this, please."}`)); com.Text != "Move this, please." || com.Revision != 2 {
		t.Fatalf("the edit: %+v", com)
	}
	w = post(t, e, base+"/submit", `{"version":1,"note":"Please look."}`)
	var b artifacts.Batch
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || w.Code != http.StatusCreated || b.ID != "b1" || !reflect.DeepEqual(b.Comments, []string{"c1"}) ||
		b.Author != e.comments.Owner() {
		t.Fatalf("the submit: %d %v %+v", w.Code, err, b)
	}
	if w := post(t, e, base+"/submit", `{"version":1}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid"`) {
		t.Errorf("the second submit: %d %s", w.Code, w.Body)
	}
	// The stream of the tray gets one comments frame after the reply of an agent.
	stream := openStream(t, e, base+"/stream")
	if w := api(t, e, http.MethodPost, "/v1/artifact-comments/c1/reply", `{"text":"Moved."}`, "claude s1"); w.Code != http.StatusCreated {
		t.Fatalf("the reply: %d %s", w.Code, w.Body)
	}
	if event, data := stream.next(t); event != "comments" || !strings.Contains(data, `"comment":"c2"`) || !strings.Contains(data, `"artifact_id":"`+one.ID+`"`) {
		t.Fatalf("the stream: %q %q", event, data)
	}
	// The list has the thread and its reply. The person resolves the thread with the token.
	if list := commentIDs(commentsOf(t, get(t, e, base))); list != "c1 c2" {
		t.Fatalf("the list: %s", list)
	}
	if com := commentOf(t, post(t, e, base+"/c1/resolve", "")); com.ID != "c1" || com.State != artifacts.CommentResolved {
		t.Fatalf("the resolve: %+v", com)
	}
	// A pending comment goes away with a delete.
	post(t, e, base, `{"version":1,"anchor":{"element":{"oid":"cta-start"}},"text":"Scratch"}`)
	if w := post(t, e, base+"/c3/delete", ""); w.Code != http.StatusNoContent {
		t.Errorf("the delete: %d %s", w.Code, w.Body)
	}
	if _, err := e.comments.Get(context.Background(), "c3"); !app.NotFound.Of(err) {
		t.Errorf("the deleted comment is still there: %v", err)
	}
	// An unknown token is 404 on each route.
	for path, body := range map[string]string{"": "", "/stream": "", "/c1/resolve": "", "/submit": `{"version":1}`} {
		if w := post(t, e, "/artifacts/nope/comments"+path, body); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := get(t, e, "/artifacts/nope/comments"); w.Code != http.StatusNotFound {
		t.Errorf("the list of an unknown token: %d", w.Code)
	}
}

// TestWebCommentAnchoredRoute: a POST with the token of the owner keeps the report of a page, and the stream of the
// tray gets a frame. A second report changes nothing: the first report of a page wins. An unknown token and a version
// that is not there are 404. A bad body, a bad status, a comment of another artifact and the version of the origin
// are 400.
func TestWebCommentAnchoredRoute(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{"index.html": pageV1})
	e.put(artifact.ArtifactPut{Dir: dir, Name: "one", Tickets: []string{"ACME-142"}})
	one, _ := e.svc.Book().ByName("one")
	com := openComment(t, e, one.ID, 1, "a")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV2}), Name: "one", Tickets: []string{"ACME-142"}})
	<-e.svc.Reanchor().Kick(one.ID)
	e.put(artifact.ArtifactPut{Dir: dir, Name: "two", Tickets: []string{"ACME-142"}})
	two, _ := e.svc.Book().ByName("two")
	other := openComment(t, e, two.ID, 1, "a")
	base := "/artifacts/" + one.LinkToken + "/comments"
	stream := openStream(t, e, base+"/stream")
	report := `{"version":2,"reports":[{"comment_id":"` + com.ID + `","status":"changed","anchor":{"element":{"oid":"a","tag":"button","box":{"x":1,"y":2,"w":3,"h":4}}},"changes":["box"]}]}`
	if w := post(t, e, base+"/anchored", report); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"changed":1}` {
		t.Fatalf("the report: %d %s", w.Code, w.Body)
	}
	if event, data := stream.next(t); event != "comments" || data != `{"artifact_id":"`+one.ID+`","comment":"","state":"","revision":0}` {
		t.Fatalf("the stream: %q %q", event, data)
	}
	// The tray reads the row of the layout.
	list := commentsOf(t, get(t, e, base+"?all_versions=1"))
	if m := list[0].Match; len(list) != 1 || m == nil || m.Status != artifacts.AnchorChanged || m.Check != artifacts.CheckLayout || m.Changes[0] != "box" ||
		m.Anchor == nil || m.Anchor.Element.Box.Y != 2 {
		t.Fatalf("the list: %+v", list)
	}
	if w := post(t, e, base+"/anchored", `{"version":2,"reports":[{"comment_id":"`+com.ID+`","status":"same"}]}`); w.Code != http.StatusOK ||
		strings.TrimSpace(w.Body.String()) != `{"changed":0}` {
		t.Fatalf("the second report: %d %s", w.Code, w.Body)
	}
	if w := post(t, e, "/artifacts/nope/comments/anchored", report); w.Code != http.StatusNotFound {
		t.Errorf("an unknown token: %d %s", w.Code, w.Body)
	}
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"a version that is not there":   {`{"version":9,"reports":[]}`, http.StatusNotFound},
		"a bad body":                    {`{bad`, http.StatusBadRequest},
		"a bad status":                  {`{"version":2,"reports":[{"comment_id":"` + com.ID + `","status":"bogus"}]}`, http.StatusBadRequest},
		"the version of the origin":     {`{"version":1,"reports":[{"comment_id":"` + com.ID + `","status":"same"}]}`, http.StatusBadRequest},
		"a comment of another artifact": {`{"version":2,"reports":[{"comment_id":"` + other.ID + `","status":"same"}]}`, http.StatusBadRequest},
	} {
		if w := post(t, e, base+"/anchored", tc.body); w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, tc.code)
		}
	}
}

// TestWebCommentsAllVersions: the list of the tray with all_versions=1 holds the threads of each version, newest
// first, with the match of each root in the version of in. With no in, it is the latest version. The list with no
// all_versions keeps the order of the ids. The /v1 list takes in too.
func TestWebCommentsAllVersions(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV1}), Name: "one", Tickets: []string{"ACME-142"}})
	one, _ := e.svc.Book().ByName("one")
	first := openComment(t, e, one.ID, 1, "a")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV2}), Name: "one", Tickets: []string{"ACME-142"}})
	second := openComment(t, e, one.ID, 2, "c")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV3}), Name: "one", Tickets: []string{"ACME-142"}})
	<-e.svc.Reanchor().Kick(one.ID)
	base := "/artifacts/" + one.LinkToken + "/comments"
	// In v3, the thread of v1 is at its new place, and the thread of v2 is gone.
	list := commentsOf(t, get(t, e, base+"?all_versions=1&in=3"))
	if commentIDs(list) != second.ID+" "+first.ID || list[1].Match == nil || list[1].Match.Status != artifacts.AnchorSame || list[1].Match.Version != 3 ||
		list[0].Match == nil || list[0].Match.Status != artifacts.AnchorMissing || !list[0].Orphaned || list[1].Orphaned {
		t.Fatalf("the list: %+v", list)
	}
	// With no in, the match is for the latest version.
	if list := commentsOf(t, get(t, e, base+"?all_versions=1")); commentIDs(list) != second.ID+" "+first.ID || list[0].Match == nil || !list[0].Orphaned {
		t.Fatalf("the list with no in: %+v", list)
	}
	// A thread at the version of in has no match.
	if list := commentsOf(t, get(t, e, base+"?all_versions=1&in=2")); list[0].Match != nil || list[1].Match == nil || list[1].Match.Version != 2 {
		t.Fatalf("the list in v2: %+v", list)
	}
	if list := commentsOf(t, get(t, e, base)); commentIDs(list) != first.ID+" "+second.ID || list[0].Match == nil || list[0].Match.Version != 3 {
		t.Fatalf("the list with no all_versions: %+v", list)
	}
	for query, code := range map[string]int{"?all_versions=1&in=9": http.StatusNotFound, "?all_versions=1&in=x": http.StatusBadRequest} {
		if w := get(t, e, base+query); w.Code != code || !strings.Contains(w.Body.String(), `"code":"`) {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
	// The /v1 list filters by version and gives the match in in.
	path := "/v1/artifacts/" + one.ID + "/comments"
	if w := api(t, e, http.MethodGet, path+"?version=1&in=2", "", ""); w.Code != http.StatusOK || commentIDs(commentsOf(t, w)) != first.ID ||
		commentsOf(t, w)[0].Match.Version != 2 {
		t.Fatalf("the /v1 list: %d %s", w.Code, w.Body)
	}
	for query, code := range map[string]int{"?in=9": http.StatusNotFound, "?in=0": http.StatusBadRequest} {
		if w := api(t, e, http.MethodGet, path+query, "", ""); w.Code != code {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
}

// TestServePageComments: an owner page gets the comments route with the number of its version and the route of the
// crops, and its CSP lets the page call the route and its children and load the crops. The stable page that frames
// the draft has version 0. A share page, a React page and a design system get no comment layer, so no crops.
func TestServePageComments(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	base := "/artifacts/" + rec.LinkToken
	cfg := pageConfig(t, e, base+"/v/1")
	if cfg.Comments == nil || cfg.Comments.URL != base+"/comments" || cfg.Comments.Version != 1 || cfg.Comments.Crop != base+"/comments/{comment}/crop.png" {
		t.Fatalf("comments %+v", cfg.Comments)
	}
	csp := get(t, e, base+"/v/1").Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, base+"/comments ") || !strings.Contains(csp, base+"/comments/") || !strings.Contains(csp, "img-src data: http://example.com/_t/ http://example.com"+base+"/comments/") {
		t.Fatalf("the CSP does not list the comments route and the crops: %q", csp)
	}
	if cfg := pageConfig(t, e, base); cfg.Comments == nil || cfg.Comments.Version != 0 {
		t.Fatalf("the page of the draft: %+v", cfg.Comments)
	}
	e.put(artifact.ArtifactPut{Dir: bundle(t, canvasFiles), Name: "flow"})
	if flow, _ := e.svc.Book().ByName("flow"); pageConfig(t, e, "/artifacts/"+flow.LinkToken+"/v/1").Comments == nil {
		t.Fatal("a canvas has no comment layer")
	}
	for _, kind := range []string{"react", artifact.KindDesignSystem} {
		rec.Kind = kind
		if err := e.svc.Book().Put(rec); err != nil {
			t.Fatal(err)
		}
		if pageConfig(t, e, base+"/v/1").Comments != nil {
			t.Fatalf("a page of the kind %s has a comment layer", kind)
		}
	}
	// A share page has no comment layer.
	se := tailnetEnv(t)
	putPage(t, se, "shared")
	share, _, err := se.svc.MakeShareLink(context.Background(), "shared", artifact.ArtifactShareNew{}, human)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := hostConfig(t, get(t, se, share.URL).Body.String()); cfg.Comments != nil {
		t.Fatalf("a share page has a comment layer: %+v", cfg.Comments)
	}
}

// TestCommentEvents: each change of a comment writes its event kind. No summary and no payload
// holds the text of a comment, and each row follows the catalog. An edit writes no event. The
// count of the row is the count of the threads that are not pending.
func TestCommentEvents(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	path, web := "/v1/artifacts/"+rec.ID+"/comments", "/artifacts/"+rec.LinkToken+"/comments"
	before, frames := len(e.events.rows), e.changes.count()
	api(t, e, http.MethodPost, path, `{"oid":"cta-start","text":"secret one"}`, "claude s1")
	api(t, e, http.MethodPost, path, `{"oid":"cta-start","text":"secret two"}`, "")
	if row := e.svc.List(artifact.Filter{}).Artifacts[0]; row.Comments != 1 {
		t.Fatalf("the row counts a pending comment: %+v", row)
	}
	post(t, e, web+"/c2/edit", `{"text":"secret three"}`)
	api(t, e, http.MethodPost, "/v1/artifact-comments/c1/reply", `{"text":"secret reply","addressed":1}`, "claude s1")
	api(t, e, http.MethodPost, "/v1/artifact-comments/c1/resolve", "", "")
	post(t, e, web+"/submit", `{"version":1,"note":"secret note"}`)

	added := e.events.of("artifact.comment.added")
	if len(added) != 2 || added[0].ActorType != event.ActorAgent || added[0].Actor != "claude s1" || added[0].Via != "cli" || added[0].Item != "ACME-142" ||
		added[0].Summary != "Added a comment (element) on ui-preview v1 of ACME-142" ||
		!strings.Contains(string(added[0].Payload), `"state":"open"`) || !strings.Contains(string(added[0].Payload), `"anchor":"element"`) ||
		added[1].ActorType != event.ActorHuman || !strings.Contains(string(added[1].Payload), `"state":"pending"`) {
		t.Fatalf("added %+v", added)
	}
	replied := e.events.of("artifact.comment.replied")
	if len(replied) != 1 || replied[0].ActorType != event.ActorAgent || replied[0].Summary != "Answered c1 on ui-preview of ACME-142 (addressed in v1)" ||
		string(replied[0].Payload) != `{"addressed":1,"comment":"c1","id":"`+rec.ID+`","name":"ui-preview","reply":"c3"}` {
		t.Fatalf("replied %+v", replied)
	}
	submitted := e.events.of("artifact.feedback.submitted")
	if len(submitted) != 1 || submitted[0].ActorType != event.ActorHuman || submitted[0].Summary != "Submitted 1 comment on ui-preview v1 of ACME-142" ||
		string(submitted[0].Payload) != `{"batch":"b1","count":1,"id":"`+rec.ID+`","name":"ui-preview","note":true,"version":1}` {
		t.Fatalf("submitted %+v", submitted)
	}
	if resolved := e.events.of("artifact.comment.resolved"); len(resolved) != 1 || resolved[0].Summary != "Resolved c1 on ui-preview v1 of ACME-142" ||
		string(resolved[0].Payload) != `{"comment":"c1","id":"`+rec.ID+`","name":"ui-preview","version":1}` {
		t.Fatalf("resolved %+v", resolved)
	}
	// The edit wrote no event, the old kind is gone, each row follows the catalog, and each
	// event sent a frame to the app. The reply is not a thread, so the row counts two.
	kinds := []string{"artifact.comment.added", "artifact.feedback.submitted", "artifact.comment.replied", "artifact.comment.resolved"}
	rows := 0
	for _, kind := range kinds {
		for _, row := range e.events.of(kind) {
			rows++
			if strings.Contains(row.Summary, "secret") || strings.Contains(string(row.Payload), "secret") {
				t.Errorf("%s holds the text of a comment: %s %s", kind, row.Summary, row.Payload)
			}
			if p := catalogProblems(t, row); len(p) > 0 {
				t.Errorf("%s: %v", kind, p)
			}
		}
	}
	if rows != 5 || len(e.events.rows) != before+rows || e.changes.count() != frames+rows || len(e.events.of("artifact.commented")) != 0 {
		t.Fatalf("rows %d of %d, frames %d of %d", rows, len(e.events.rows)-before, e.changes.count()-frames, rows)
	}
	if row := e.svc.List(artifact.Filter{}).Artifacts[0]; row.Comments != 2 {
		t.Fatalf("the row does not count the submitted threads: %+v", row)
	}
}

// TestPersonReplyEvents: the answer of a person to a thread writes the row of a new comment, with its thread.
// Only the answer of an agent writes artifact.comment.replied.
func TestPersonReplyEvents(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	api(t, e, http.MethodPost, "/v1/artifacts/"+rec.ID+"/comments", `{"oid":"cta-start","text":"A thread."}`, "claude s1")
	before := len(e.events.rows)
	if w := api(t, e, http.MethodPost, "/v1/artifact-comments/c1/reply", `{"text":"Done."}`, ""); w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows := e.events.rows[before:]
	if len(rows) != 1 || rows[0].Kind != "artifact.comment.added" || rows[0].ActorType != event.ActorHuman ||
		rows[0].Summary != "Added a reply (element) on ui-preview v1 of ACME-142" || !strings.Contains(string(rows[0].Payload), `"parent":"c1"`) {
		t.Fatalf("rows %+v", rows)
	}
}

// TestCommentNewSnapshotTooLarge: the add of a comment takes a copy of the DOM of 2 MiB at most. A copy of one byte
// more is refused, and a copy on a reply too. The answer and the list never hold the copy.
func TestCommentNewSnapshotTooLarge(t *testing.T) {
	e := newEnv(t, 0)
	e.renderer()
	rec := putPage(t, e, "ui-preview")
	base := "/artifacts/" + rec.LinkToken + "/comments"
	add := func(in artifacts.CommentNewArgs) *httptest.ResponseRecorder {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return post(t, e, base, string(raw))
	}
	big := strings.Repeat("a", artifacts.MaxSnapshotBytes)
	for name, in := range map[string]artifacts.CommentNewArgs{
		"over 2 MiB": {Version: 1, Text: "Here.", Anchor: cta, Snapshot: &artifacts.DOMSnapshot{HTML: big + "a"}},
		"on a reply": {ParentID: "c1", Text: "Here.", Snapshot: &artifacts.DOMSnapshot{HTML: plainHTML}},
	} {
		if w := add(in); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	w := add(artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: cta, Snapshot: &artifacts.DOMSnapshot{HTML: big}})
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "snapshot") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := get(t, e, base); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "snapshot") || !strings.Contains(w.Body.String(), `"crop":{"state":"queued"}`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
