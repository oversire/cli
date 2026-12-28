package views_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

// desk is a tracker that notes the intake writes. It takes comments on intake work items and updates, and it can fail.
type desk struct {
	*adaptertest.FakeTracker
	got             *[]string
	comment, triage error
}

func (d desk) Comment(_ context.Context, i sessionbook.ItemRef, markdown string) error {
	if d.comment == nil {
		*d.got = append(*d.got, "comment "+i.ID+" "+markdown)
	}
	return d.comment
}

func (d desk) Triage(ctx context.Context, p sessionbook.ProjectRef, i source.IntakeItem, a source.IntakeAction) error {
	if d.triage != nil {
		return d.triage
	}
	line := fmt.Sprintf("%s %s", a.Kind, i.ID)
	if a.DuplicateOf != "" {
		line += " of " + a.DuplicateOf
	}
	if a.Kind != "update" {
		*d.got = append(*d.got, line)
		return d.FakeTracker.Triage(ctx, p, i, a)
	}
	for _, l := range a.Patch.Labels {
		line += " +" + l
	}
	for _, f := range []*string{a.Patch.BodyMarkdown, a.Patch.Priority, a.Patch.Parent} {
		if f != nil {
			line += " " + *f
		}
	}
	for _, r := range a.Relations {
		line += fmt.Sprintf(" %s:%s", r.Kind, r.Item.ID)
	}
	*d.got = append(*d.got, line)
	return nil
}

// creating is a tracker whose new intake items wait for release.
type creating struct {
	*adaptertest.FakeTracker
	calls, release chan struct{}
}

func (c creating) CreateIntake(ctx context.Context, p sessionbook.ProjectRef, d source.ItemDraft) (sessionbook.ItemRef, source.IntakeItem, error) {
	c.calls <- struct{}{}
	<-c.release
	return c.FakeTracker.CreateIntake(ctx, p, d)
}

// pending gives the keys of the pending intake items that intake list shows.
func pending(t *testing.T, r *rig) []string {
	t.Helper()
	_, data := r.call("intake.list", `{}`)
	keys := []string{}
	for _, i := range data.(map[string]any)["items"].([]any) {
		keys = append(keys, i.(map[string]any)["key"].(string))
	}
	return keys
}

