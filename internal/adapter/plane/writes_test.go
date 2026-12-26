package plane_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	issues = "POST " + p1 + "issues/"
	patchI = "PATCH " + p1 + "issues/i1/"
	intake = p1 + "intake-issues/i2/"
)

var asked = source.IntakeItem{ID: "n2", WorkItemID: "i2"}

func ptr[T any](v T) *T { return &v }

func TestWriteBodies(t *testing.T) {
	triage := func(a source.IntakeAction) func(tracker) error {
		return func(p tracker) error { return p.Triage(ctx, project, asked, a) }
	}
	status := func(body string) []string { return []string{"PATCH " + intake + "status/ " + body} }
	related := func(kind source.RelationKind, id string) source.ItemRelation {
		return source.ItemRelation{Kind: kind, Item: ref(id)}
	}
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	epic := source.Epic{ID: "m1", Project: project}
	for _, c := range []struct {
		name  string
		write func(tracker) error
		want  []string
		err   error
	}{
		{name: "an empty patch", write: func(p tracker) error { return p.Update(ctx, ref("i1"), source.ItemPatch{}) }},
		{name: "a patch that clears", write: func(p tracker) error {
			return p.Update(ctx, ref("i1"), source.ItemPatch{Parent: ptr(""), StartDate: ptr(""), DueDate: ptr(""),
				Assignees: []string{}, Labels: []string{}})
		}, want: []string{patchI + ` {"assignees":[],"labels":[],"parent":null,"start_date":null,"target_date":null}`}},
		{name: "a patch with values", write: func(p tracker) error {
			return p.Update(ctx, ref("i1"), source.ItemPatch{Title: ptr("New"), Status: ptr("s2"), Priority: ptr("low"),
				BodyMarkdown: ptr("**b**"), Parent: ptr("i2"), DueDate: ptr("2026-12-01"), Assignees: []string{"u1"}})
		}, want: []string{patchI + ` {"assignees":["u1"],"description_html":"<p><strong>b</strong></p>","name":"New","parent":"i2",` +
			`"priority":"low","state":"s2","target_date":"2026-12-01"}`}},
		{name: "a short draft", write: func(p tracker) error {
			made, err := p.Create(ctx, project, source.ItemDraft{Title: "T"})
			if made.Key != "ENG-101" || !strings.HasSuffix(made.URL, "/acme/browse/ENG-101/") {
				t.Error("the new ref:", made)
			}
			return err
		}, want: []string{issues + ` {"name":"T"}`}},
		{name: "a full draft", write: func(p tracker) error {
			_, err := p.Create(ctx, project, source.ItemDraft{Title: "T", BodyMarkdown: "x", Status: "s1", Priority: "high",
				Labels: []string{"l1"}, Parent: "i1", StartDate: "2026-11-01", DueDate: "2026-11-02"})
			return err
		}, want: []string{issues + ` {"description_html":"<p>x</p>","labels":["l1"],"name":"T","parent":"i1","priority":"high",` +
			`"start_date":"2026-11-01","state":"s1","target_date":"2026-11-02"}`}},
		{name: "a draft with an estimate", err: vendors.ErrUnsupported, write: func(p tracker) error {
			_, err := p.Create(ctx, project, source.ItemDraft{Title: "T", Estimate: "M"})
			return err
		}},
		{name: "an intake draft with an estimate", err: vendors.ErrUnsupported, write: func(p tracker) error {
			_, _, err := p.CreateIntake(ctx, project, source.ItemDraft{Title: "T", Estimate: "M"})
			return err
		}},
		{name: "a patch with an estimate", err: vendors.ErrUnsupported, write: func(p tracker) error {
			return p.Update(ctx, ref("i1"), source.ItemPatch{Estimate: ptr("M")})
		}},
		{name: "a comment", write: func(p tracker) error { return p.Comment(ctx, ref("i1"), "a <b>") },
			want: []string{issues + `i1/comments/ {"comment_html":"<p>a &lt;b&gt;</p>"}`}},
		{name: "a label", write: func(p tracker) error {
			_, err := p.CreateLabel(ctx, project, "ui", "#0072B2")
			return err
		}, want: []string{"POST " + p1 + `labels/ {"color":"#0072B2","name":"ui"}`}},
		{name: "a link", write: func(p tracker) error { return p.AddLink(ctx, ref("i1"), "https://x.dev", "Spec") },
			want: []string{issues + `i1/links/ {"title":"Spec","url":"https://x.dev"}`}},
		{name: "accept", write: triage(source.IntakeAction{Kind: "accept"}), want: status(`{"status":1}`)},
		{name: "decline", write: triage(source.IntakeAction{Kind: "decline"}), want: status(`{"status":-1}`)},
		{name: "pending", write: triage(source.IntakeAction{Kind: "pending"}), want: status(`{"status":-2}`)},
		{name: "snooze", write: triage(source.IntakeAction{Kind: "snooze", Until: time.Date(2026, 11, 1, 10, 0, 0, 5, time.FixedZone("", 3600))}),
			want: status(`{"snoozed_till":"2026-11-01T09:00:00Z","status":0}`)},
		{name: "duplicate", write: triage(source.IntakeAction{Kind: "duplicate", DuplicateOf: "i1"}),
			want: status(`{"duplicate_to":"i1","status":2}`)},
		{name: "delete", write: triage(source.IntakeAction{Kind: "delete"}), want: []string{"DELETE " + intake}},
		{name: "an unknown action", write: triage(source.IntakeAction{Kind: "nope"}), err: vendors.ErrUnsupported},
		{name: "an intake update", write: triage(source.IntakeAction{Kind: "update", Patch: source.ItemPatch{Title: ptr("New")},
			Relations: []source.ItemRelation{related(source.RelRelatesTo, "i1")}}),
			want: []string{"PATCH " + p1 + `issues/i2/ {"name":"New"}`, "POST " + p1 + `work-items/i2/relations/ {"issues":["i1"],"relation_type":"relates_to"}`}},
		{name: "relations", write: func(p tracker) error {
			return p.Relate(ctx, ref("i1"), source.RelationPatch{
				Add:    []source.ItemRelation{related(source.RelRelatesTo, "i2"), related(source.RelBlocks, "i3"), related(source.RelBlocks, "i4")},
				Remove: []source.ItemRelation{related(source.RelBlocks, "i6"), related(source.RelDuplicate, "i5"), related(source.RelBlockedBy, "i6")}})
		}, want: []string{
			"POST " + p1 + `work-items/i1/relations/ {"issues":["i3","i4"],"relation_type":"blocking"}`,
			"POST " + p1 + `work-items/i1/relations/ {"issues":["i2"],"relation_type":"relates_to"}`,
			"POST " + p1 + `work-items/i1/relations/remove/ {"related_issue":"i5"}`,
			"POST " + p1 + `work-items/i1/relations/remove/ {"related_issue":"i6"}`,
		}},
		{name: "a new epic", write: func(p tracker) error {
			_, err := p.CreateEpic(ctx, project, source.EpicDraft{Title: "E"})
			return err
		}, want: []string{"POST " + p1v2 + `modules/ {"name":"E","status":"planned"}`}},
		{name: "a full new epic", write: func(p tracker) error {
			_, err := p.CreateEpic(ctx, project, source.EpicDraft{Title: "E", Goal: "G", Lead: "u1", State: source.EpicCanceled,
				StartDate: day, TargetDate: day})
			return err
		}, want: []string{"POST " + p1v2 + `modules/ {"description":"G","lead_id":"u1","name":"E","start_date":"2026-11-30",` +
			`"status":"cancelled","target_date":"2026-11-30"}`}},
		{name: "an epic that clears", write: func(p tracker) error {
			_, err := p.UpdateEpic(ctx, epic, source.EpicPatch{Goal: ptr(""), Lead: ptr(""), StartDate: &time.Time{}, TargetDate: &time.Time{}})
			return err
		}, want: []string{"PATCH " + p1v2 + `modules/m1/ {"description":"","lead_id":null,"start_date":null,"target_date":null}`}},
		{name: "an empty epic patch", write: func(p tracker) error {
			got, err := p.UpdateEpic(ctx, epic, source.EpicPatch{})
			if got.Title != "Alpha" {
				t.Error("the read:", got.Title)
			}
			return err
		}},
		{name: "no epic", write: func(p tracker) error { return p.SetEpic(ctx, ref("i1"), "") },
			want: []string{"POST " + p1v2 + `modules/m1/work-items/ {"remove":["i1"]}`}},
		{name: "settings", write: func(p tracker) error {
			return p.UpdateSettings(ctx, project, source.SettingsPatch{Name: ptr("New"), Description: ptr("**b**"), Lead: ptr(""),
				DefaultAssignee: ptr("u1"), Visibility: ptr("public"), Logo: &source.ProjectLogo{Kind: "emoji", Value: "⭐️"},
				Features:  map[string]bool{"iterations": true, "modules": false, "intake": true, "pages": false, "timeTracking": true, "estimates": false},
				NewLabels: []source.LabelDraft{{Name: "ui", Color: "#000"}}})
		}, want: []string{"PATCH " + p1 + ` {"cycle_view":true,"default_assignee":"u1","description_html":"<p><strong>b</strong></p>",` +
			`"estimate":null,"intake_view":true,"is_time_tracking_enabled":true,"logo_props":{"emoji":{"value":"11088-65039"},"in_use":"emoji"},` +
			`"module_view":false,"name":"New","network":2,"page_view":false,"project_lead":null}`,
			"POST " + p1 + `labels/ {"color":"#000","name":"ui"}`}},
		{name: "an icon, private, estimates on", write: func(p tracker) error {
			return p.UpdateSettings(ctx, project, source.SettingsPatch{Visibility: ptr("private"), Features: map[string]bool{"estimates": true},
				Logo: &source.ProjectLogo{Kind: "icon", Value: "bolt", Color: "#e9a21a"}})
		}, want: []string{"PATCH " + p1 + ` {"logo_props":{"icon":{"color":"#e9a21a","name":"bolt"},"in_use":"icon"},"network":0}`}},
		{name: "a logo with no kind", write: func(p tracker) error {
			return p.UpdateSettings(ctx, project, source.SettingsPatch{Logo: &source.ProjectLogo{}})
		}, want: []string{"PATCH " + p1 + ` {"logo_props":{}}`}},
		{name: "an image logo", err: vendors.ErrUnsupported, write: func(p tracker) error {
			return p.UpdateSettings(ctx, project, source.SettingsPatch{Logo: &source.ProjectLogo{Kind: "image"}})
		}},
		{name: "empty settings", write: func(p tracker) error { return p.UpdateSettings(ctx, project, source.SettingsPatch{}) }},
		{name: "a webhook", write: func(p tracker) error {
			_, err := p.RegisterWebhook(ctx, "https://relay.dev/plane/acme")
			return err
		}, want: []string{"POST " + v2 + `/webhooks/ {"content_type":"application/json","is_active":true,"name":"OverSire relay",` +
			`"scopes":["project.created","project.updated","project.archived","project.deleted","workitem.created","workitem.updated",` +
			`"workitem.archived","workitem.deleted","workitem.comment.created","workitem.comment.updated","workitem.comment.deleted"],` +
			`"url":"https://relay.dev/plane/acme"}`}},
	} {
		s, _, p := start(t)
		if err := c.write(p); !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := s.written(); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %s\nwant %s", c.name, strings.Join(got, "\n     "), strings.Join(c.want, "\n     "))
		}
	}
}

