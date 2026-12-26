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

// Collection worktree-bindings. The id is the item key. The fixed worktree folder of one item: the app writes it
// when it makes the item.
//
// Go-only: the home writes it.
//
//contract:store
type WorktreeBinding struct {
	// The item key in upper case, the same as the id.
	Key string `json:"key" contract:"minLength=1 maxLength=60 pattern=^[A-Z0-9][A-Z0-9_-]*$"`
	// The group member that holds the folder.
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	// The absolute workspace root on that machine.
	Root string `json:"root" contract:"minLength=1 maxLength=1024"`
	// The group folder, relative to root (.wt/oversire-402) or absolute. It has no .. part.
	Group string `json:"group" contract:"minLength=1 maxLength=1024"`
	// The planned branch. Empty: none.
	Branch string `json:"branch" contract:"maxLength=250"`
	// The key of the parent item.
	Parent string `json:"parent,omitempty" contract:"minLength=1 maxLength=60 pattern=^[A-Z0-9][A-Z0-9_-]*$"`
	// own: the item has its own group. parent: group is the group of the parent.
	Mode WorktreeMode `json:"mode"`
	// The path that wrote the binding.
	Source    string    `json:"source" contract:"enum=create|intake|session|auto|link"`
	UpdatedAt time.Time `json:"updatedAt"`
	// The name of the actor of the last write.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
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

// The answer of GET /v1/worktree-bindings?key=&parent=&dir= on the home daemon.
//
//contract:daemon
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
