package artifact

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/trebi-ai/trebi-artifacts"

	art "github.com/oversire/cli/internal/artifact"
)

// reanchorer finds each unresolved comment of an artifact in each saved version after its origin, one time for each
// version, and keeps the result in the comment store.
type reanchorer struct {
	store    *art.CommentStore
	bundle   func(id string, n int) fs.FS
	versions func(id string) []int
	notify   func(id string)
	// mu keeps running: the artifacts whose Sync runs now.
	mu      sync.Mutex
	running map[string]*anchorRun
}

// anchorRun is the Sync of one artifact that runs now. now holds the channels that close when the run ends. next
// holds those of the kicks that came during the run: they close when the run after it ends.
type anchorRun struct {
	now, next []chan struct{}
}

func newReanchorer(store *art.CommentStore, bundle func(id string, n int) fs.FS, versions func(id string) []int, notify func(id string)) *reanchorer {
	return &reanchorer{store: store, bundle: bundle, versions: versions, notify: notify, running: map[string]*anchorRun{}}
}

// Sync fills each row that is missing for the artifact id. For each unresolved top-level comment, it finds the
// anchor in each saved version after its origin that has no row, and keeps the result. The match starts from the
// anchor of the origin. When that is missing, it tries the anchor of the newest earlier row that was found. The
// status always compares to the origin. A version that is not on this machine, or that does not open, is skipped:
// one line in the log names them. versions gives the saved versions, oldest first. It gives the number of new rows
// and calls notify when the number is not 0. Errors: the store error.
func (r *reanchorer) Sync(ctx context.Context, id string) (int, error) {
	open, err := r.store.OpenThreads(ctx, id)
	if err != nil || len(open) == 0 {
		return 0, err
	}
	rows, err := r.store.Matches(ctx, id, 0)
	if err != nil {
		return 0, err
	}
	pass := &anchorPass{r: r, id: id, rels: map[int]*artifacts.Relocator{}, skipped: map[int]string{}}
	versions, count := r.versions(id), 0
	for _, com := range open {
		n, err := pass.follow(ctx, com, versions, rows[com.ID])
		count += n
		if err != nil {
			return count, err
		}
	}
	pass.logSkipped()
	if count > 0 && r.notify != nil {
		r.notify(id)
	}
	return count, nil
}

// anchorPass is one Sync of the artifact id: the locator of each version that it read, and why it skipped the others.
type anchorPass struct {
	r       *reanchorer
	id      string
	rels    map[int]*artifacts.Relocator
	skipped map[int]string
}

// at gives the locator of version n. It reads a version once a run. Nil when this machine cannot read the version.
func (p *anchorPass) at(n int) *artifacts.Relocator {
	if rel, ok := p.rels[n]; ok {
		return rel
	}
	rel, why := (*artifacts.Relocator)(nil), ""
	if fsys := p.r.bundle(p.id, n); fsys == nil {
		why = "is not on this machine"
	} else if made, err := artifacts.NewRelocator(fsys); err != nil {
		why = "does not open: " + err.Error()
	} else {
		rel = made
	}
	p.rels[n] = rel
	if why != "" {
		p.skipped[n] = why
	}
	return rel
}

// follow fills each row that is missing for the comment com. rows are the rows that the comment has, by version. It
// gives the number of new rows.
func (p *anchorPass) follow(ctx context.Context, com artifacts.Comment, versions []int, rows map[int]artifacts.AnchorMatch) (int, error) {
	count := 0
	var last *artifacts.Anchor
	for _, n := range versions {
		if n <= com.Version {
			continue
		}
		if m, ok := rows[n]; ok {
			last = cmp.Or(m.Anchor, last)
			continue
		}
		rel := p.at(n)
		if rel == nil {
			continue
		}
		m := rel.Locate(com.Anchor, p.at(com.Version), last)
		m.Version = n
		wrote, err := p.r.store.SaveMatch(ctx, com.ID, m)
		if err != nil {
			return count, err
		}
		if wrote {
			count++
		}
		last = cmp.Or(m.Anchor, last)
	}
	return count, nil
}

// logSkipped writes one line that names the versions that the pass did not read.
func (p *anchorPass) logSkipped() {
	if len(p.skipped) == 0 {
		return
	}
	var parts []string
	for _, n := range slices.Sorted(maps.Keys(p.skipped)) {
		parts = append(parts, fmt.Sprintf("v%d (%s)", n, p.skipped[n]))
	}
	log.Printf("artifact: the comments of %s are not checked in %s", p.id, strings.Join(parts, ", "))
}

// Kick runs Sync for the artifact id in the background, one run at a time for each artifact. A kick that comes
// during a run makes Sync run again after it. The channel closes when the run of this kick ends.
func (r *reanchorer) Kick(id string) <-chan struct{} {
	done := make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.running[id]; ok {
		run.next = append(run.next, done)
		return done
	}
	r.running[id] = &anchorRun{now: []chan struct{}{done}}
	go r.run(id)
	return done
}

// run syncs the artifact id until no kick came during the last run.
func (r *reanchorer) run(id string) {
	for {
		if _, err := r.Sync(context.Background(), id); err != nil {
			log.Printf("artifact: the comments of %s are not checked: %v", id, err)
		}
		r.mu.Lock()
		run := r.running[id]
		for _, ch := range run.now {
			close(ch)
		}
		if len(run.next) == 0 {
			delete(r.running, id)
			r.mu.Unlock()
			return
		}
		run.now, run.next = run.next, nil
		r.mu.Unlock()
	}
}
