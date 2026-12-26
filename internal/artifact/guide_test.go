package artifact_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/artifact"
)

func TestGuideTopics(t *testing.T) {
	for _, topic := range artifact.Topics() {
		text, err := artifact.Guide(topic)
		if err != nil {
			t.Fatalf("%s: %v", topic, err)
		}
		if strings.TrimSpace(text) == "" {
			t.Fatalf("%s: the guide is empty", topic)
		}
		if !strings.HasPrefix(text, "# ") {
			t.Fatalf("%s: the guide has no title: %q", topic, text[:min(len(text), 40)])
		}
	}
	all, err := artifact.Guide("all")
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, topic := range artifact.Topics() {
		text, _ := artifact.Guide(topic)
		i := strings.Index(all[at:], text)
		if i < 0 {
			t.Fatalf("all does not hold %s after the topic before it", topic)
		}
		at += i + len(text)
	}
	if _, err := artifact.Guide("nope"); !errors.Is(err, artifact.ErrUnknownTopic) || !strings.Contains(err.Error(), "design, canvas, page, doc") {
		t.Fatalf("an unknown topic gave %v", err)
	}
}

// guideHas reports each want that the guide of a topic does not hold.
func guideHas(t *testing.T, topic string, wants ...string) {
	t.Helper()
	text, err := artifact.Guide(topic)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s has no %q", topic, want)
		}
	}
}

// TestGuideNamesCanvasForUIPreview: each guide sends a UI preview to a canvas, with one board for each screen.
func TestGuideNamesCanvasForUIPreview(t *testing.T) {
	guideHas(t, "design", "A UI preview is a canvas", "A window is 1280 by 800 px")
	guideHas(t, "canvas", "is_interactive", "Make one board for each screen")
	guideHas(t, "page", "Do not use a page for a UI preview")
}

// TestGuideNamesDataOID: the canvas and page guides tell the author to set data-oid. The canvas guide shows a board with it.
func TestGuideNamesDataOID(t *testing.T) {
	guideHas(t, "canvas", "`data-oid`", `<h1 data-oid="`, `<input data-oid="`, `<button data-oid="`)
	guideHas(t, "page", "`data-oid`")
}

// borrowed names the words of another house that our guide must not use.
//
//nolint:gochecknoglobals // static table, never mutated
var borrowed = []string{"anthropic", "claude design", "ivory", "slate", "clay"}

func TestGuideHasNoBorrowedNames(t *testing.T) {
	files := map[string]string{"house.css": string(artifact.HouseCSS())}
	for _, topic := range artifact.Topics() {
		text, err := artifact.Guide(topic)
		if err != nil {
			t.Fatal(err)
		}
		files[topic+".md"] = text
	}
	for name, text := range files {
		low := strings.ToLower(text)
		for _, w := range borrowed {
			if strings.Contains(low, w) {
				t.Errorf("%s holds the borrowed name %q", name, w)
			}
		}
	}
}
