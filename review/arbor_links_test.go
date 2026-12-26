package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/wire"
)

// TestLinksCases runs the shared cases of contract/fixtures/arbor-links. The Swift builder in the app uses the same files.
func TestLinksCases(t *testing.T) {
	dir := filepath.Join("..", "contract", "fixtures", "arbor-links")
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no arbor-links cases: %v", err)
	}
	for _, p := range paths {
		name := filepath.Base(p)
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var c struct {
				Base    string             `json:"base"`
				Summary wire.ReviewSummary `json:"summary"`
				File    *wire.ReviewFile   `json:"file"`
				Line    int                `json:"line"`
				Side    string             `json:"side"`
				Part    string             `json:"part"`
				Want    struct {
					Changes []ArborLink `json:"changes"`
					File    *string     `json:"file"`
					Landed  []string    `json:"landed"`
				} `json:"want"`
			}
			if err := json.Unmarshal(data, &c); err != nil {
				t.Fatal(err)
			}
			if c.Want.Changes != nil {
				got := arborChanges(c.Base, c.Summary, c.Part)
				if len(got) != len(c.Want.Changes) {
					t.Fatalf("changes = %+v, want %+v", got, c.Want.Changes)
				}
				for i := range got {
					if got[i] != c.Want.Changes[i] {
						t.Errorf("changes[%d] = %+v, want %+v", i, got[i], c.Want.Changes[i])
					}
				}
			}
			if c.Want.File != nil {
				if c.File == nil {
					t.Fatal("want.file has no file case")
				}
				got, ok := arborFile(c.Base, c.Summary, *c.File, c.Line, c.Side == "old")
				if !ok {
					t.Fatalf("arborFile = no link, want %s", *c.Want.File)
				}
				if got != *c.Want.File {
					t.Errorf("file = %s, want %s", got, *c.Want.File)
				}
			}
			if c.Want.Landed != nil {
				if len(c.Want.Landed) != len(c.Summary.Landed) {
					t.Fatalf("want.landed has %d entries, summary.landed has %d", len(c.Want.Landed), len(c.Summary.Landed))
				}
				for i, l := range c.Summary.Landed {
					got, ok := arborLanded(c.Base, l)
					if c.Want.Landed[i] == "" {
						if ok {
							t.Errorf("landed[%d] = %s, want none", i, got)
						}
						continue
					}
					if !ok {
						t.Errorf("landed[%d] = none, want %s", i, c.Want.Landed[i])
					} else if got != c.Want.Landed[i] {
						t.Errorf("landed[%d] = %s, want %s", i, got, c.Want.Landed[i])
					}
				}
			}
		})
	}
}
