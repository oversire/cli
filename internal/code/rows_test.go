package code_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

var rowContext = vendors.RowContext{Machine: "mba", Now: time.Date(2026, 10, 29, 16, 0, 0, 0, time.UTC)}

// checked gives the ids of the rows, after the check of each row against event-kinds.json.
func checked(t *testing.T, ds []event.Draft) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range ds {
		ids = append(ids, d.ID)
		var got map[string]any
		if err := json.Unmarshal(d.Payload, &got); err != nil {
			t.Fatalf("%s: payload %s", d.ID, d.Payload)
		}
		known := false
		for _, k := range cat.Kinds {
			if k.Kind != d.Kind {
				continue
			}
			known = slices.Contains(k.ActorTypes, d.ActorType)
			for name := range got {
				if _, ok := k.Payload.Properties[name]; !ok {
					t.Errorf("%s: payload field %s", d.ID, name)
				}
			}
			for _, name := range k.Payload.Required {
				if _, ok := got[name]; !ok {
					t.Errorf("%s: payload needs %s", d.ID, name)
				}
			}
		}
		if !known {
			t.Errorf("%s: the catalog has no %s of %s", d.ID, d.Kind, d.ActorType)
		}
	}
	return ids
}

func pr(n int, sha, state, merge string) code.ChangeRequest {
	return code.ChangeRequest{Number: n, Title: "OVERSIRE-374 fix", State: state, Author: code.ChangeAuthor{Login: "fritz"},
		HeadRefName: "oversire-374", BaseRefName: "main", URL: "https://github.com/oversire/cli/pull/" + strconv.Itoa(n),
		CreatedAt: "2026-10-29T15:00:00Z", UpdatedAt: "2026-10-29T15:30:00Z", HeadSHA: sha, MergeSHA: merge}
}

func TestChangeRows(t *testing.T) {
	list := func(c ...code.ChangeRequest) []code.ChangeRequest { return c }
	for _, c := range []struct {
		name            string
		old, new, ended []code.ChangeRequest
		want            []string
	}{
		{"opened", nil, list(pr(9, "aaa", "OPEN", "")), nil, []string{"gh-pr:oversire/cli#9:opened"}},
		{"no change", list(pr(9, "aaa", "OPEN", "")), list(pr(9, "aaa", "OPEN", "")), nil, nil},
		{"new head", list(pr(9, "aaa", "OPEN", "")), list(pr(9, "bbb", "OPEN", "")), nil, []string{"gh-pr:oversire/cli#9:updated:bbb"}},
		{"merged", list(pr(9, "bbb", "OPEN", "")), nil, list(pr(9, "bbb", "MERGED", "ccc1234567")), []string{"gh-pr:oversire/cli#9:merged"}},
		{"closed", nil, nil, list(pr(9, "bbb", "CLOSED", "")), []string{"gh-pr:oversire/cli#9:closed"}},
		{"still open", nil, nil, list(pr(9, "bbb", "OPEN", "")), nil},
	} {
		rows := code.ChangeRows(rowContext, "github", "oversire/cli", c.old, c.new, c.ended, func(code.ChangeRequest) string { return "OVERSIRE-374" })
		if got := checked(t, rows); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if c.name == "merged" {
			var p map[string]any
			if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p["mergeSha"] != "ccc1234567" {
				t.Error(string(rows[0].Payload))
			}
		}
	}
}
