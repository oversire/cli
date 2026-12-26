package binding

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

type recs map[string]json.RawMessage

func (r recs) Records(string) (map[string]json.RawMessage, error) { return r, nil }

// abs makes a Unix test path absolute on this OS.
func abs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

func bind(key, machine, group, parent string, mode WorktreeMode) WorktreeBinding {
	return WorktreeBinding{Key: key, Machine: machine, Root: abs("/w"), Group: group, Branch: "b", Parent: parent, Mode: mode,
		Source: "create", UpdatedAt: time.Unix(0, 0).UTC()}
}

func put(b WorktreeBinding) fleet.StoreOp {
	raw, _ := json.Marshal(b)
	return fleet.StoreOp{Collection: CollectionWorktreeBindings, ID: b.Key, Op: fleet.StorePut, Record: raw}
}

func index(t *testing.T, bs ...WorktreeBinding) *Index {
	t.Helper()
	r := recs{}
	for _, b := range bs {
		r[b.Key], _ = json.Marshal(b)
	}
	x := NewIndex("mbp", nil)
	if err := x.Load(r); err != nil {
		t.Fatal(err)
	}
	return x
}

func keys(bs []WorktreeBinding) []string {
	out := []string{}
	for _, b := range bs {
		out = append(out, b.Key)
	}
	return out
}

func TestIndexChildren(t *testing.T) {
	x := index(t, bind("P-3", "mbp", ".wt/p-3", "P", WorktreeOwn), bind("P-2", "mini", ".wt/p-2", "P", WorktreeOwn),
		bind("Q-1", "mbp", ".wt/q-1", "", WorktreeOwn))
	if got := keys(x.Children("p")); len(got) != 2 || got[0] != "P-2" || got[1] != "P-3" {
		t.Fatalf("children = %v", got)
	}
	if got := keys(x.Mine()); len(got) != 2 || got[0] != "P-3" || got[1] != "Q-1" {
		t.Fatalf("mine = %v", got)
	}
}

func TestIndexApplyDelete(t *testing.T) {
	x := index(t)
	x.Apply([]fleet.StoreOp{put(bind("P-1", "mbp", ".wt/p-1", "P", WorktreeOwn)), {Collection: "agents", ID: "P-2", Op: fleet.StorePut}})
	if _, ok := x.Get("p-1"); !ok || len(x.Children("P")) != 1 {
		t.Fatal("the put is missing")
	}
	x.Apply([]fleet.StoreOp{{Collection: CollectionWorktreeBindings, ID: "P-1", Op: fleet.StoreDelete}})
	if _, ok := x.Get("P-1"); ok || len(x.Children("P")) != 0 {
		t.Fatal("the delete did not drop the key")
	}
}

func TestIndexReadsShowEachChange(t *testing.T) {
	x := index(t, bind("P-2", "mbp", ".wt/p-2", "", WorktreeOwn))
	one, three := bind("P-1", "mbp", ".wt/p-1", "", WorktreeOwn), bind("P-3", "mbp", ".wt/p-3", "", WorktreeOwn)
	raw, _ := json.Marshal(three)
	for _, c := range []struct {
		name   string
		change func() error
		want   []string
	}{
		{"start", func() error { return nil }, []string{"P-2"}},
		{"push", func() error { return x.Put([]WorktreeBinding{one}) }, []string{"P-1", "P-2"}},
		{"apply", func() error { x.Apply([]fleet.StoreOp{put(three)}); return nil }, []string{"P-1", "P-2", "P-3"}},
		{"load", func() error { return x.Load(recs{"P-3": raw}) }, []string{"P-1", "P-3"}},
	} {
		if err := c.change(); err != nil {
			t.Fatal(err)
		}
		got := x.All()
		if !slices.Equal(keys(got), c.want) {
			t.Errorf("%s: keys = %v, want %v", c.name, keys(got), c.want)
		}
		clear(got) // a caller owns its list
	}
}

func TestIndexAt(t *testing.T) {
	x := index(t, bind("A-1", "mbp", ".wt/a-1", "", WorktreeOwn), bind("A-2", "mbp", abs("/w/.wt/a-1/cli/sub"), "", WorktreeOwn),
		bind("A-3", "mini", abs("/w/other"), "", WorktreeOwn), bind("A-4", "mbp", ".wt/a-1", "A-1", WorktreeParent))
	if b, ok := x.At(abs("/w/.wt/a-1/oversire/Sources")); !ok || b.Key != "A-1" {
		t.Fatalf("at = %v %v", b.Key, ok)
	}
	if b, ok := x.At(abs("/w/.wt/a-1/cli/sub/x")); !ok || b.Key != "A-2" {
		t.Fatalf("the longest folder wins: %v", b.Key)
	}
	if _, ok := x.At(abs("/w/other")); ok {
		t.Fatal("a binding of another machine")
	}
	if _, ok := x.At(abs("/w/.wt/a-10")); ok {
		t.Fatal("a folder with the same prefix")
	}
	if x.GroupPath("A-1") != ".wt/a-1" || x.GroupPath("A-3") != "" {
		t.Fatal("group path")
	}
}

func TestIndexSkipsBadGroup(t *testing.T) {
	x := index(t, bind("B-1", "mbp", "../x", "", WorktreeOwn), bind("B-2", "mbp", ".wt/b-2", "", WorktreeOwn))
	if _, ok := x.Get("B-1"); ok {
		t.Fatal("a .. group is in the index")
	}
	if _, ok := x.Get("B-2"); !ok {
		t.Fatal("a good record is missing")
	}
}

func TestWorktreeBindingDirJoinsARelativeGroup(t *testing.T) {
	root, quick := t.TempDir(), filepath.Join(t.TempDir(), "quick")
	if got := (WorktreeBinding{Root: root, Group: ".wt/x-1"}).Dir(); got != filepath.Join(root, ".wt", "x-1") {
		t.Fatal(got)
	}
	if got := (WorktreeBinding{Root: root, Group: quick}).Dir(); got != quick {
		t.Fatal(got)
	}
}
