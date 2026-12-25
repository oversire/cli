package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

var pictureRE = regexp.MustCompile(`\]\((pic-\d+)\)`)

func picturesOf(markdown string) (out []string) {
	for _, m := range pictureRE.FindAllStringSubmatch(markdown, -1) {
		out = append(out, m[1])
	}
	return out
}

// pictured is a tracker with pictures in the Markdown. Its links do not load.
type pictured struct {
	*providertest.FakeTracker
	base string
}

func (pictured) Links(context.Context, wire.ItemRef) ([]string, error) {
	return nil, errors.New("no answer")
}

func (p pictured) AssetURL(_ context.Context, id string) (string, error) {
	return p.base + "/" + id, nil
}

func (pictured) AssetIDs(markdown string) []string { return picturesOf(markdown) }

// strict decodes the data of an action into the contract type: no unknown field.
func strict[T any](t *testing.T, r *rig, id, args string) (v T) {
	t.Helper()
	res, _ := r.call(id, args, false)
	if res.Status != wire.AppCallOK {
		t.Fatalf("%s: %s %s", id, res.Status, res.Summary)
	}
	if err := wire.Decode(res.Data, &v); err != nil {
		t.Fatalf("%s: %v\n%s", id, err, res.Data)
	}
	return v
}

func TestPageReads(t *testing.T) {
	r := newRig(t, func(f *providertest.FakeTracker) provider.Provider { return pictured{FakeTracker: f} })
	ctx := t.Context()
	projects, err := r.f.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := projects[0].Ref
	ref := wire.ItemRef{Project: p, ID: "i3", Key: "FAKE-3"}
	if _, err := r.f.Attach(ctx, ref, provider.Upload{Name: "a.png", MimeType: "image/png", Data: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Comment(ctx, ref, "![shot](pic-1)"); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Relate(ctx, ref, wire.RelationPatch{Add: []wire.ItemRelation{{Kind: wire.RelBlockedBy,
		Item: wire.ItemRef{Project: p, ID: "i1", Key: "FAKE-1"}}}}); err != nil {
		t.Fatal(err)
	}
	r.call("item.favorite", `{"key":"FAKE-3"}`, false)

	view := strict[wire.ItemView](t, r, "item.get", `{"key":"fake-3","full":true}`)
	got, err := json.Marshal([]any{view.Favorite, len(view.Comments), view.Images, view.Notes, view.Relations,
		view.ParentInfo, len(view.Siblings), view.Attachments[0].URL != ""})
	if err != nil {
		t.Fatal(err)
	}
	const want = `[true,2,{"pic-1":"/v1/item-images/pic-1?key=FAKE-3"},["The links did not load."],` +
		`[{"kind":"blockedBy","key":"FAKE-1","title":"Ship the fake","done":true}],` +
		`{"key":"FAKE-2","title":"Add the fake","status":"Todo","closed":false,"done":0,"total":1},1,true]`
	if string(got) != want {
		t.Errorf("view %s\nwant %s", got, want)
	}
	if plain := strict[wire.ItemView](t, r, "item.get", `{"key":"FAKE-3"}`); plain.Comments != nil || plain.ParentInfo != nil {
		t.Errorf("without full: %+v", plain)
	}

	// The rows of the list, and updatedSince.
	for _, tc := range []struct {
		args string
		keys []string
	}{
		{`{}`, []string{"FAKE-3", "FAKE-2", "FAKE-1"}},
		{`{"updatedSince":"2000-01-01"}`, []string{"FAKE-3", "FAKE-2", "FAKE-1"}},
		{`{"updatedSince":"` + time.Now().AddDate(1, 0, 0).Format(time.RFC3339) + `"}`, nil},
	} {
		var keys []string
		for _, row := range strict[wire.ItemList](t, r, "item.list", tc.args).Items {
			keys = append(keys, row.Key)
			if row.Key == "FAKE-2" && (row.SubTotal != 1 || row.SubDone != 0 || row.StatusID != "todo") {
				t.Errorf("row %+v", row)
			}
			if row.Key == "FAKE-3" && !row.Favorite {
				t.Errorf("row %+v", row)
			}
		}
		if !slices.Equal(keys, tc.keys) {
			t.Errorf("%s: %v", tc.args, keys)
		}
	}
	if res, _ := r.call("item.list", `{"updatedSince":"soon"}`, false); res.Status != wire.AppCallNotAllowed {
		t.Errorf("status %s", res.Status)
	}

	list := strict[wire.ProjectList](t, r, "project.list", `{}`)
	want2 := []wire.ProjectRow{{Identifier: "FAKE", Name: "Fake project", Account: "fake", Vendor: "fake-tracker",
		URL: "https://tracker.fake/FAKE", Open: 2, InProgress: 1}}
	if !slices.Equal(list.Projects, want2) {
		t.Errorf("projects %+v", list.Projects)
	}
}

func TestItemDraft(t *testing.T) {
	r := newRig(t, nil)
	engine := &fakeAI{}
	r.book.Add(work.NewDrafts(r.board, engine).Actions()...)
	const picked = `{"title":"\"Fix the window.\"","alternatives":["Fix the window","Repair it"],"project":"fake","reason":"The door project."}`
	for _, tc := range []struct {
		name, args, reply string
		err               error
		status            wire.AppCallStatus
		want              string // the data
		asked             []string
	}{
		{name: "a project is picked, then its fields", args: `{"mode":"draft","title":"window sticks"}`, reply: picked,
			want:  `{"title":"Fix the window","alternatives":["Repair it"],"project":"FAKE","reason":"The door project."}`,
			asked: []string{"- FAKE: Fake project", "- Priority: Urgent, High, Medium, Low"}},
		{name: "fields of a project", args: `{"mode":"draft","body":"x","project":"FAKE"}`,
			reply: "```json\n" + `{"title":"T","fields":{"priority":"high","Size":"XL"}}` + "\n```",
			want:  `{"title":"T","fields":{"Priority":"High"}}`, asked: []string{"- Priority: Urgent, High, Medium, Low"}},
		{name: "tidy", args: `{"mode":"tidy","body":"notes"}`, reply: "```\nClean notes.\n```", want: `{"body":"Clean notes."}`, asked: []string{""}},
		{name: "no engine", args: `{"mode":"tidy","body":"x"}`, err: ai.ErrNotConfigured, status: wire.AppCallNotAllowed},
		{name: "no title in the reply", args: `{"mode":"draft","title":"x"}`, reply: "{}", status: wire.AppCallNotAllowed},
		{name: "no note", args: `{"mode":"draft"}`, status: wire.AppCallNotAllowed},
		{name: "a bad mode", args: `{"mode":"other","title":"x"}`, status: wire.AppCallNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine.reply, engine.err, engine.got = tc.reply, tc.err, nil
			res, _ := r.call("item.draft", tc.args, false)
			if res.Status != cmpStatus(tc.status) {
				t.Fatalf("%s %s", res.Status, res.Summary)
			}
			if tc.want == "" {
				return
			}
			if string(res.Data) != tc.want {
				t.Errorf("data %s", res.Data)
			}
			for n, want := range tc.asked {
				c := engine.got[n].Input.Context
				if got := c["projects"] + c["fields"]; got != want {
					t.Errorf("call %d: %q", n, got)
				}
			}
			if len(engine.got) != len(tc.asked) {
				t.Errorf("calls %d", len(engine.got))
			}
		})
	}
}

func TestItemImages(t *testing.T) {
	png := "\x89PNG\r\n\x1a\n0000"
	assets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pic-2" {
			io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`)
			return
		}
		io.WriteString(w, png)
	}))
	defer assets.Close()
	r := newRig(t, func(f *providertest.FakeTracker) provider.Provider { return pictured{f, assets.URL} })
	projects, err := r.f.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ref := wire.ItemRef{Project: projects[0].Ref, ID: "i3", Key: "FAKE-3"}
	for _, id := range []string{"pic-1", "pic-2"} {
		if err := r.f.Comment(t.Context(), ref, "![shot]("+id+")"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	for _, route := range work.NewImages(r.board).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	for _, tc := range []struct {
		name, path string
		status     int
	}{
		{"a picture of a comment", "/v1/item-images/pic-1?key=fake-3", 200},
		{"SVG", "/v1/item-images/pic-2?key=FAKE-3", 415},
		{"an id that the item does not have", "/v1/item-images/pic-9?key=FAKE-3", 404},
		{"an item that is not there", "/v1/item-images/pic-1?key=FAKE-99", 404},
		{"no subject", "/v1/item-images/pic-1", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if tc.status == 200 && (w.Body.String() != png || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff") {
				t.Errorf("%v %q", w.Header(), w.Body)
			}
		})
	}
}
