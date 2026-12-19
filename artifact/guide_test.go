package artifact

import (
	"errors"
	"strings"
	"testing"
)

func TestGuideTopics(t *testing.T) {
	for _, topic := range Topics() {
		text, err := Guide(topic)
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
	all, err := Guide("all")
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, topic := range Topics() {
		text, _ := Guide(topic)
		i := strings.Index(all[at:], text)
		if i < 0 {
			t.Fatalf("all does not hold %s after the topic before it", topic)
		}
		at += i + len(text)
	}
	if _, err := Guide("nope"); !errors.Is(err, errUnknownTopic) || !strings.Contains(err.Error(), "design, canvas, page, doc") {
		t.Fatalf("an unknown topic gave %v", err)
	}
}

// TestGuideNamesCanvasForUIPreview: each guide sends a UI preview to a canvas, with one board for each screen.
func TestGuideNamesCanvasForUIPreview(t *testing.T) {
	for topic, wants := range map[string][]string{
		"design": {"A UI preview is a canvas", "A window is 1280 by 800 px"},
		"canvas": {"is_interactive", "Make one board for each screen"},
		"page":   {"Do not use a page for a UI preview"},
	} {
		text, err := Guide(topic)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s has no %q", topic, want)
			}
		}
	}
}

// borrowed names the words of another house that our guide must not use.
//
//nolint:gochecknoglobals // static table, never mutated
var borrowed = []string{"anthropic", "claude design", "ivory", "slate", "clay"}

func TestGuideHasNoBorrowedNames(t *testing.T) {
	files := map[string]string{"house.css": string(houseCSS)}
	for _, topic := range Topics() {
		text, err := Guide(topic)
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