func TestAssignMe(t *testing.T) {
	for _, c := range []struct {
		name      string
		assignees []string
		want      []string
	}{
		{"not there", []string{"u2"}, []string{patchI + ` {"assignees":["u2","u1"]}`}},
		{"there already", []string{"u2", "u1"}, nil},
	} {
		s, _, p := start(t)
		s.set(p1+"issues/", item("i1", 1, "s1", 10, "assignees", c.assignees))
		if err := p.(source.SelfAssigner).AssignMe(ctx, ref("i1")); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := s.written(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %s", c.name, got)
		}
	}
}

// counted counts the calls that get no answer.
type counted struct{ calls *int }

func (c counted) Do(r *http.Request) (*http.Response, error) {
	*c.calls++
	return hang{}.Do(r)
}

func TestWriteNotRepeated(t *testing.T) {
	address := "https://api.plane.so/api/v1/workspaces/acme/projects/P1/issues/i1/comments/"
	a := vendors.Account{ID: account, Token: token}
	for _, c := range []struct {
		name    string
		answers []adaptertest.Answer
		calls   int
		err     error
	}{
		{"500", []adaptertest.Answer{{Status: 500}, {Status: 201}}, 1, vendors.ErrVendor},
		{"429", []adaptertest.Answer{{Status: 429}, {Status: 201, Body: `{}`}}, 2, nil},
	} {
		answers := adaptertest.NewAnswers()
		answers.On("POST", address, c.answers...)
		err := build(t, a, env(answers, newClock())).Comment(ctx, ref("i1"), "x")
		if n := len(answers.Requests()); n != c.calls || !errors.Is(err, c.err) {
			t.Errorf("%s: %d calls, %v", c.name, n, err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		e := plane.Env{HTTP: counted{&calls}, Gates: vendors.NewGates(vendors.GatesOptions{}), Now: time.Now, Log: slog.New(slog.DiscardHandler)}
		if err := build(t, a, e).Comment(ctx, ref("i1"), "x"); calls != 1 || !errors.Is(err, vendors.ErrTransport) {
			t.Errorf("timeout: %d calls, %v", calls, err)
		}
	})
}

// during runs a write after Plane answered the first index read, before the tracker gets that answer.
type during struct{ write *func() }

func (d during) Do(r *http.Request) (*http.Response, error) {
	resp, err := client.Do(r)
	if write := *d.write; write != nil && strings.Contains(r.URL.RawQuery, "last_activity_at") {
		*d.write = nil
		write()
	}
	return resp, err
}

func TestReadAfterWrite(t *testing.T) {
	title := func(want string) func([]source.Item, []source.Epic) bool {
		return func(items []source.Item, _ []source.Epic) bool {
			return slices.ContainsFunc(items, func(i source.Item) bool { return i.Title == want })
		}
	}
	first := func(f func(source.Item) bool) func([]source.Item, []source.Epic) bool {
		return func(items []source.Item, _ []source.Epic) bool {
			return slices.ContainsFunc(items, func(i source.Item) bool { return i.ID == "i1" && f(i) })
		}
	}
	moved := first(func(i source.Item) bool { return i.ActivityAt.Hour() == 12 })
	rename := func(p tracker) error { return p.Update(ctx, ref("i1"), source.ItemPatch{Title: ptr("New")}) }
	for _, c := range []struct {
		name  string
		lost  string
		write func(tracker) error
		seen  func([]source.Item, []source.Epic) bool
	}{
		{name: "create", write: func(p tracker) error {
			_, err := p.Create(ctx, project, source.ItemDraft{Title: "New"})
			return err
		}, seen: title("New")},
		{name: "update", write: rename, seen: title("New")},
		{name: "a lost answer", lost: "issues/i1", write: func(p tracker) error {
			if err := rename(p); !errors.Is(err, vendors.ErrVendor) {
				return errors.New("no error")
			}
			return nil
		}, seen: title("New")},
		{name: "comment", write: func(p tracker) error { return p.Comment(ctx, ref("i1"), "x") }, seen: moved},
		{name: "link", write: func(p tracker) error { return p.AddLink(ctx, ref("i1"), "https://x.dev", "x") }, seen: moved},
		{name: "relation", write: func(p tracker) error {
			return p.Relate(ctx, ref("i1"), source.RelationPatch{Add: []source.ItemRelation{{Kind: source.RelBlocks, Item: ref("i2")}}})
		}, seen: moved},
		{name: "attachment", write: func(p tracker) error {
			_, err := p.Attach(ctx, ref("i1"), source.Upload{Name: "a.txt", MimeType: "text/plain", Data: []byte("a")})
			return err
		}, seen: moved},
		{name: "an accepted intake item", write: func(p tracker) error {
			_, made, err := p.CreateIntake(ctx, project, source.ItemDraft{Title: "New"})
			if err != nil {
				return err
			}
			if _, err := p.Items(ctx, project, time.Time{}, 50); err != nil {
				return err
			}
			return p.Triage(ctx, project, made, source.IntakeAction{Kind: "accept"})
		}, seen: title("New")},
		{name: "set epic", write: func(p tracker) error { return p.SetEpic(ctx, ref("i1"), "") },
			seen: first(func(i source.Item) bool { return i.EpicID == "" })},
		{name: "a new epic", write: func(p tracker) error {
			_, err := p.CreateEpic(ctx, project, source.EpicDraft{Title: "Beta"})
			return err
		}, seen: func(_ []source.Item, e []source.Epic) bool { return len(e) == 2 }},
		{name: "a changed epic", write: func(p tracker) error {
			_, err := p.UpdateEpic(ctx, source.Epic{ID: "m1", Project: project}, source.EpicPatch{State: ptr(source.EpicDone)})
			return err
		}, seen: func(_ []source.Item, e []source.Epic) bool { return len(e) == 1 && e[0].State == source.EpicDone }},
		{name: "Modules off", write: func(p tracker) error {
			return p.UpdateSettings(ctx, project, source.SettingsPatch{Features: map[string]bool{"modules": false}})
		}, seen: func(_ []source.Item, e []source.Epic) bool { return e == nil }},
	} {
		s, _, p := start(t)
		read := func() ([]source.Item, []source.Epic) {
			items, err := p.Items(ctx, project, time.Time{}, 50)
			check(t, err)
			epics, err := p.Epics(ctx, project)
			if !errors.Is(err, vendors.ErrUnsupported) {
				check(t, err)
			}
			return items, epics
		}
		if items, epics := read(); c.seen(items, epics) {
			t.Errorf("%s: seen before the write", c.name)
		}
		s.lost = c.lost
		check(t, c.write(p))
		if items, epics := read(); !c.seen(items, epics) {
			t.Errorf("%s: not seen after the write: %v %v", c.name, items, epics)
		}
	}

	// An index read that began before the write is not kept.
	s := newServer(t)
	var write func()
	p := build(t, acct(s.url), env(during{&write}, newClock()))
	write = func() { check(t, p.Comment(vendors.WithUser(ctx), ref("i1"), "x")) }
	for range 2 {
		_, err := p.Index(ctx, project)
		check(t, err)
	}
	if n := count(s.taken(), "issues/?fields"); n != 2 {
		t.Errorf("a read during a write: %d index reads", n)
	}
}

// recorded is the answer of a fixture file.
func recorded(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".json")
	check(t, err)
	return string(data)
}

