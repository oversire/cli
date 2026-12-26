package work

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/oversire/cli/internal/vendors"
)

// The folder of an item. internal/code/binding makes the bindings.

// WorktreeMode tells if an item has its own group or works in the group of its parent.
type WorktreeMode string

const (
	WorktreeOwn    WorktreeMode = "own"
	WorktreeParent WorktreeMode = "parent"
)

// WorktreeBinding is the fixed worktree folder of one item (store.json WorktreeBinding). The home writes it.
type WorktreeBinding struct {
	Key       string       `json:"key"`
	Machine   string       `json:"machine"`
	Root      string       `json:"root"`
	Group     string       `json:"group"`
	Branch    string       `json:"branch"`
	Parent    string       `json:"parent,omitempty"`
	Mode      WorktreeMode `json:"mode"`
	Source    string       `json:"source"`
	UpdatedAt time.Time    `json:"updatedAt"`
	UpdatedBy string       `json:"updatedBy,omitempty"`
}

// Dir is the absolute folder of the group.
func (b WorktreeBinding) Dir() string {
	if filepath.IsAbs(b.Group) {
		return filepath.Clean(b.Group)
	}
	return filepath.Join(b.Root, b.Group)
}

// Valid is false for a binding with no key, machine or group, or with a .. part in the group.
func (b WorktreeBinding) Valid() bool {
	return b.Key != "" && b.Machine != "" && b.Group != "" && !slices.Contains(strings.Split(filepath.ToSlash(b.Group), "/"), "..")
}

// WorktreeBindingsPage is the answer of GET /v1/worktree-bindings.
type WorktreeBindingsPage struct {
	Bindings []WorktreeBinding `json:"bindings"`
}

// Request is what a caller asks for. An empty field takes the default.
type Request struct {
	Group       string // a folder or a template with {key}
	Machine     string
	Branch      string
	ShareParent bool
	Root        string // the workspace root, when there is one already
}

// Subject is the item that gets a folder. The key of Project is its identifier.
type Subject struct {
	Key, Title, Parent string
	Project            vendors.ProjectRef
}

// BranchName fills the branch template of a project. The default is "{key}/{slug}".
func BranchName(template, key, title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	slug := strings.Join(words[:min(len(words), 6)], "-")
	return strings.NewReplacer("{KEY}", key, "{key}", strings.ToLower(key), "{slug}", slug, "{title}", title).
		Replace(cmp.Or(template, "{key}/{slug}"))
}
