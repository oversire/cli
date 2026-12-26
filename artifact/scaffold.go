package artifact

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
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

// starterEntry gives the entry file of a starter kind: the page, the canvas and the doc. A
// design system has no entry that a reader opens.
func starterEntry(kind string) string {
	switch kind {
	case "page":
		return "index.html"
	case "canvas":
		return "canvas.json"
	case "doc":
		return "doc.md"
	}
	return ""
}

// StarterSum gives "<entry>:<sha256>" of the entry file of the starter in dir, or "" for a kind
// with no starter entry. Errors: the read error of the file.
func StarterSum(dir, kind string) (string, error) {
	entry := starterEntry(kind)
	if entry == "" {
		return "", nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, entry))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return entry + ":" + hex.EncodeToString(sum[:]), nil
}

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
		body, err := withTitle(f.Name(), src, title)
		if err != nil {
			return err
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

// withTitle gives the starter file name with the title in place of [TITLE], in the form that the file needs.
func withTitle(name string, src []byte, title string) ([]byte, error) {
	switch name {
	case "canvas.json":
		encoded, err := json.Marshal(title)
		if err != nil {
			return nil, err
		}
		return []byte(strings.ReplaceAll(string(src), `"[TITLE]"`, string(encoded))), nil
	case "index.html", "doc.md":
		return []byte(strings.ReplaceAll(string(src), "[TITLE]", html.EscapeString(title))), nil
	case "README.md":
		return []byte(strings.ReplaceAll(string(src), "[TITLE]", title)), nil
	}
	return src, nil
}
