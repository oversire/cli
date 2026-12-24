package work_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// full is a tracker with images, an attachment and a relation.
type full struct{ *providertest.FakeTracker }

func (full) AssetIDs(markdown string) []string {
	if strings.Contains(markdown, "](asset-1)") {
		return []string{"asset-1"}
	}
	return nil
}

func (full) AssetURL(_ context.Context, id string) (string, error) {
	return "https://tracker.fake/signed/" + id, nil
}

// readOnly is a tracker that gives the settings and changes none.
type readOnly struct {
	provider.Tracker
	provider.SettingsReader
}

type repos struct {
	ci   *providertest.FakeCI
	host *providertest.FakeCodeHost
}

func (r repos) CI(repo string) (provider.CIProvider, bool) { return r.ci, repo == "fake/app" }

func (r repos) Host(repo string) (provider.CodeHost, bool) { return r.host, repo == "fake/app" }

type jobLogs struct{}

func (jobLogs) Get(_ context.Context, _, jobID string, _ int, _ bool) (wire.CILogView, error) {
	return wire.CILogView{Lines: []string{"job " + jobID, "the build failed"}}, nil
}

// liveRig adds the actions of the client reads to the rig. wrap changes the tracker.
func liveRig(t *testing.T, wrap func(*providertest.FakeTracker) provider.Provider) *rig {
	t.Helper()
	r := newRig(t, func(f *providertest.FakeTracker) provider.Provider {
		ctx := t.Context()
		projects, _ := f.Projects(ctx)
		ref := func(id, key string) wire.ItemRef {
			return wire.ItemRef{Project: projects[0].Ref, ID: id, Key: key, URL: "https://tracker.fake/" + key}
		}
		if _, err := f.Attach(ctx, ref("i3", "FAKE-3"), provider.Upload{Name: "door.png", MimeType: "image/png", Data: []byte("png")}); err != nil {
			t.Fatal(err)
		}
		blocked := wire.RelationPatch{Add: []wire.ItemRelation{{Kind: wire.RelBlockedBy, Item: ref("i2", "FAKE-2")}}}
		if err := f.Relate(ctx, ref("i3", "FAKE-3"), blocked); err != nil {
			t.Fatal(err)
		}
		if wrap != nil {
			return wrap(f)
		}
		return full{f}
	})
	relations := work.NewRelations(r.board, filepath.Join(t.TempDir(), "relations.json"))
	r.book.Add(work.NewLive(r.board, relations, repos{providertest.NewFakeCI(), providertest.NewFakeCodeHost()}, jobLogs{},
		func(context.Context, string) ([]string, error) { return []string{}, nil }).Actions()...)
	return r
}

const fakeRef = `"ref":{"project":{"account":{"provider":"fake-tracker","id":"fake"},"id":"p1","key":"FAKE"},` +
	`"id":"i3","key":"FAKE-3","url":"https://tracker.fake/FAKE-3"}`

