package binding

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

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
	Project            session.ProjectRef
}

// Options holds what a Binder reads and writes.
type Options struct {
	Index    *Index
	Records  fleet.Collection[WorktreeBinding]
	Settings *settings.Book
	Rows     func(context.Context, event.Actor, event.Draft) error
	Now      func() time.Time
	Item     func(key string) (Subject, bool) // a loaded item, for Adopt
}

// Binder makes the worktree bindings (OVERSIRE-584, 1264). The store must give its ops to the index.
type Binder struct{ o Options }

func NewBinder(o Options) *Binder { return &Binder{o} }

// Ensure gives the binding of the item. It makes the default one when there is none.
func (b *Binder) Ensure(ctx context.Context, w event.Actor, s Subject, source string) (WorktreeBinding, error) {
	if have, ok := b.o.Index.Get(s.Key); ok {
		return have, nil
	}
	return b.Bind(ctx, w, s, Request{}, source)
}

// Bind sets the folder of the item. The error is a text for the user.
func (b *Binder) Bind(ctx context.Context, w event.Actor, s Subject, r Request, source string) (WorktreeBinding, error) {
	var none WorktreeBinding
	next, err := b.folder(s, r)
	if err != nil {
		return none, err
	}
	next.Source, next.UpdatedBy = source, w.Name
	next.UpdatedAt = b.o.Now().UTC().Truncate(time.Second) // the app reads no fraction of a second
	if err := b.free(next); err != nil {
		return none, err
	}
	if err := b.o.Records.Put(next.Key, next); err != nil {
		return none, err
	}
	b.row(ctx, w, s, next)
	return next, nil
}

// folder gives the binding that the request asks for: its machine, its root and its group.
func (b *Binder) folder(s Subject, r Request) (WorktreeBinding, error) {
	var none WorktreeBinding
	set := b.o.Settings.Now()
	project := set.Project(s.Project.Key)
	next := WorktreeBinding{Key: strings.ToUpper(s.Key), Parent: strings.ToUpper(s.Parent),
		Machine: cmp.Or(r.Machine, set.Sessions.Sessions, b.o.Index.machine), Mode: WorktreeOwn}
	if next.Machine == "" {
		return none, fmt.Errorf("no machine runs the sessions. Set it in Settings › Machines.") //nolint:staticcheck // a person reads the text
	}
	if r.ShareParent && next.Parent != "" {
		parent, _ := b.o.Index.Get(next.Parent)
		next.Mode, next.Root, next.Branch = WorktreeParent, parent.Root, parent.Branch
		next.Group = cmp.Or(parent.Group, ".wt/"+strings.ToLower(next.Parent))
	} else {
		key := strings.ToLower(next.Key)
		template := cmp.Or(r.Group, ".wt/{key}")
		next.Group = strings.TrimSpace(strings.NewReplacer("{key}", key, "{KEY}", next.Key).Replace(template))
		if next.Group == "" || slices.Contains(strings.Split(next.Group, "/"), "..") {
			return none, fmt.Errorf("the path %s is empty or has a .. part.", template) //nolint:staticcheck // a person reads the text
		}
		next.Branch = cmp.Or(r.Branch, BranchName(project.BranchTemplate, next.Key, s.Title), key)
	}
	next.Root = cmp.Or(next.Root, r.Root, set.Projects.Orca.Roots[s.Project.StoreKey()], project.OrcaRoot)
	if next.Root == "" && !filepath.IsAbs(next.Group) {
		return none, fmt.Errorf("the project %s has no workspace root. Set it in Settings › Projects.", s.Project.Key) //nolint:staticcheck // a person reads the text
	}
	next.Root = cmp.Or(next.Root, "/")
	return next, nil
}

// free refuses a folder of its own that a different item on the machine has.
func (b *Binder) free(next WorktreeBinding) error {
	if next.Mode != WorktreeOwn {
		return nil
	}
	for _, other := range b.o.Index.All() {
		if other.Mode == WorktreeOwn && other.Key != next.Key && strings.EqualFold(other.Machine, next.Machine) && other.Dir() == next.Dir() {
			return fmt.Errorf("%s has the folder %s already.", other.Key, next.Dir()) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// row writes the row of a new binding.
func (b *Binder) row(ctx context.Context, w event.Actor, s Subject, next WorktreeBinding) {
	payload := map[string]string{"group": next.Group, "root": next.Root, "machine": next.Machine, "branch": next.Branch,
		"mode": string(next.Mode), "source": next.Source}
	if next.Parent != "" {
		payload["parent"] = next.Parent
	}
	raw, _ := json.Marshal(payload) // strings only
	if next.Source == "auto" {
		w = event.Actor{Type: event.ActorSystem, Name: "binder", Via: w.Via}
	}
	// The folder is bound. A lost row does not undo it.
	_ = b.o.Rows(ctx, w, event.Draft{Kind: "item.worktree.bound", Item: next.Key, ParentItem: next.Parent,
		Project: strings.ToLower(s.Project.Key), Summary: next.Group + " on " + next.Machine, Payload: raw})
}

// Review is the group of a code review, as Adopt reads it. Branch is the branch of its first repo.
type Review struct{ Key, Group, Machine, Root, Branch string }

// Adopt binds the group of a code review of a sub-item that has no binding, so that its review folds into the parent.
// It is for the items made before the bindings (OVERSIRE-584).
func (b *Binder) Adopt(ctx context.Context, reviews []Review) error {
	var errs []error
	for _, r := range reviews {
		if _, ok := b.o.Index.Get(r.Key); ok || r.Group == "" {
			continue
		}
		s, ok := b.o.Item(r.Key)
		if !ok || s.Parent == "" {
			continue
		}
		req := Request{Group: r.Group, Machine: r.Machine, Root: r.Root, Branch: r.Branch}
		if _, err := b.Bind(ctx, event.Actor{Type: event.ActorSystem, Name: "binder"}, s, req, "auto"); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Key, err))
		}
	}
	return errors.Join(errs...)
}

// ReconcileParents writes the parent of each binding again when the tracker moved the item. parent gives the parent
// key of a loaded item.
func (b *Binder) ReconcileParents(_ context.Context, parent func(key string) (string, bool)) error {
	var errs []error
	for _, have := range b.o.Index.All() {
		p, ok := parent(have.Key)
		p = strings.ToUpper(p)
		// An item with no parent keeps the shared group until a person moves it.
		if !ok || p == have.Parent || p == "" && have.Mode == WorktreeParent {
			continue
		}
		have.Parent, have.UpdatedAt = p, b.o.Now().UTC().Truncate(time.Second)
		errs = append(errs, b.o.Records.Put(have.Key, have))
	}
	return errors.Join(errs...)
}

// BranchName fills the branch template of a project. The default is "{key}/{slug}".
func BranchName(template, key, title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	slug := strings.Join(words[:min(len(words), 6)], "-")
	return strings.NewReplacer("{KEY}", key, "{key}", strings.ToLower(key), "{slug}", slug, "{title}", title).
		Replace(cmp.Or(template, "{key}/{slug}"))
}
