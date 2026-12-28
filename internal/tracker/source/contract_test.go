package source_test

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/tracker/source"
)

func TestItemPatchClears(t *testing.T) {
	empty := ""
	for name, c := range map[string]struct {
		patch source.ItemPatch
		want  string
	}{
		"nil list is absent": {source.ItemPatch{}, `{}`},
		"empty list is []":   {source.ItemPatch{Assignees: []string{}, Labels: []string{}}, `{"assignees":[],"labels":[]}`},
		"empty string stays": {source.ItemPatch{Parent: &empty, DueDate: &empty}, `{"parent":"","dueDate":""}`},
	} {
		got, err := json.Marshal(c.patch)
		if err != nil {
			t.Fatal(err)
		}
		contracttest.SameJSON(t, name, []byte(c.want), got)
	}
}

func TestActionFixtures(t *testing.T) {
	contracttest.RoundTrip[source.ItemPatch](t, "item-patch")
	contracttest.RoundTrip[source.ItemRelation](t, "item-relation")
	contracttest.RoundTrip[source.RelationPatch](t, "relation-patch")

	// The lists that the schema needs.
	got, err := json.Marshal(source.RelationPatch{})
	if err != nil {
		t.Fatal(err)
	}
	contracttest.SameJSON(t, "empty relation patch", []byte(`{"add":[],"remove":[]}`), got)
}
