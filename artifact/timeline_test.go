package artifact_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/artifact"
	art "github.com/oversire/cli/internal/artifact"
)

// TestTimelineCountsChangedFiles: the timeline counts the files of the draft that differ from
// the newest version. A draft equal to v1 gives 0; an edit and a new file give 2; a removed file
// counts; .build/ and Skip paths do not count.
func TestTimelineCountsChangedFiles(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "counter")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	if tl := e.svc.Timeline(rec(t, e, out)); tl.Changed != 1 || len(tl.Versions) != 0 {
		t.Fatalf("a draft with no version counts each file: %+v", tl)
	}
	e.put(art.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	tl := e.svc.Timeline(rec(t, e, out))
	if tl.Changed != 0 || len(tl.Versions) != 1 || tl.Versions[0].N != 1 || tl.Versions[0].By != "claude" || tl.Newest() != 1 || tl.Progress() {
		t.Fatalf("a draft equal to v1 gives 0: %+v", tl)
	}
	draftWrite(t, out.Draft, "index.html", plainHTML+"<p>An edit.</p>")
	draftWrite(t, out.Draft, "about.html", plainHTML)
	draftWrite(t, out.Draft, ".build/app.js", "x")
	draftWrite(t, out.Draft, "node_modules/pkg/index.js", "x")
	draftWrite(t, out.Draft, "notes.pyc", "x")
	if tl = e.svc.Timeline(rec(t, e, out)); tl.Changed != 2 || !tl.Progress() {
		t.Fatalf("an edit and a new file give 2, and Skip paths do not count: %+v", tl)
	}
	// The store copies a .build folder of a draft, so it goes before the put.
	if err := os.RemoveAll(filepath.Join(out.Draft, ".build")); err != nil {
		t.Fatal(err)
	}
	e.put(art.ArtifactPut{ID: out.Artifact.ID, Agent: "codex"})
	if tl = e.svc.Timeline(rec(t, e, out)); tl.Changed != 0 || len(tl.Versions) != 2 || tl.Versions[0].N != 2 || tl.Versions[0].By != "codex" {
		t.Fatalf("v2 is the newest, and the draft gives 0: %+v", tl)
	}
	if err := os.Remove(filepath.Join(out.Draft, "about.html")); err != nil {
		t.Fatal(err)
	}
	if tl = e.svc.Timeline(rec(t, e, out)); tl.Changed != 1 {
		t.Fatalf("a removed file counts: %+v", tl)
	}
}

// TestTimelineWithoutDraft: a record with no draft folder counts no change, and its versions
// are newest first with their label.
func TestTimelineWithoutDraft(t *testing.T) {
	e := newEnv(t, 0)
	tl := e.svc.Timeline(artifact.Record{ID: "pulled-7k2q", Name: "pulled", Versions: []art.ArtifactVersion{
		{N: 1, By: "claude"}, {N: 2, By: "you", Label: artifact.SnapshotLabel},
	}})
	if tl.Changed != 0 || tl.Progress() || len(tl.Versions) != 2 || tl.Versions[0].N != 2 || tl.Versions[0].Label != artifact.SnapshotLabel || tl.Versions[1].N != 1 {
		t.Fatalf("timeline %+v", tl)
	}
}

// TestTreeSumsKeepSavedSums: the daemon reads a saved version once, and a draft file keeps its
// sum while its size and its mtime do not change.
func TestTreeSumsKeepSavedSums(t *testing.T) {
	e := newEnv(t, 0)
	out := newArtifact(t, e, "sums")
	draftWrite(t, out.Draft, "index.html", plainHTML)
	e.put(art.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if tl := e.svc.Timeline(rec(t, e, out)); tl.Changed != 0 {
		t.Fatalf("a draft equal to v1 gives 0: %+v", tl)
	}
	// A file of the saved version is gone: the timeline still reads the sums of the first read.
	stored := filepath.Join(e.root, "store", out.Artifact.ID, "1", "index.html")
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	if tl := e.svc.Timeline(rec(t, e, out)); tl.Changed != 0 {
		t.Fatalf("the saved version was read again: %+v", tl)
	}
	// A draft file with the same size and the same mtime keeps its sum. A new mtime reads it again.
	p := filepath.Join(out.Draft, "index.html")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(plainHTML, "Preview", "Version", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if tl := e.svc.Timeline(rec(t, e, out)); tl.Changed != 0 {
		t.Fatalf("the sum changed with the same size and mtime: %+v", tl)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if tl := e.svc.Timeline(rec(t, e, out)); tl.Changed != 1 {
		t.Fatalf("the sum stayed after a new mtime: %+v", tl)
	}
}

// TestDiffSums lists the paths that two trees do not share with the same sum, in order.
func TestDiffSums(t *testing.T) {
	a := map[string]string{"a": "1", "b": "2", "c": "3"}
	b := map[string]string{"a": "1", "b": "9", "d": "4"}
	if got := artifact.DiffSums(a, b); strings.Join(got, ",") != "b,c,d" {
		t.Fatalf("diff %q", got)
	}
	if got := artifact.DiffSums(a, a); len(got) != 0 {
		t.Fatalf("equal trees give %q", got)
	}
}
