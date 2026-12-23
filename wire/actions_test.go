package wire

import (
	"encoding/json"
	"testing"
)

// sameRef decodes a ref of a subject strictly and checks that the subject of the decoded ref has the same JSON.
func sameRef[T any](t *testing.T, name string, s SubjectRef, subject func(T) SubjectRef) {
	t.Helper()
	var ref T
	if err := Decode(s.Ref, &ref); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	sameJSON(t, name, s.Ref, subject(ref).Ref)
	if got := subject(ref).Kind; got != s.Kind {
		t.Errorf("%s: kind %q", name, got)
	}
}

func TestActionFixtures(t *testing.T) {
	roundTrip[ItemPatch](t, "item-patch")
	roundTrip[ItemRelation](t, "item-relation")
	roundTrip[RelationPatch](t, "relation-patch")
	roundTrip[ChangeAction](t, "change-action")
	roundTrip[RunAction](t, "run-action")
	roundTrip[PersonDetail](t, "person-detail")

	var job struct {
		Kind string `json:"kind"`
		Ref  JobRef `json:"ref"`
	}
	data := fixtures(t, "subject-ref")["job.json"]
	if err := Decode(data, &job); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(job)
	sameJSON(t, "subject-ref/job.json", data, out)

	// subject-ref has no item, change or run. The events have them.
	seen := map[string]bool{}
	for name, data := range fixtures(t, "provider-event") {
		var e ProviderEvent
		if err := Decode(data, &e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		switch e.Subject.Kind {
		case "item":
			sameRef(t, name, e.Subject, ItemSubject)
		case "change":
			sameRef(t, name, e.Subject, ChangeSubject)
		case "run":
			sameRef(t, name, e.Subject, RunSubject)
		}
		seen[e.Subject.Kind] = true
	}
	if !seen["item"] || !seen["change"] || !seen["run"] {
		t.Errorf("subjects of the events: %v", seen)
	}

	// The lists and the body that the schema needs.
	for name, c := range map[string]struct {
		v    any
		want string
	}{
		"empty relation patch": {RelationPatch{}, `{"add":[],"remove":[]}`},
		"empty comment":        {ChangeAction{Type: ChangeComment}, `{"type":"comment","body":""}`},
		"empty change request": {ChangeAction{Type: ChangeRequestChanges}, `{"type":"request-changes","body":""}`},
		"approve with no body": {ChangeAction{Type: ChangeApprove}, `{"type":"approve"}`},
	} {
		got, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, name, []byte(c.want), got)
	}
}

func TestItemPatchClears(t *testing.T) {
	empty := ""
	for name, c := range map[string]struct {
		patch ItemPatch
		want  string
	}{
		"nil list is absent": {ItemPatch{}, `{}`},
		"empty list is []":   {ItemPatch{Assignees: []string{}, Labels: []string{}}, `{"assignees":[],"labels":[]}`},
		"empty string stays": {ItemPatch{Parent: &empty, DueDate: &empty}, `{"parent":"","dueDate":""}`},
	} {
		got, err := json.Marshal(c.patch)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, name, []byte(c.want), got)
	}
}
