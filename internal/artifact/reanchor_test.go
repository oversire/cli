package artifact_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
)

// The pages of the re-anchor tests. v2 moves the first button and changes the text of the second. v3 drops the third.
const (
	pageV1 = `<!doctype html><html><body><main><button data-oid="a">Alpha</button><button data-oid="b">Beta</button><button data-oid="c">Gamma</button></main></body></html>`
	pageV2 = `<!doctype html><html><body><section><button data-oid="a">Alpha</button></section><button data-oid="b">Beta!</button><button data-oid="c">Gamma</button></body></html>`
	pageV3 = `<!doctype html><html><body><section><button data-oid="a">Alpha</button></section><button data-oid="b">Beta!</button></body></html>`
)

// openComment adds an open comment of an agent on the element with the data-oid of version n of the artifact id. It
// gives the comment.
func openComment(t *testing.T, e *env, id string, n int, oid string) artifacts.Comment {
	t.Helper()
	w := api(t, e, http.MethodPost, "/v1/artifacts/"+id+"/comments", fmt.Sprintf(`{"version":%d,"oid":%q,"text":"Move this."}`, n, oid), "claude s1")
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return commentOf(t, w)
}

// countSyncs makes the re-anchor of e count its runs, for a test that tells a kick from no kick.
func (e *env) countSyncs() *atomic.Int32 {
	n := &atomic.Int32{}
	versions := e.svc.Reanchor().Versions()
	e.svc.Reanchor().SetVersions(func(id string) []int {
		n.Add(1)
		return versions(id)
	})
	return n
}

// statuses gives the status of each stored row of the comments of the artifact id, as c12@v3.
func statuses(t *testing.T, c *artifact.CommentStore, id string) map[string]artifacts.AnchorStatus {
	t.Helper()
	rows, err := c.Matches(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]artifacts.AnchorStatus{}
	for com, byVersion := range rows {
		for n, m := range byVersion {
			out[fmt.Sprintf("%s@v%d", com, n)] = m.Status
		}
	}
	return out
}

// TestReanchorSync: Sync finds each unresolved thread of v1 in v2 and in v3 one time: moved, changed and gone. A
// resolved thread gets no row. A version that is not on this machine is skipped. A second Sync writes 0 rows. A
// thread on v1 that comes after v3 gets its rows for v2 and v3. notify gets the artifact when rows are new.
func TestReanchorSync(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	files := map[int]string{1: pageV1, 2: pageV2, 3: pageV3}
	var notified []string
	r := artifact.NewReanchorer(c, func(_ string, n int) fs.FS {
		if html, ok := files[n]; ok {
			return os.DirFS(bundle(t, map[string]string{"index.html": html}))
		}
		return nil
	}, func(string) []int { return []int{1, 2, 3, 4} }, func(id string) { notified = append(notified, id) })
	a := agentThread(t, c, review, 1, elementWith("a", "Alpha"))
	b := agentThread(t, c, review, 1, elementWith("b", "Beta"))
	gone := agentThread(t, c, review, 1, elementWith("c", "Gamma"))
	done := agentThread(t, c, review, 1, elementWith("a", "Alpha"))
	if _, err := c.Resolve(ctx, done.ID, human); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Sync(ctx, review); err != nil || n != 6 {
		t.Fatalf("first sync wrote %d rows, %v", n, err)
	}
	// The status compares to the origin: c is back in v3 with its text, and b differs from its origin in each one.
	want := map[string]artifacts.AnchorStatus{
		a.ID + "@v2": artifacts.AnchorSame, a.ID + "@v3": artifacts.AnchorSame,
		b.ID + "@v2": artifacts.AnchorChanged, b.ID + "@v3": artifacts.AnchorChanged,
		gone.ID + "@v2": artifacts.AnchorSame, gone.ID + "@v3": artifacts.AnchorMissing,
	}
	// The row of a keeps the new path, b differs from the text of its origin, and c has no anchor in v3.
	rows, err := c.Matches(ctx, review, 0)
	if err != nil || !maps.Equal(statuses(t, c, review), want) || rows[a.ID][2].Anchor == nil || rows[a.ID][2].Anchor.Element.Path != "section > button" ||
		rows[b.ID][2].Changes[0] != "text" || rows[gone.ID][3].Anchor != nil || rows[a.ID][2].Check != artifacts.CheckSource {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	if n, err := r.Sync(ctx, review); err != nil || n != 0 {
		t.Fatalf("second sync wrote %d rows, %v", n, err)
	}
	// A thread on v1 that comes after v3 gets its rows for v2 and v3. v4 is not on this machine, so it is skipped.
	late := agentThread(t, c, review, 1, elementWith("b", "Beta"))
	if n, err := r.Sync(ctx, review); err != nil || n != 2 {
		t.Fatalf("third sync wrote %d rows, %v", n, err)
	}
	want[late.ID+"@v2"], want[late.ID+"@v3"] = artifacts.AnchorChanged, artifacts.AnchorChanged
	if got := statuses(t, c, review); !maps.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	if !slices.Equal(notified, []string{review, review}) {
		t.Fatalf("notify got %v, want the artifact after the first and the third sync", notified)
	}
}

// TestReanchorKickSerial: a kick runs Sync in the background. Two kicks during one run give one more run after it,
// and each channel closes at the end of its run.
func TestReanchorKickSerial(t *testing.T) {
	c := commentStore(t)
	agentThread(t, c, review, 1, elementWith("a", "Alpha"))
	// The first read of a version holds the first run until the kicks came in.
	gate, reads, runs := make(chan struct{}), &atomic.Int32{}, &atomic.Int32{}
	page := os.DirFS(bundle(t, map[string]string{"index.html": pageV2}))
	r := artifact.NewReanchorer(c, func(string, int) fs.FS {
		if reads.Add(1) == 1 {
			<-gate
		}
		return page
	}, func(string) []int {
		runs.Add(1)
		return []int{1, 2}
	}, nil)
	first := r.Kick(review)
	await(t, func() bool { return runs.Load() == 1 })
	second, third := r.Kick(review), r.Kick(review)
	if runs.Load() != 1 {
		t.Fatalf("%d runs during the first run: the kicks did not wait", runs.Load())
	}
	close(gate)
	<-first
	<-second
	<-third
	if runs.Load() != 2 {
		t.Fatalf("%d runs, want 2", runs.Load())
	}
	if got := statuses(t, c, review); !maps.Equal(got, map[string]artifacts.AnchorStatus{"c1@v2": artifacts.AnchorSame}) {
		t.Fatalf("rows %v", got)
	}
}

// TestPutReanchorsComments: a put of a new version makes the daemon find each thread of the older versions in that
// version. A put with no change does not run the check: only the kick of the wait runs.
func TestPutReanchorsComments(t *testing.T) {
	e := newEnv(t, 0)
	dir := bundle(t, map[string]string{"index.html": pageV1})
	e.put(artifact.ArtifactPut{Dir: dir, Name: "ui-preview", Tickets: []string{"ACME-142"}})
	rec, _ := e.svc.Book().ByName("ui-preview")
	com := openComment(t, e, rec.ID, 1, "a")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV2}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	<-e.svc.Reanchor().Kick(rec.ID)
	if got := statuses(t, e.comments, rec.ID); !maps.Equal(got, map[string]artifacts.AnchorStatus{com.ID + "@v2": artifacts.AnchorSame}) {
		t.Fatalf("rows %v", got)
	}
	syncs := e.countSyncs()
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": pageV2}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
	<-e.svc.Reanchor().Kick(rec.ID)
	if got := syncs.Load(); got != 1 {
		t.Fatalf("%d runs after a put with no change, want 1", got)
	}
}

