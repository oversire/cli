package app_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
)

// The cases of testClipKeepsSmallValuesAndCutsLargeOnes in the app.
func TestClipData(t *testing.T) {
	list := make([]string, 500)
	for n := range list {
		list[n] = fmt.Sprintf("entry %d", n)
	}
	for _, tc := range []struct {
		name  string
		data  any
		limit int
		cut   string // the start of the field cut; empty: no cut
		key   string // the field key that stays
	}{
		{name: "small", data: map[string]any{"a": 1}, limit: 100},
		{name: "a long list", data: list, limit: 1000, cut: "items: showing "},
		{name: "a long text", data: map[string]any{"body": strings.Repeat("é", 2000), "key": "SLING-1"}, limit: 500,
			cut: "body: text cut", key: "SLING-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(app.ClipData(tc.data, tc.limit))
			if err != nil || len(got) > tc.limit {
				t.Fatalf("%d bytes, %v", len(got), err)
			}
			var out struct{ Cut, Key string }
			if err := json.Unmarshal(got, &out); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(out.Cut, tc.cut) || (tc.cut == "") != (out.Cut == "") || out.Key != tc.key {
				t.Errorf("got %s", got)
			}
		})
	}
}