// TestMirrorRead compares the answer of each word with contract/fixtures/mirror-read. The app decodes the same files.
func TestMirrorRead(t *testing.T) {
	r := liveRig(t, nil)
	intake := func() string {
		_, data := r.call("mirror.read", `{"what":"intakeDetails","project":"fake/p1","intakeItems":[]}`, true)
		ids := []string{}
		for id := range data.(map[string]any)["rows"].(map[string]any) {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return `{"id":"in","workItemId":"` + ids[0] + `","name":"Intake one","createdAt":"2026-10-01T10:00:00Z"}`
	}()
	for _, c := range []struct{ word, args string }{
		{"comments", `"item":"fake-3"`},
		{"timeline", `"item":"i3"`},
		{"options", `"project":"fake/p1"`},
		{"labels", `"project":"fake/p1"`},
		{"links", `"item":"FAKE-3"`},
		{"item", `"item":"FAKE-3"`},
		{"intakeDetail", `"project":"fake/p1","intake":` + intake},
		{"intakeDetails", `"project":"fake/p1","intakeItems":[` + intake + `]`},
		{"intakeKeys", `"project":"fake/p1"`},
		{"projectSettings", `"project":"fake/p1"`},
		{"attachments", fakeRef},
		{"attachmentLink", fakeRef + `,"attachment":{"id":"a9","name":"door.png"}`},
		{"images", `"project":"fake/p1","markdown":"![door](asset-1)"`},
		{"changeFiles", `"repo":"fake/app","number":1`},
		{"commitMessage", `"repo":"fake/app","sha":"abc1234"`},
		{"run", `"repo":"fake/app","runId":"4"`},
		{"jobs", `"repo":"fake/app","runId":"4"`},
		{"failures", `"repo":"fake/app","runId":"4","jobs":[{"id":"4-build","name":"build","conclusion":"failure"}]`},
		{"jobLog", `"repo":"fake/app","jobId":"4-build"`},
		{"groomChanged", `"project":"fake/p1"`},
		{"relations", `"items":["FAKE-3","FAKE-99"]`},
	} {
		t.Run(c.word, func(t *testing.T) {
			r.t = t
			res, got := r.call("mirror.read", `{"what":"`+c.word+`",`+c.args+`}`, true)
			var want any
			raw, err := os.ReadFile("../contract/fixtures/mirror-read/" + c.word + ".json")
			if err == nil {
				err = json.Unmarshal(raw, &want)
			}
			if err != nil || res.Status != wire.AppCallOK || res.Summary != "Read." || !reflect.DeepEqual(want, got) {
				text, _ := json.MarshalIndent(got, "", "  ")
				t.Errorf("%s %q: %v\n%s", res.Status, res.Summary, err, text)
			}
		})
	}
}

func TestMirrorReadRefusesAndFalls(t *testing.T) {
	asBare := func(f *providertest.FakeTracker) provider.Provider { return bare{f} }
	asReadOnly := func(f *providertest.FakeTracker) provider.Provider { return readOnly{f, f} }
	noRef := strings.Replace(fakeRef, `"id":"p1"`, `"id":"p9"`, 1)
	for _, c := range []struct {
		name, args string
		wrap       func(*providertest.FakeTracker) provider.Provider
		summary    string // of a refusal
		rows       string // of a read that works
	}{
		{name: "unknown word", args: `"what":"nothing"`, summary: "mirror.read has no read nothing."},
		{name: "comments", args: `"what":"comments","item":"FAKE-99"`, summary: "OverSire has no loaded item FAKE-99."},
		{name: "timeline", args: `"what":"timeline","item":"FAKE-99"`, summary: "OverSire has no loaded item FAKE-99."},
		{name: "links", args: `"what":"links","item":"FAKE-99"`, summary: "OverSire has no loaded item FAKE-99."},
		{name: "item", args: `"what":"item","item":"FAKE-99"`, summary: "OverSire has no loaded item FAKE-99."},
		{name: "labels", args: `"what":"labels","project":"NOPE"`, summary: "OverSire has no loaded project NOPE."},
		{name: "labels of a bare tracker", args: `"what":"labels","project":"FAKE"`, wrap: asBare, summary: "Fake has no labels."},
		{name: "intake item", args: `"what":"intakeDetail","project":"FAKE"`, summary: "Give the intake item."},
		{name: "intake items", args: `"what":"intakeDetails","project":"FAKE"`, summary: "Give the intake items."},
		{name: "item ref", args: `"what":"attachments"`, summary: "Give the item ref."},
		{name: "project of the ref", args: `"what":"attachments",` + noRef, summary: "OverSire has no loaded project fake/p9."},
		{name: "file", args: `"what":"attachmentLink",` + fakeRef, summary: "Give the file."},
		{name: "repo of a commit", args: `"what":"commitMessage","repo":"no/app"`, summary: "no/app is not a repo of OverSire."},
		{name: "repo of files", args: `"what":"changeFiles","repo":"no/app"`, summary: "no/app is not a repo of OverSire."},
		{name: "repo of jobs", args: `"what":"jobs","repo":"no/app"`, summary: "no/app is not a repo of OverSire."},
		{name: "repo of a log", args: `"what":"jobLog","repo":"no/app"`, summary: "no/app is not a repo of OverSire."},
		{name: "jobs of failures", args: `"what":"failures","repo":"fake/app","runId":"4"`, summary: "Give the jobs."},
		{name: "options of an unknown project", args: `"what":"options","project":"NOPE"`, rows: `{"labels":[],"members":[]}`},
		{name: "links of a bare tracker", args: `"what":"links","item":"FAKE-3"`, wrap: asBare, rows: `[]`},
		{name: "images of a bare tracker", args: `"what":"images","project":"FAKE","markdown":"![a](asset-1)"`, wrap: asBare, rows: `"![a](asset-1)"`},
		{name: "settings with no editor", args: `"what":"projectSettings","project":"FAKE"`, wrap: asReadOnly, rows: `{"editable":[]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, got := liveRig(t, c.wrap).call("mirror.read", `{`+c.args+`}`, true)
			if c.summary != "" {
				if res.Status != wire.AppCallNotAllowed || res.Summary != c.summary {
					t.Errorf("%s %q", res.Status, res.Summary)
				}
				return
			}
			var want any
			if err := json.Unmarshal([]byte(c.rows), &want); err != nil {
				t.Fatal(err)
			}
			if res.Status != wire.AppCallOK || !holds(map[string]any{"rows": want}, got) {
				t.Errorf("%s %q %v", res.Status, res.Summary, got)
			}
		})
	}
}

// fresh reads the tracker again, not the record.
func TestMirrorReadFreshRelations(t *testing.T) {
	var f *providertest.FakeTracker
	r := liveRig(t, func(ft *providertest.FakeTracker) provider.Provider { f = ft; return ft })
	count := func(extra string) int {
		_, data := r.call("mirror.read", `{"what":"relations","items":["FAKE-3"]`+extra+`}`, true)
		return len(data.(map[string]any)["rows"].(map[string]any)["FAKE-3"].([]any))
	}
	first := count("")
	projects, _ := f.Projects(t.Context())
	ref := func(id, key string) wire.ItemRef { return wire.ItemRef{Project: projects[0].Ref, ID: id, Key: key} }
	add := wire.RelationPatch{Add: []wire.ItemRelation{{Kind: wire.RelBlockedBy, Item: ref("i1", "FAKE-1")}}}
	if err := f.Relate(t.Context(), ref("i3", "FAKE-3"), add); err != nil {
		t.Fatal(err)
	}
	if kept, fresh := count(""), count(`,"fresh":true`); first != 1 || kept != 1 || fresh != 2 {
		t.Errorf("first %d, kept %d, fresh %d", first, kept, fresh)
	}
}

// An item past the item limit is only in the index. The read goes to the tracker.
func TestMirrorReadItemOfTheIndex(t *testing.T) {
	r := liveRig(t, nil)
	s, _ := r.docs.Snapshot("fake/p1")
	s.Items = slices.DeleteFunc(s.Items, func(i provider.Item) bool { return i.Key == "FAKE-1" })
	if err := r.docs.PutProject(t.Context(), s.TrackerRead, nil); err != nil {
		t.Fatal(err)
	}
	r.board.Changed()
	res, got := r.call("mirror.read", `{"what":"item","item":"fake-1"}`, true)
	if res.Status != wire.AppCallOK || !holds(map[string]any{"rows": map[string]any{"key": "FAKE-1"}}, got) {
		t.Errorf("%s %q %v", res.Status, res.Summary, got)
	}
}

func TestAppRefresh(t *testing.T) {
	r := liveRig(t, nil)
	catalog := `{"projects":[{"summary":{"ref":{"account":{"provider":"fake-tracker","id":"fake"},"id":"p1","key":"FAKE"},"identifier":"FAKE"}}]}`
	if err := r.docs.PutCatalog(t.Context(), json.RawMessage(catalog)); err != nil {
		t.Fatal(err)
	}
	res, _ := r.call("app.refresh", `{}`, true)
	if res.Status != wire.AppCallOK || res.Summary != "Loaded again." || len(r.reads) != 1 || len(r.reads[0].Projects) != 1 {
		t.Errorf("%s %q %+v", res.Status, res.Summary, r.reads)
	}
}