const (
	recordedProject = "9ba476d7-ad30-44cf-b9ef-3fa1e42ed926"
	recordedWork    = "553b085e-f612-47c9-8432-d754e14b9b1c"
	recordedAsset   = "02117ec0-db93-479b-a6c8-02d8cc4a27c6"
	storage         = "https://planefs-uploads.s3.amazonaws.com/"
)

func TestIntakeOff(t *testing.T) {
	address := host + "/projects/" + recordedProject + "/"
	p1 := vendors.ProjectRef{Account: ocral.Account, ID: recordedProject, Key: "OVERSIRE"}
	for _, c := range []struct{ project, code, want string }{
		{"project-intake-off", vendors.CodeIntakeOff, "Intake is off for OVERSIRE in Plane."},
		{"project", "400", "Plane: bad name"},
	} {
		answers, p := fixtures(t, map[string]string{address: c.project})
		answers.On("POST", address+"intake-issues/", adaptertest.Answer{Status: 400, Body: `{"error":"bad name"}`})
		_, _, err := p.CreateIntake(ctx, p1, source.ItemDraft{Title: "x"})
		if err == nil || err.Error() != c.want || vendors.Code(err) != c.code {
			t.Errorf("%s: %v", c.project, err)
		}
	}

	answers, p := fixtures(t, map[string]string{})
	answers.On("POST", address+"intake-issues/", adaptertest.Answer{Body: recorded(t, "intake-create")})
	item, made, err := p.CreateIntake(ctx, p1, source.ItemDraft{Title: "x"})
	check(t, err)
	equal(t, "created", []string{item.Key, item.ID, made.ID, made.WorkItemID},
		`["OVERSIRE-118","`+recordedWork+`","37259b68-394f-41dd-a45d-d1adf005d688","`+recordedWork+`"]`)
}

