package artifact

import (
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed house/house.css
var houseCSS []byte

//go:embed all:scaffold
var scaffoldFS embed.FS

// ScaffoldKinds are the kinds that have starter files: page, canvas, doc and design-system. A page and a canvas also
// get house.css.
func ScaffoldKinds() []string { return slices.Clone(scaffoldKinds) }

// scaffoldKinds are the kinds that have starter files.
//
//nolint:gochecknoglobals // static table, never mutated
var scaffoldKinds = []string{"page", "canvas", "doc", "design-system"}

// Scaffold writes the starter files of kind into dir: a page, a canvas or a doc. The page and the canvas also get
// house.css at the root of the draft. The title goes in place of [TITLE]: JSON-encoded in canvas.json, HTML-escaped
// in index.html and doc.md, so a quote or a < keeps each file valid. Errors: an unknown kind; a folder that is not empty.
func Scaffold(kind, dir, title string) error {
	if !slices.Contains(scaffoldKinds, kind) {
		return fmt.Errorf("unknown artifact kind %q: use %s", kind, strings.Join(scaffoldKinds, ", "))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("the folder %s is not empty", dir)
	}
	files, err := scaffoldFS.ReadDir("scaffold/" + kind)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.IsDir() {
			continue
		}
		src, err := scaffoldFS.ReadFile("scaffold/" + kind + "/" + f.Name())
		if err != nil {
			return err
		}
		body := src
		switch f.Name() {
		case "canvas.json":
			encoded, err := json.Marshal(title)
			if err != nil {
				return err
			}
			body = []byte(strings.ReplaceAll(string(src), `"[TITLE]"`, string(encoded)))
		case "index.html", "doc.md":
			body = []byte(strings.ReplaceAll(string(src), "[TITLE]", html.EscapeString(title)))
		case "README.md":
			body = []byte(strings.ReplaceAll(string(src), "[TITLE]", title))
		}
		if err := os.WriteFile(filepath.Join(dir, f.Name()), body, 0o600); err != nil {
			return err
		}
	}
	if kind == "page" || kind == "canvas" {
		return os.WriteFile(filepath.Join(dir, "house.css"), houseCSS, 0o600)
	}
	return nil
}
