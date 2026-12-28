package automation

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/work"
)

// machines are the daemons of the group (*fleet.Roster).
type machines interface {
	Self() fleet.GroupMember
	Members() []fleet.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

// Binds keeps the worktree bindings with the work: it binds a new worktree to its item, binds the review folders of the
// sub-items and writes the parents again.
type Binds struct {
	d        Deps
	group    machines
	bindings *binding.Index
	binder   *binding.Binder
}

func NewBinds(d Deps, group machines, bindings *binding.Index, binder *binding.Binder) *Binds {
	return &Binds{d, group, bindings, binder}
}

func (b *Binds) Look(ctx context.Context) error {
	snaps, err := b.d.projects()
	if err != nil {
		return err
	}
	names := []string{}
	for _, m := range b.group.Members() {
		names = append(names, m.Machine)
	}
	if len(names) == 0 {
		names = []string{b.group.Self().Machine}
	}
	var errs []error
	var reviews []binding.Review
	for _, machine := range names {
		trees, page := b.read(ctx, machine)
		reviews = append(reviews, codeReviews(page)...)
		errs = append(errs, b.bind(ctx, machine, trees.Worktrees, snaps)...)
	}
	if !b.d.Owns() {
		return errors.Join(errs...)
	}
	parent := func(key string) (string, bool) {
		it, ok := find(snaps, key)
		if !ok {
			return "", false
		}
		return it.Subject().Parent, true
	}
	return errors.Join(append(errs, b.binder.Adopt(ctx, reviews), b.binder.ReconcileParents(ctx, parent))...)
}

// read gets the worktrees and the reviews of a machine. A machine that does not answer gives no guess and no review.
func (b *Binds) read(ctx context.Context, machine string) (trees binding.WorktreesPage, page review.ReviewsPage) {
	if err := b.call(ctx, machine, "/v1/worktrees", &trees); err != nil {
		b.d.Log.Debug("automations: binds: no worktrees", "machine", machine, "err", err) //nolint:sloglint // the line stays as it was
	}
	if err := b.call(ctx, machine, "/v1/reviews?kind=code", &page); err != nil {
		b.d.Log.Debug("automations: binds: no reviews", "machine", machine, "err", err) //nolint:sloglint // the line stays as it was
	}
	return trees, page
}

// codeReviews gives the code reviews with no parts, as the binder reads them.
func codeReviews(page review.ReviewsPage) (out []binding.Review) {
	for _, r := range page.Reviews {
		if r.Kind != review.ReviewCode || r.Parts != nil {
			continue
		}
		code := binding.Review{Key: r.Key, Group: r.Group, Machine: r.Machine, Root: r.Root}
		if len(r.Repos) > 0 {
			code.Branch = r.Repos[0].Branch
		}
		out = append(out, code)
	}
	return out
}

// bind binds each new worktree of the machine to the item that it names.
func (b *Binds) bind(ctx context.Context, machine string, trees []binding.WorktreeInfo, snaps []work.Snap) (errs []error) {
	for _, w := range trees {
		// A branch guess alone never links: the name of a branch is not a sure sign.
		g := w.Guess
		if g == nil || g.From == "branch" || w.Uncommitted == 0 && w.Ahead == 0 || b.owned(machine, w.Path) {
			continue
		}
		it, ok := find(snaps, g.Key)
		if _, bound := b.bindings.Get(g.Key); bound || !ok || !b.d.Owns() {
			continue
		}
		who := event.Actor{Type: event.ActorSystem, Name: "binder", Via: "daemon"}
		req := binding.Request{Group: groupDir(w, trees), Machine: machine, Branch: w.Branch}
		if _, err := b.binder.Bind(ctx, who, it.Subject(), req, "auto"); err != nil {
			errs = append(errs, fmt.Errorf("Binder: %s: %w", g.Key, err)) //nolint:staticcheck // a person reads the text
		}
	}
	return errs
}

func (b *Binds) call(ctx context.Context, machine, route string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return b.group.Call(ctx, machine, methodGet, route, nil, out)
}

// owned tells if the folder of a binding of the machine holds dir.
func (b *Binds) owned(machine, dir string) bool {
	return slices.ContainsFunc(b.bindings.All(), func(have binding.WorktreeBinding) bool {
		return have.Mode == binding.WorktreeOwn && have.Machine == machine && within(dir, path.Clean(have.Dir()))
	})
}

func within(dir, root string) bool {
	rest, ok := strings.CutPrefix(dir, root)
	return ok && (rest == "" || strings.HasPrefix(rest, "/"))
}

// groupDir is the folder to bind: the parent folder when a worktree of another repo is in it (a group), else the worktree.
func groupDir(w binding.WorktreeInfo, all []binding.WorktreeInfo) string {
	parent := path.Dir(w.Path)
	if slices.ContainsFunc(all, func(o binding.WorktreeInfo) bool { return o.Repo != w.Repo && path.Dir(o.Path) == parent }) {
		return parent
	}
	return w.Path
}