func TestSetEpic(t *testing.T) {
	add := "POST " + p1v2 + `modules/m2/work-items/ {"add":["i1"]}`
	remove := "POST " + p1v2 + `modules/m1/work-items/ {"remove":["i1"]}`
	for _, c := range []struct {
		name, epic, fail string
		want             []string
		err              error
		left             string // the modules of i1
	}{
		{name: "another epic", epic: "m2", want: []string{add, remove}, left: `["m2"]`},
		{name: "the same epic", epic: "m1", left: `["m1"]`},
		{name: "a failed add", epic: "m2", fail: "modules/m2/", err: vendors.ErrVendor, left: `["m1"]`},
		{name: "an epic of another project", epic: "zz", err: vendors.ErrUnsupported, left: `["m1"]`},
	} {
		s, _, p := start(t)
		s.set(p1v2+"modules/", obj{"id": "m1", "name": "A"}, obj{"id": "m2", "name": "B"})
		s.set(p1v2+"work-items/", obj{"id": "i1", "module_ids": []string{"m1"}})
		if c.fail != "" {
			s.fail(c.fail, 500, `{}`)
		}
		if err := p.SetEpic(ctx, ref("i1"), c.epic); !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := s.written(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", c.name, got)
		}
		equal(t, c.name, s.lists[p1v2+"work-items/"][0]["module_ids"], c.left)
	}

	s, _, p := start(t)
	s.object(p1, obj{"id": "P1", "identifier": "ENG", "module_view": false})
	_, errCreate := p.CreateEpic(ctx, project, source.EpicDraft{Title: "x"})
	_, errUpdate := p.UpdateEpic(ctx, source.Epic{ID: "m1", Project: project}, source.EpicPatch{Title: ptr("x")})
	for i, err := range []error{errCreate, errUpdate, p.SetEpic(ctx, ref("i1"), "m1")} {
		if !errors.Is(err, vendors.ErrUnsupported) {
			t.Errorf("Modules off, write %d: %v", i, err)
		}
	}
	if got := s.written(); len(got) != 0 {
		t.Error("Modules off:", got)
	}
}

