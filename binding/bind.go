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

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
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
	Project            wire.ProjectRef
}

// Options holds what a Binder reads and writes.
type Options struct {
	Index    *Index
	Records  fleet.Collection[wire.WorktreeBinding]
	Settings *settings.Book
	Rows     func(context.Context, server.Who, wire.EventDraft) error
	Now      func() time.Time
	Item     func(key string) (Subject, bool) // a loaded item, for Adopt
}

// Binder makes the worktree bindings (OVERSIRE-584, 1264). The store must give its ops to the index.
type Binder struct{ o Options }

func NewBinder(o Options) *Binder { return &Binder{o} }

// Ensure gives the binding of the item. It makes the default one when there is none.
func (b *Binder) Ensure(ctx context.Context, w server.Who, s Subject, source string) (wire.WorktreeBinding, error) {
	if have, ok := b.o.Index.Get(s.Key); ok {
		return have, nil
	}
	return b.Bind(ctx, w, s, Request{}, source)
}

// Bind sets the folder of the item. The error is a text for the user.
func (b *Binder) Bind(ctx context.Context, w server.Who, s Subject, r Request, source string) (wire.WorktreeBinding, error) {
	var none wire.WorktreeBinding
	set := b.o.Settings.Now()
	project := set.Project(s.Project.Key)
	next := wire.WorktreeBinding{Key: strings.ToUpper(s.Key), Parent: strings.ToUpper(s.Parent),
		Machine: cmp.Or(r.Machine, set.Sessions.Sessions, b.o.Index.machine), Mode: wire.WorktreeOwn, Source: source,
		UpdatedAt: b.o.Now().UTC().Truncate(time.Second), UpdatedBy: w.Name} // the app reads no fraction of a second
	if next.Machine == "" {
		return none, fmt.Errorf("no machine runs the sessions. Set it in Settings › Machines.")
	}
	if r.ShareParent && next.Parent != "" {
		parent, _ := b.o.Index.Get(next.Parent)
		next.Mode, next.Root, next.Branch = wire.WorktreeParent, parent.Root, parent.Branch
		next.Group = cmp.Or(parent.Group, ".wt/"+strings.ToLower(next.Parent))
	} else {
		key := strings.ToLower(next.Key)
		template := cmp.Or(r.Group, ".wt/{key}")
		next.Group = strings.TrimSpace(strings.NewReplacer("{key}", key, "{KEY}", next.Key).Replace(template))
		if next.Group == "" || slices.Contains(strings.Split(next.Group, "/"), "..") {
			return none, fmt.Errorf("the path %s is empty or has a .. part.", template)
		}
		next.Branch = cmp.Or(r.Branch, BranchName(project.BranchTemplate, next.Key, s.Title), key)
	}
	next.Root = cmp.Or(next.Root, r.Root, set.Projects.Orca.Roots[s.Project.StoreKey()], project.OrcaRoot)
	if next.Root == "" && !filepath.IsAbs(next.Group) {
		return none, fmt.Errorf("the project %s has no workspace root. Set it in Settings › Projects.", s.Project.Key)
	}
	next.Root = cmp.Or(next.Root, "/")
	if next.Mode == wire.WorktreeOwn {
		for _, other := range b.o.Index.All() {
			if other.Mode == wire.WorktreeOwn && other.Key != next.Key && strings.EqualFold(other.Machine, next.Machine) && other.Dir() == next.Dir() {
				return none, fmt.Errorf("%s has the folder %s already.", other.Key, next.Dir())
			}
		}
	}
	if err := b.o.Records.Put(next.Key, next); err != nil {
		return none, err
	}
	payload := map[string]string{"group": next.Group, "root": next.Root, "machine": next.Machine, "branch": next.Branch,
		"mode": string(next.Mode), "source": source}
	if next.Parent != "" {
		payload["parent"] = next.Parent
	}
	raw, _ := json.Marshal(payload) // strings only
	if source == "auto" {
		w = server.Who{Type: wire.ActorSystem, Name: "binder", Via: w.Via}
	}
	// The folder is bound. A lost row does not undo it.
	_ = b.o.Rows(ctx, w, wire.EventDraft{Kind: "item.worktree.bound", Item: next.Key, ParentItem: next.Parent,
		Project: strings.ToLower(s.Project.Key), Summary: next.Group + " on " + next.Machine, Payload: raw})
	return next, nil
}

// Adopt binds the group of a code review of a sub-item that has no binding, so that its review folds into the parent.
// It is for the items made before the bindings (OVERSIRE-584).
func (b *Binder) Adopt(ctx context.Context, reviews []wire.ReviewSummary) error {
	var errs []error
	for _, r := range reviews {
		if _, ok := b.o.Index.Get(r.Key); ok || r.Kind != wire.ReviewCode || r.Parts != nil || r.Group == "" {
			continue
		}
		s, ok := b.o.Item(r.Key)
		if !ok || s.Parent == "" {
			continue
		}
		req := Request{Group: r.Group, Machine: r.Machine, Root: r.Root}
		if len(r.Repos) > 0 {
			req.Branch = r.Repos[0].Branch
		}
		if _, err := b.Bind(ctx, server.Who{Type: wire.ActorSystem, Name: "binder"}, s, req, "auto"); err != nil {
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
		if !ok || p == have.Parent || p == "" && have.Mode == wire.WorktreeParent {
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