// TestPullReanchorsComments: a pull of a new version makes the daemon find each thread of the older versions in
// that version.
func TestPullReanchorsComments(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	pull := func(page string) {
		t.Helper()
		dir := filepath.Join(e.root, "inbox", "acme-142.flow")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir, Session: "h1"}); err != nil {
			t.Fatal(err)
		}
	}
	pull(pageV1)
	rec, _ := e.svc.Book().ByName("flow")
	com := openComment(t, e, rec.ID, 1, "a")
	pull(pageV2)
	want := map[string]artifacts.AnchorStatus{com.ID + "@v2": artifacts.AnchorSame}
	await(t, func() bool { return maps.Equal(statuses(t, e.comments, rec.ID), want) })
}

// TestSnapshotReanchors: a snapshot of a new version runs the check. A snapshot with no change does not: only the
// kick of the wait runs.
func TestSnapshotReanchors(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "snap")
	draftWrite(t, out.Draft, "index.html", pageV1)
	e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	com := openComment(t, e, out.Artifact.ID, 1, "a")
	draftWrite(t, out.Draft, "index.html", pageV2)
	ans, err := e.svc.SaveSnapshot(context.Background(), out.Artifact.ID, human)
	if err != nil || ans.Unchanged || ans.Version != 2 {
		t.Fatalf("%+v %v", ans, err)
	}
	<-e.svc.Reanchor().Kick(out.Artifact.ID)
	if got := statuses(t, e.comments, out.Artifact.ID); !maps.Equal(got, map[string]artifacts.AnchorStatus{com.ID + "@v2": artifacts.AnchorSame}) {
		t.Fatalf("rows %v", got)
	}
	syncs := e.countSyncs()
	if ans, err = e.svc.SaveSnapshot(context.Background(), out.Artifact.ID, human); err != nil || !ans.Unchanged {
		t.Fatalf("%+v %v", ans, err)
	}
	<-e.svc.Reanchor().Kick(out.Artifact.ID)
	if got := syncs.Load(); got != 1 {
		t.Fatalf("%d runs after a snapshot with no change, want 1", got)
	}
}