// form gives the parts of a multipart body, each as "name=value".
func form(t *testing.T, r *http.Request) []string {
	t.Helper()
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	check(t, err)
	out := []string{}
	for parts := multipart.NewReader(r.Body, params["boundary"]); ; {
		part, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			return out
		}
		check(t, err)
		data, err := io.ReadAll(part)
		check(t, err)
		name := part.FormName()
		if part.FileName() != "" {
			name += " " + part.FileName() + " " + part.Header.Get("Content-Type")
		}
		out = append(out, name+"="+string(data))
	}
}

func TestAttach(t *testing.T) {
	base := host2 + "/projects/" + recordedProject + "/work-items/" + recordedWork + "/attachments/"
	item := vendors.ItemRef{Project: vendors.ProjectRef{Account: ocral.Account, ID: recordedProject}, ID: recordedWork}
	file := source.Upload{Name: `snap "1".png`, MimeType: "image/png", Data: []byte("png")}
	setup := func() (*adaptertest.Answers, tracker) {
		answers, p := fixtures(t, map[string]string{})
		answers.On("POST", base, adaptertest.Answer{Body: recorded(t, "attachment-presign")})
		answers.On("PATCH", base+recordedAsset+"/", adaptertest.Answer{Body: recorded(t, "attachment-confirm")})
		return answers, p
	}
	answers, p := setup()
	answers.On("POST", storage, adaptertest.Answer{Status: 204})
	id, err := p.Attach(ctx, item, file)
	check(t, err)
	sent := answers.Requests()
	calls := pick(sent, func(r *http.Request) string { return r.Method + " " + r.URL.String() })
	if want := []string{"POST " + base, "POST " + storage, "PATCH " + base + recordedAsset + "/"}; id != recordedAsset || !slices.Equal(calls, want) {
		t.Fatal(id, calls)
	}
	if sent[1].Header.Get("X-Api-Key") != "" {
		t.Error("the key went to storage")
	}
	equal(t, "form", form(t, sent[1]), `["Content-Type=image/png",`+
		`"key=ee00d43c-cdc2-418d-95d6-3784689ec393/a4e427f4b74242928019658f2265c45d-snap-1.png","policy=REDACTED",`+
		`"x-amz-algorithm=AWS4-HMAC-SHA256","x-amz-credential=REDACTED","x-amz-date=20261018T221408Z","x-amz-signature=REDACTED",`+
		`"file snap \"1\".png image/png=png"]`)
	presign, err := io.ReadAll(sent[0].Body)
	check(t, err)
	if string(presign) != `{"name":"snap \"1\".png","size":3,"type":"image/png"}` {
		t.Errorf("presign %s", presign)
	}

	for _, c := range []struct {
		name, want string
		answer     []adaptertest.Answer
	}{
		{"refused", `Storage gave HTTP 403 for snap "1".png`, []adaptertest.Answer{{Status: 403, Body: storage}}},
		{"no answer", `Storage gave no answer for snap "1".png`, nil},
	} {
		answers, p := setup()
		answers.On("POST", storage, c.answer...)
		if _, err := p.Attach(ctx, item, file); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v", c.name, err)
		}
		if n := len(answers.Requests()); n != 2 {
			t.Errorf("%s: %d calls", c.name, n)
		}
	}
}

