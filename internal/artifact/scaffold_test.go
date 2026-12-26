package artifact_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
)

// scaffoldDir makes the starter of a kind in a new folder.
func scaffoldDir(t *testing.T, kind, title string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "draft")
	if err := artifact.Scaffold(kind, dir, title); err != nil {
		t.Fatal(err)
	}
	return dir
}

func scaffoldFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// colorTokens are the 27 color --t-* tokens of elements/src/theme/defaults.css. The Go module of the library embeds
// only the packs, so the list lives here.
//
//nolint:gochecknoglobals // static table, never mutated
var colorTokens = []string{
	"--t-background", "--t-foreground", "--t-panel", "--t-muted", "--t-muted-foreground", "--t-text-faint",
	"--t-accent", "--t-accent-soft", "--t-primary", "--t-primary-foreground", "--t-border", "--t-border-strong",
	"--t-border-soft", "--t-run", "--t-ok", "--t-wait", "--t-fail", "--t-idle", "--t-overlay-shadow",
	"--t-chart-1", "--t-chart-2", "--t-chart-3", "--t-chart-4", "--t-chart-5", "--t-chart-6", "--t-chart-7", "--t-chart-8",
}

// cssBlock is one rule of a style sheet: its selector and its declarations.
type cssBlock struct {
	selector string
	decls    []string
}

// cssBlocks reads the top-level rules and the rules of one @media block. It strips the comments first.
func cssBlocks(src string) []cssBlock {
	var out []cssBlock
	var text strings.Builder
	var cur *cssBlock
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "/*"); i >= 0 && strings.HasSuffix(strings.TrimSpace(line), "*/") {
			line = line[:i]
		}
		for _, c := range line + "\n" {
			switch c {
			case '{':
				sel := strings.Join(strings.Fields(text.String()), " ")
				text.Reset()
				if strings.HasPrefix(sel, "@media") {
					cur = nil
					continue
				}
				out = append(out, cssBlock{selector: sel})
				cur = &out[len(out)-1]
			case '}':
				text.Reset()
				cur = nil
			case ';':
				if cur != nil {
					cur.decls = append(cur.decls, strings.Join(strings.Fields(text.String()), " "))
				}
				text.Reset()
			default:
				text.WriteRune(c)
			}
		}
	}
	return out
}

func TestHouseCSSBlocksMatch(t *testing.T) {
	blocks := cssBlocks(string(artifact.HouseCSS()))
	byName := map[string]cssBlock{}
	for _, b := range blocks {
		byName[b.selector] = b
	}
	dark, ok := byName[`:root, :root[data-theme="dark"]`]
	if !ok {
		t.Fatalf("house.css has no dark block with the selector of defaults.css: %v", keys(byName))
	}
	light, ok := byName[`:root[data-theme="light"]`]
	if !ok {
		t.Fatal(`house.css has no light block for :root[data-theme="light"]`)
	}
	system, ok := byName[`:root:not([data-theme="dark"])`]
	if !ok {
		t.Fatal(`house.css has no light block for prefers-color-scheme: light`)
	}
	if !slices.Equal(light.decls, system.decls) {
		t.Fatalf("the two light blocks differ:\n%v\n%v", light.decls, system.decls)
	}
	names := func(b cssBlock) []string {
		var out []string
		for _, d := range b.decls {
			if n, _, ok := strings.Cut(d, ":"); ok && strings.HasPrefix(n, "--") {
				out = append(out, n)
			}
		}
		return out
	}
	if !slices.Equal(names(dark), names(light)) {
		t.Fatalf("the dark block and the light block set different tokens:\n%v\n%v", names(dark), names(light))
	}
	set := names(dark)
	for _, n := range colorTokens {
		if !slices.Contains(set, n) {
			t.Errorf("the dark block does not set %s", n)
		}
	}
	if len(colorTokens) != 27 {
		t.Fatalf("the list has %d color tokens, not 27", len(colorTokens))
	}
	if len(set) != len(colorTokens)+9 {
		t.Fatalf("the blocks set %d tokens; the house has 9 colors and the library 27: %v", len(set), set)
	}
	if len(system.decls) == 0 || len(dark.decls) == 0 {
		t.Fatal("a theme block is empty")
	}
}

func keys(m map[string]cssBlock) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestScaffoldPagePassesCheck(t *testing.T) {
	dir := scaffoldDir(t, "page", "Pricing")
	if got := scaffoldFiles(t, dir); !slices.Equal(got, []string{"house.css", "index.html"}) {
		t.Fatalf("files %v", got)
	}
	rep, err := artifacts.Check(context.Background(), os.DirFS(dir), artifacts.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tier != artifacts.TierA || rep.Kind != artifacts.KindHTML || rep.Entry != "index.html" {
		t.Fatalf("report %+v", rep)
	}
}

func TestScaffoldPageHasDataOID(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(scaffoldDir(t, "page", "Pricing"), "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<h1 data-oid="headline">`, `<p data-oid="intro">`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("index.html has no %q", want)
		}
	}
}

func TestScaffoldDocPassesCheck(t *testing.T) {
	dir := scaffoldDir(t, "doc", "Notes")
	if got := scaffoldFiles(t, dir); !slices.Equal(got, []string{"doc.md", "trebi.json"}) {
		t.Fatalf("files %v", got)
	}
	rep, err := artifacts.Check(context.Background(), os.DirFS(dir), artifacts.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Kind != artifacts.KindDoc || rep.Tier != artifacts.TierB {
		t.Fatalf("report %+v", rep)
	}
}

func TestScaffoldCanvasPassesCheck(t *testing.T) {
	dir := scaffoldDir(t, "canvas", "Checkout")
	if got := scaffoldFiles(t, dir); !slices.Equal(got, []string{"canvas.json", "house.css", "trebi.json"}) {
		t.Fatalf("files %v", got)
	}
	rep, err := artifacts.Check(context.Background(), os.DirFS(dir), artifacts.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Kind != artifacts.KindCanvas || rep.Tier != artifacts.TierB {
		t.Fatalf("report %+v", rep)
	}
}

func TestScaffoldTitleEscapes(t *testing.T) {
	const title = `Say "hi" <now>`
	canvas := scaffoldDir(t, "canvas", title)
	var c struct {
		Title string `json:"title"`
	}
	b, err := os.ReadFile(filepath.Join(canvas, "canvas.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c); err != nil || c.Title != title {
		t.Fatalf("canvas.json gives %q, %v (%s)", c.Title, err, b)
	}
	page := scaffoldDir(t, "page", title)
	b, err = os.ReadFile(filepath.Join(page, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "<title>Say &#34;hi&#34; &lt;now&gt;</title>") {
		t.Fatalf("index.html does not escape the title: %s", b)
	}
	doc := scaffoldDir(t, "doc", title)
	b, err = os.ReadFile(filepath.Join(doc, "doc.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "# Say &#34;hi&#34; &lt;now&gt;") {
		t.Fatalf("doc.md does not escape the title: %s", b)
	}
}

func TestScaffoldRefusesNonEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := artifact.Scaffold("page", dir, "Pricing")
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a folder with a file gave %v", err)
	}
	if err := artifact.Scaffold("poster", t.TempDir(), "Pricing"); err == nil || !strings.Contains(err.Error(), "unknown artifact kind") {
		t.Fatalf("an unknown kind gave %v", err)
	}
}