func TestIntakeWrites(t *testing.T) {
	const (
		no    = app.AppCallNotAllowed
		bad   = app.AppCallFailed
		user  = "fritz@example.com"
		agent = "claude s1"
		one   = `"project":"FAKE","id":"FAKE-5"`
	)
	var got []string
	noted := func(comment, triage error) func(*adaptertest.FakeTracker) vendorbook.Adapter {
		return func(f *adaptertest.FakeTracker) vendorbook.Adapter {
			got = nil
			return desk{f, &got, comment, triage}
		}
	}
	// reached checks what the tracker got, and the keys that are still pending.
	reached := func(left []string, want ...string) func(*testing.T, *rig) {
		return func(t *testing.T, r *rig) {
			if !slices.Equal(got, want) {
				t.Errorf("tracker: %q, want %q", got, want)
			}
			if keys := pending(t, r); !slices.Equal(keys, left) {
				t.Errorf("pending: %q, want %q", keys, left)
			}
		}
	}
	payload := func(t *testing.T, r *rig, want string) {
		t.Helper()
		if d := r.rows.got[len(r.rows.got)-1]; string(d.Payload) != want {
			t.Errorf("payload: %s, want %s", d.Payload, want)
		}
	}
	all, gone := []string{"FAKE-5"}, []string{}
	refuse := func(id, args, summary string) actionCall {
		return actionCall{id: id, args: args, status: no, summary: summary}
	}
	withRoot := func(r *rig) { ready(r, "/w") }
	startLabel := func(name string) func(*rig) {
		return func(r *rig) {
			_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, settings.Agents, func(v map[string]any) error {
				v["startLabel"] = name
				return nil
			})
			if err != nil {
				r.t.Fatal(err)
			}
		}
	}
	runWrites(t, []writeCase{
		{name: "accept with a comment makes a binding", wrap: noted(nil, nil), setup: withRoot,
			calls: []actionCall{{id: "intake.accept", args: `{` + one + `,"comment":" Go. "}`, agent: agent, summary: "Accept FAKE-5: Intake one."}},
			rows:  []string{"item.worktree.bound FAKE-5 " + agent + ": .wt/fake-5 on mbp", "intake.accepted FAKE-5 " + agent + ": Intake one"},
			log:   []string{"read"},
			check: func(t *testing.T, r *rig) {
				reached(gone, "comment w5 Go.", "accept in6")(t, r)
				payload(t, r, `{"commented":true,"intake":"in6","title":"Intake one"}`)
			}},
		// Two writes of one item get two event ids: the clock moves.
		{name: "accept and queue", wrap: noted(nil, nil), setup: func(r *rig) {
			startLabel("go")(r)
			r.onNow = func() { r.at = r.at.Add(time.Millisecond) }
		},
			calls: []actionCall{{id: "intake.accept", args: `{` + one + `,"queue":true,"comment":"Go."}`, summary: "Accept FAKE-5: Intake one."}},
			check: func(t *testing.T, r *rig) {
				all, _ := r.f.Labels(t.Context(), r.project().Ref)
				n := slices.IndexFunc(all, func(o source.StatusOption) bool { return o.Name == "go" })
				if n < 0 {
					t.Fatalf("no label go: %+v", all)
				}
				reached(gone, "comment w5 Go.", "update in6 +"+all[0].ID+" +"+all[n].ID, "accept in6")(t, r)
			}},
		{name: "queue with no start label", wrap: noted(nil, nil), setup: startLabel(""), rows: []string{}, log: []string{}, check: reached(all),
			calls: []actionCall{refuse("intake.accept", `{`+one+`,"queue":true}`, "No start label is set.")}},
		{name: "accept in a project with no root", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.accept", args: `{` + one + `}`, summary: "Accept FAKE-5: Intake one."}},
			rows:  []string{"intake.accepted FAKE-5 " + user + ": Intake one"}, check: reached(gone, "accept in6")},
		{name: "decline the snoozed item by its key, then the other", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.decline", args: `{"project":"fake","id":"fake-7"}`, summary: "Decline FAKE-7: Intake two."},
				{id: "intake.decline", args: `{` + one + `}`, summary: "Decline FAKE-5: Intake one."}},
			rows:  []string{"intake.declined FAKE-7 " + user + ": Intake two", "intake.declined FAKE-5 " + user + ": Intake one"},
			check: reached(gone, "decline in8", "decline in6")},
		{name: "snooze for days", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.snooze", args: `{"project":"FAKE","id":"w5","days":3}`, summary: "Snooze FAKE-5: Intake one."}},
			rows:  []string{"intake.snoozed FAKE-5 " + user + ": Intake one"},
			check: func(t *testing.T, r *rig) {
				reached(gone, "snooze in6")(t, r)
				day := r.at.In(time.Local).AddDate(0, 0, 3)
				at9 := time.Date(day.Year(), day.Month(), day.Day(), 9, 0, 0, 0, time.Local).UTC().Format(time.RFC3339)
				payload(t, r, `{"intake":"in6","title":"Intake one","until":"`+at9+`"}`)
			}},
		{name: "snooze until a time", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.snooze", args: `{` + one + `,"until":"2026-12-01T10:00:00Z"}`, summary: "Snooze FAKE-5: Intake one."}},
			check: func(t *testing.T, r *rig) {
				payload(t, r, `{"intake":"in6","title":"Intake one","until":"2026-12-01T10:00:00Z"}`)
			}},
		{name: "duplicate", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.merge", args: `{` + one + `,"of":"fake-2"}`, summary: "Mark as duplicate FAKE-5: Intake one."}},
			rows:  []string{"intake.duplicated FAKE-5 " + user + ": Intake one"}, check: reached(gone, "duplicate in6 of i2")},
		{name: "delete", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.delete", args: `{` + one + `}`, agent: agent, status: no, summary: "An agent cannot run intake.delete. Ask the user to run it."},
				{id: "intake.delete", args: `{` + one + `}`, summary: "Delete FAKE-5: Intake one."}},
			check: reached(gone, "delete in6")},
		{name: "edit keeps the item", wrap: noted(nil, nil),
			calls: []actionCall{{id: "intake.edit", args: `{` + one + `,"patch":{"labels":["BUG"]},"body":"New.","priority":"High",
				"parent":"FAKE-2","kind":"blocks","other":"FAKE-3"}`, summary: "Edit FAKE-5: Intake one."}},
			rows: []string{"intake.updated FAKE-5 " + user + ": Intake one"},
			check: func(t *testing.T, r *rig) {
				reached(all, "update in6 +l9 New. high i2 blocks:i3")(t, r)
				payload(t, r, `{"fields":["body","priority","labels","parent","relations"],"intake":"in6","title":"Intake one"}`)
			}},
		{name: "refusals", wrap: noted(nil, nil), calls: []actionCall{
			refuse("intake.accept", `{"project":"NOPE","id":"FAKE-5"}`, "OverSire has no loaded project NOPE."),
			refuse("intake.accept", `{"project":"FAKE","id":"FAKE-99"}`, "No intake item FAKE-99 in FAKE."),
			refuse("intake.snooze", `{`+one+`,"until":"soon"}`, "Give until as YYYY-MM-DD or an ISO 8601 time."),
			refuse("intake.merge", `{`+one+`,"of":""}`, "Give the key of the work item."),
			refuse("intake.merge", `{`+one+`,"of":"FAKE-5"}`, "An item cannot duplicate itself."),
			refuse("intake.merge", `{`+one+`,"of":"ZZ-1"}`, "OverSire has no loaded item ZZ-1."),
			refuse("intake.edit", `{`+one+`,"parent":"ZZ-1"}`, "OverSire has no loaded item ZZ-1."),
			refuse("intake.edit", `{`+one+`,"kind":"blocks"}`, "Give kind and other together."),
			refuse("intake.edit", `{`+one+`,"kind":"near","other":"FAKE-2"}`, "No relation kind near. Use: blockedBy, blocks, relatesTo, duplicate."),
			refuse("intake.edit", `{`+one+`,"patch":{"labels":["nope"]}}`, "No label nope. Use: bug."),
			refuse("intake.edit", `{`+one+`,"priority":"big"}`, "No priority big. Use: Urgent, High, Medium, Low, None."),
			refuse("intake.create", `{"project":"FAKE","title":"New","priority":"big"}`, "No priority big. Use: Urgent, High, Medium, Low, None."),
		}, rows: []string{}, log: []string{}, check: reached(all)},
		{name: "no intake", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { got = nil; return bare{f} }, calls: []actionCall{
			refuse("intake.accept", `{`+one+`}`, "Fake has no intake."),
			refuse("intake.create", `{"project":"FAKE","title":"New"}`, "Fake has no intake."),
		}, rows: []string{}, log: []string{}},
		{name: "a failed comment stops the triage", wrap: noted(errors.New("timeout"), nil),
			calls: []actionCall{{id: "intake.accept", args: `{` + one + `,"comment":"Go."}`, status: bad, summary: "Could not comment: timeout"}},
			rows:  []string{}, log: []string{}, check: reached(all)},
		{name: "a failed triage", wrap: noted(nil, errors.New("timeout")),
			calls: []actionCall{{id: "intake.decline", args: `{` + one + `}`, status: bad, summary: "Could not decline: timeout"}},
			rows:  []string{}, log: []string{}, check: reached(all)},
		{name: "a failed read is ok", wrap: noted(nil, nil), setup: func(r *rig) { r.onRead = func() error { return errors.New("down") } },
			calls: []actionCall{{id: "intake.decline", args: `{` + one + `}`, summary: "Decline FAKE-5: Intake one."}},
			check: reached(gone, "decline in6")},
		{name: "create by an agent", calls: []actionCall{{id: "intake.create", agent: agent, summary: "FAKE-10 is in the intake.",
			args: `{"project":"fake","title":"New","body":" Text.\n","priority":"High"}`}},
			rows: []string{}, log: []string{"mark w10 - " + agent, "read"},
			check: func(t *testing.T, r *rig) {
				list, _ := r.f.Intake(t.Context(), r.project().Ref)
				d, _ := r.f.IntakeDetail(t.Context(), r.project().Ref, list[len(list)-1])
				if n := list[len(list)-1]; n.Name != "New" || n.Priority != "high" || d.Body != "Text." {
					t.Errorf("made: %+v %q", n, d.Body)
				}
			}},
	})

	t.Run("a repeat of a create after the caller left", func(t *testing.T) {
		s := creating{calls: make(chan struct{}, 9), release: make(chan struct{})}
		r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { s.FakeTracker = f; return s })
		const args, ok = `{"project":"FAKE","title":"New"}`, "FAKE-10 is in the intake."
		ctx, leave := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := r.run(ctx, "intake.create", args, "")
			done <- err
		}()
		<-s.calls
		leave()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("the caller that left: %v", err)
		}
		close(s.release)
		if res, err := r.run(t.Context(), "intake.create", args, ""); err != nil || res.Summary != ok {
			t.Errorf("answer: %q %v, want %q", res.Summary, err, ok)
		}
		if more := len(s.calls); more != 0 {
			t.Errorf("creates after the first: %d", more)
		}
	})
}