func TestWebhookSecret(t *testing.T) {
	s, _, p := start(t)
	address, err := url.Parse("https://relay.dev/plane/acme")
	check(t, err)
	made, err := p.RegisterWebhook(ctx, address.String())
	check(t, err)
	list, err := p.Webhooks(ctx)
	check(t, err)
	equal(t, "made and listed", []any{made, list}, `[{"ID":"h1","URL":"https://relay.dev/plane/acme","Secret":"s3cret","Active":true},`+
		`[{"ID":"h1","URL":"https://relay.dev/plane/acme","Secret":"","Active":true}]]`)
	check(t, p.UnregisterWebhook(ctx, made.ID))
	check(t, p.UnregisterWebhook(ctx, made.ID)) // gone counts as done
	s.lost = "webhooks"
	if _, err := p.RegisterWebhook(ctx, address.String()); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Error("error:", err)
	}

	answers := adaptertest.NewAnswers()
	answers.On("POST", "https://api.plane.so/api/v2/workspaces/acme/webhooks/?fields=all", adaptertest.Answer{Body: `{"id":"h2"}`})
	cloud := build(t, vendors.Account{ID: account, Token: token}, env(answers, newClock()))
	if _, err := cloud.RegisterWebhook(context.Background(), address.String()); !errors.Is(err, vendors.ErrDecoding) {
		t.Error("no secret:", err)
	}
}

