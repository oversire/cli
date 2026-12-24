package binding

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

type noRows struct{}

func (noRows) AddFor(wire.DaemonSession, wire.EventDraft) {}

func TestBind(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 500, time.UTC)
	root := abs("/w")
	of := func(key, parent string) Subject {
		return Subject{Key: key, Title: "Fix the door, and the big red hinge of it", Parent: parent,
			Project: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}}
	}
	for _, tc := range []struct {
		name     string
		daemon   string // the machine of the daemon
		template string // the branch template of the project
		noRoot   bool
		sessions string
		have     []wire.WorktreeBinding
		s        Subject
		r        Request
		ensure   bool
		want     string // "machine mode dir branch source parent", or the error
		row      string // actor and summary
	}{
		{name: "the defaults", s: of("fake-1", ""), want: "mbp own " + filepath.Join(root, ".wt/fake-1") + " fake-1/fix-the-door-and-the-big create ",
			row: "human ann .wt/fake-1 on mbp"},
		{name: "a template", template: "work/{KEY}-{key}", s: of("FAKE-1", ""), r: Request{Group: "trees/{KEY}"},
			want: "mbp own " + filepath.Join(root, "trees/FAKE-1") + " work/FAKE-1-fake-1 create "},
		{name: "a template with no result", template: "{slug}", s: Subject{Key: "FAKE-1", Project: of("", "").Project},
			want: "mbp own " + filepath.Join(root, ".wt/fake-1") + " fake-1 create "},
		{name: "the sessions machine", sessions: "mini", s: of("FAKE-1", ""), r: Request{Branch: "b"},
			want: "mini own " + filepath.Join(root, ".wt/fake-1") + " b create "},
		{name: "share the parent", have: []wire.WorktreeBinding{bind("P-1", "mbp", ".wt/p", "", wire.WorktreeOwn)}, s: of("FAKE-2", "p-1"),
			r: Request{ShareParent: true}, want: "mbp parent " + filepath.Join(root, ".wt/p") + " b create P-1"},
		{name: "share a parent with no binding", s: of("FAKE-2", "FAKE-1"), r: Request{ShareParent: true},
			want: "mbp parent " + filepath.Join(root, ".wt/fake-1") + "  create FAKE-1"},
		{name: "an absolute group", noRoot: true, s: of("FAKE-1", ""), r: Request{Group: abs("/g/{key}"), Branch: "b"},
			want: "mbp own " + abs("/g/fake-1") + " b create "},
		{name: "a .. part", s: of("FAKE-1", ""), r: Request{Group: "../{key}"}, want: "the path ../{key} is empty or has a .. part."},
		{name: "no root", noRoot: true, s: of("FAKE-1", ""), want: "the project FAKE has no workspace root. Set it in Settings › Projects."},
		{name: "no machine", daemon: "-", s: of("FAKE-1", ""), want: "no machine runs the sessions. Set it in Settings › Machines."},
		{name: "a taken folder", have: []wire.WorktreeBinding{bind("P-1", "MBP", ".wt/p", "", wire.WorktreeOwn)}, s: of("FAKE-1", ""),
			r: Request{Group: ".wt/p/"}, want: "P-1 has the folder " + filepath.Join(root, ".wt/p") + " already."},
		{name: "the folder of another machine", have: []wire.WorktreeBinding{bind("P-1", "mini", ".wt/p", "", wire.WorktreeOwn)}, s: of("FAKE-1", ""),
			r: Request{Group: ".wt/p", Branch: "b"}, want: "mbp own " + filepath.Join(root, ".wt/p") + " b create "},
		{name: "ensure keeps the present one", have: []wire.WorktreeBinding{bind("FAKE-1", "mini", ".wt/x", "", wire.WorktreeOwn)}, s: of("fake-1", ""),
			ensure: true, want: "mini own " + filepath.Join(root, ".wt/x") + " b create "},
		{name: "ensure makes the default one", s: of("FAKE-1", ""), ensure: true,
			want: "mbp own " + filepath.Join(root, ".wt/fake-1") + " fake-1/fix-the-door-and-the-big auto ", row: "system binder .wt/fake-1 on mbp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, person := context.Background(), server.Who{Type: wire.ActorHuman, Name: "ann"}
			dir := t.TempDir()
			log, err := store.Open(filepath.Join(dir, "store.db"), func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
			if err != nil {
				t.Fatal(err)
			}
			err = set.EditProject(ctx, person, "FAKE", func(project, _ map[string]any) ([]string, error) {
				project["branchTemplate"] = tc.template
				if !tc.noRoot {
					project["orcaRoot"] = root
				}
				return []string{"branchTemplate"}, nil
			})
			if err == nil && tc.sessions != "" {
				_, err = set.Edit(ctx, person, settings.Sessions, func(v map[string]any) error { v["sessions"] = tc.sessions; return nil })
			}
			if err != nil {
				t.Fatal(err)
			}
			machine := "mbp"
			if tc.daemon == "-" {
				machine = ""
			}
			x := NewIndex(machine, nil)
			log.OnApply(func(ops []wire.StoreOp, _ int) { x.Apply(ops) })
			records := store.NewCollection[wire.WorktreeBinding](log, wire.CollectionWorktreeBindings, func() string { return "mbp" })
			for _, b := range tc.have {
				if err := records.Put(b.Key, b); err != nil {
					t.Fatal(err)
				}
			}
			var row string
			binder := NewBinder(Options{Index: x, Records: records, Settings: set, Now: func() time.Time { return now },
				Rows: func(_ context.Context, w server.Who, d wire.EventDraft) error {
					row = fmt.Sprintf("%s %s %s", w.Type, w.Name, d.Summary)
					return nil
				}})
			var got wire.WorktreeBinding
			if tc.ensure {
				got, err = binder.Ensure(ctx, person, tc.s, "auto")
			} else {
				got, err = binder.Bind(ctx, person, tc.s, tc.r, "create")
			}
			text := fmt.Sprintf("%s %s %s %s %s %s", got.Machine, got.Mode, got.Dir(), got.Branch, got.Source, got.Parent)
			if err != nil {
				text = err.Error()
			} else if kept, _ := x.Get(got.Key); kept.Dir() != got.Dir() {
				t.Errorf("the index has %+v", kept)
			}
			if text != tc.want {
				t.Errorf("got  %q\nwant %q", text, tc.want)
			}
			if tc.row != "" && row != tc.row {
				t.Errorf("row %q, want %q", row, tc.row)
			}
		})
	}
}