// sent gives the HTML that Create sends for a body.
func sent(t *testing.T, markdown string) string {
	t.Helper()
	answers := adaptertest.NewAnswers()
	address := "https://api.plane.so/api/v1/workspaces/acme/projects/P1/issues/"
	answers.On("POST", address, adaptertest.Answer{Body: `{"id":"a","sequence_id":1}`})
	p := build(t, vendors.Account{ID: account, Token: token}, env(answers, newClock()))
	_, err := p.Create(ctx, project, source.ItemDraft{Title: "T", BodyMarkdown: markdown})
	check(t, err)
	var body struct {
		HTML string `json:"description_html"`
	}
	check(t, json.NewDecoder(answers.Requests()[0].Body).Decode(&body))
	return body.HTML
}

const asset = "0b9f7c1e-1d2a-4c3b-8e4f-5a6b7c8d9e0f"

// The wanted values are the output of PlaneMarkup.swift.
func TestHTML(t *testing.T) {
	for _, c := range []struct{ markdown, want string }{
		{"**b**", "<p><strong>b</strong></p>"},
		{"a <b> & c", "<p>a &lt;b&gt; &amp; c</p>"},
		{"## Context\r\n\r\n- [x] one\n- [ ] two\n\n```\nlet a = 1 < 2\n```", `<h2>Context</h2><ul data-type="taskList">` +
			`<li data-type="taskItem" data-checked="true"><p>one</p></li><li data-type="taskItem" data-checked="false"><p>two</p></li></ul>` +
			`<pre><code>let a = 1 &lt; 2</code></pre>`},
		{"```go\n**x**\n", "<pre><code class=\"language-go\">**x**\n</code></pre>"},
		{"| Plane | Repo |\n| --- | :-: |\n| TREBI-286 | a\\|b |\n| one |", "<table><tbody><tr><th><p>Plane</p></th><th><p>Repo</p></th></tr>" +
			"<tr><td><p>TREBI-286</p></td><td><p>a|b</p></td></tr><tr><td><p>one</p></td><td><p></p></td></tr></tbody></table>"},
		{"1. a\n   - b\n     c\n2) d", "<ol><li><p>a</p><ul><li><p>b<br>c</p></li></ul></li><li><p>d</p></li></ol>"},
		{"- [ ] a\n- b", "<ul><li><p>a</p></li><li><p>b</p></li></ul>"},
		// Code in a list item, at its marker and below its text.
		{"1. ```go\n   a\n\n     b\n   ```\n2. c\n   ```\n   d\n   ```\n   e", "<ol><li><p></p><pre><code class=\"language-go\">a\n\n  b</code></pre></li>" +
			"<li><p>c</p><pre><code>d</code></pre><p>e</p></li></ol>"},
		{"> one\n> > two\n---\nx\ny", "<blockquote><p>one</p><blockquote><p>two</p></blockquote></blockquote><hr><p>x<br>y</p>"},
		{"![a](" + asset + ")", `<p><image-component src="` + asset + `"></image-component></p>`},
		{"![x](https://e.com/a.png) [y](https://e.com)", `<p><img src="https://e.com/a.png" alt="x"> <a href="https://e.com">y</a></p>`},
		{"`*a*` and `x", "<p><code>*a*</code> and `x</p>"},
		{"```` ```a ```` ``b`c`` ```d` e``", "<p><code>```a</code> <code>b`c</code> ```d` e``</p>"}, // a run closes its own length
		{"- ``` `` ```\n  ``` e`` ```\n\n``` f`` ```", "<ul><li><p><code>``</code><br><code>e``</code></p></li></ul><p><code>f``</code></p>"},
		{"` a ` `` b `` ` `` ` ``", "<p><code> a </code> <code>b</code> <code>``</code> ``</p>"},
		{"**a**b", "<p><strong>a</strong>b</p>"},
		{"__a__", "<p><strong>a</strong></p>"},
		{"a_b_c", "<p>a_b_c</p>"},
		{"*a* _b c_", "<p><em>a</em> <em>b c</em></p>"},
		{"** a**", "<p><em>* a*</em></p>"}, // no bold; the italic rule takes it, as in Swift
		{"**a\u00a0**", "<p><em>*a\u00a0*</em></p>"},
		{"~~a~~", "<p><s>a</s></p>"},
		{"~~a b~~", "<p><s>a b</s></p>"},
		{"~~ a~~", "<p>~~ a~~</p>"},
		{"~~ a ~~", "<p>~~ a ~~</p>"},
		{"***x***\u2028_y\u2028z_", "<p><strong><em>x</strong></em>\u2028_y\u2028z_</p>"},
		{"[a](https://x.dev/_b) c_", `<p><a href="https://x.dev/<em>b">a</a> c</em></p>`}, // a known defect
	} {
		if got := sent(t, c.markdown); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.markdown, got, c.want)
		}
	}
}

// An item body with an OverSire block goes to HTML and back with no change (OVERSIRE-612).
func TestBlockRoundTrip(t *testing.T) {
	body := "Text before.\n\n```` ```a ```` ``b`c`` ` d `\n\n- ``` `` ``` e\n\nOverSire block ▾ (OverSire updates this part)\n\n- Status: working\n- PR: #12\n\nOverSire block ▴"
	s, _, p := start(t)
	s.set(p1+"issues/", item("i1", 1, "s1", 1, "description_html", sent(t, body)))
	got, err := p.Item(ctx, ref("i1"))
	check(t, err)
	if got.Body != body {
		t.Errorf("got %q", got.Body)
	}
}
