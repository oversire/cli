package automation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	trackersource "github.com/oversire/cli/internal/tracker/source"
)

const (
	prURL  = "https://host.test/pr/5"
	runURL = "https://host.test/run/9"
)

// binder gives the bindings of the rig. Each binding goes through the home store.
func (r *rig) binder() (*binding.Index, *binding.Binder) {
	if r.bindings == nil {
		r.bindings = binding.NewIndex("mbp", slog.Default())
		r.oplog.OnApply(func(ops []fleet.StoreOp, _ int) { r.bindings.Apply(ops) })
		r.binds = binding.NewBinder(binding.Options{Index: r.bindings, Settings: r.settings, Now: func() time.Time { return r.now },
			Records: fleet.NewCollection[binding.WorktreeBinding](r.oplog, binding.CollectionWorktreeBindings, func() string { return "mbp" }),
			Rows:    func(context.Context, event.Actor, event.Draft) error { return nil },
			Item: func(key string) (binding.Subject, bool) {
				it, err := r.board.Item(key)
				return it.Subject(), err == nil
			}})
	}
	return r.bindings, r.binds
}

func (r *rig) bind(key, group string) {
	r.t.Helper()
	_, b := r.binder()
	it, err := r.board.Item(key)
	r.must(err)
	_, err = b.Bind(r.t.Context(), event.Actor{Type: event.ActorHuman, Name: "ann"}, it.Subject(), binding.Request{Group: abs(group), Branch: "feat"}, "create")
	r.must(err)
}

func (r *rig) switchOff(section settings.Section, key string) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, section, func(v map[string]any) error {
		if block, ok := v["writeBack"].(map[string]any); ok && section == settings.Agents {
			block[key] = !block[key].(bool)
			return nil
		}
		v[key] = false
		return nil
	})
	r.must(err)
}

// plain is a tracker with no labels.
type plain struct {
	trackersource.Tracker
	trackersource.LinkManager
	trackersource.BlockWriter
}

type writeRig struct {
	*rig
	work map[string]automation.WorkState
	wb   *automation.WriteBack
}

func newWriteRig(t *testing.T) *writeRig {
	w := &writeRig{rig: newRig(t), work: map[string]automation.WorkState{}}
	w.restart()
	return w
}

func (w *writeRig) restart() {
	x, _ := w.binder()
	w.wb = automation.NewWriteBack(w.deps(), func() map[string]automation.WorkState { return w.work }, x,
		func() string { return "https://mbp.test/" })
}

// session gives the item a session in this state, with one run and one pull request.
func (w *writeRig) session(key string, state session.SessionPhase) {
	w.work[key] = automation.WorkState{
		Session: &session.DaemonSession{ID: "s1", State: state, StateSince: w.since},
		Runs:    []checks.CIRun{{URL: runURL, Number: 9, WorkflowName: "test", Status: "completed", Conclusion: "success"}},
		PRs:     []automation.PullRequest{{Repo: "o/r", ChangeRequest: code.ChangeRequest{Number: 5, URL: prURL, State: "OPEN"}}},
	}
}

// look reads the tracker, one minute later, and runs the job.
func (w *writeRig) look() {
	w.t.Helper()
	w.poll()
	w.must(w.wb.Look(w.t.Context()))
}

func (w *writeRig) item(id string) (trackersource.Item, []string) {
	w.t.Helper()
	ref := session.ItemRef{Project: w.p, ID: id}
	i, err := w.f.Item(w.t.Context(), ref)
	w.must(err)
	all, err := w.f.Labels(w.t.Context(), w.p)
	w.must(err)
	names := []string{}
	for _, l := range all {
		if slices.Contains(i.Labels, l.ID) {
			names = append(names, l.Name)
		}
	}
	slices.Sort(names)
	return i, names
}

// state is the status, the labels, the link count and the block writes of an item.
func (w *writeRig) state(id string) string {
	w.t.Helper()
	i, labels := w.item(id)
	links, err := w.f.Links(w.t.Context(), session.ItemRef{Project: w.p, ID: id})
	w.must(err)
	return fmt.Sprintf("%s %v links=%d blocks=%d", i.StatusOptionID, labels, len(links), w.f.blocks)
}

func TestWriteBack(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(w *writeRig)
		want string // of FAKE-1
		has  string // a part of the body
	}{
		{name: "links, label and block one time", want: "doing [session:working] links=2 blocks=1",
			run: func(w *writeRig) {
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				w.look()
				w.restart()
				w.look()
			},
			has: "- Session: Working since " + time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04") + "\n" +
				"- CI: [test #9](" + runURL + ") passed\n- PR: [o/r #5](" + prURL + ") open\n" +
				"- Open in OverSire: oversire://item/FAKE-1\n- Open (web): https://mbp.test/go/item/FAKE-1"},
		{name: "a new state changes the label and keeps the other labels", want: "doing [bug session:needs-input] links=2 blocks=2",
			run: func(w *writeRig) {
				bug, err := w.f.CreateLabel(w.t.Context(), w.p, "bug", "#000000")
				w.must(err)
				w.must(w.f.FakeTracker.Update(w.t.Context(), session.ItemRef{Project: w.p, ID: "i1"}, trackersource.ItemPatch{Labels: []string{bug}}))
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				w.session("FAKE-1", session.PhaseWaiting)
				w.look()
				w.look()
			}},
		{name: "a label that a person removes stays away", want: "doing [] links=2 blocks=1",
			run: func(w *writeRig) {
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				w.must(w.f.FakeTracker.Update(w.t.Context(), session.ItemRef{Project: w.p, ID: "i1"}, trackersource.ItemPatch{Labels: []string{}}))
				w.look()
			}},
		{name: "the block waits two minutes", want: "doing [session:done] links=2 blocks=1",
			run: func(w *writeRig) {
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				w.session("FAKE-1", session.PhaseDone)
				w.look()
			}},
		{name: "no move to review with the switch off", want: "doing [session:done] links=2 blocks=1",
			run: func(w *writeRig) { w.session("FAKE-1", session.PhaseDone); w.look() }},
		{name: "a pull request moves work to review", want: "review [session:done] links=2 blocks=1",
			run: func(w *writeRig) {
				w.switchOff(settings.Agents, "moveToReview")
				w.session("FAKE-1", session.PhaseDone)
				w.look()
				w.look()
			}},
		{name: "a finished item gets nothing", want: "done [] links=0 blocks=0",
			run: func(w *writeRig) {
				w.status("i1", "done")
				w.session("FAKE-1", session.PhaseDone)
				w.look()
			}},
		{name: "a tracker with no labels", want: "doing [] links=2 blocks=1",
			run: func(w *writeRig) {
				w.vendor.p = plain{w.f, w.f, w.f}
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
			}},
		{name: "all is there already and there is no memory", want: "doing [session:working] links=2 blocks=1",
			run: func(w *writeRig) {
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				w.must(w.lose("writeback"))
				w.restart()
				w.look()
				if w.f.writes != 1 {
					w.t.Errorf("label writes: %d", w.f.writes)
				}
			}},
		{name: "a write of the old daemon does not come again after the copy", want: "doing [] links=0 blocks=1",
			run: func(w *writeRig) {
				w.oldFile("writeback", `{"items":{"FAKE-1":{"links":["`+prURL+`","`+runURL+`"],"label":"session:working","block":"old",`+
					`"commented":true,"seen":"2026-10-01T00:00:00Z"}},"active":{},"noted":null}`)
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				if !strings.Contains(w.memory("writeback"), `"commented":true`) {
					w.t.Errorf("memory: %s", w.memory("writeback"))
				}
			}},
		{name: "a new binding, then the same one", want: "doing [] links=0 blocks=1",
			has: "- Worktree: `" + abs("/w/fake-1") + "` on mbp\n- Branch: `feat`\n- Open in OverSire: oversire://item/FAKE-1",
			run: func(w *writeRig) {
				w.look()
				w.bind("FAKE-1", "/w/fake-1")
				w.look()
				w.look()
				w.bind("FAKE-1", "/w/fake-1")
				w.look()
			}},
		{name: "a bind to another folder", want: "doing [] links=0 blocks=2", has: "- Worktree: `" + abs("/w/other") + "` on mbp",
			run: func(w *writeRig) {
				w.bind("FAKE-1", "/w/fake-1")
				w.look()
				w.bind("FAKE-1", "/w/other")
				w.look()
				w.look()
			}},
		{name: "a bind while the daemon is stopped", want: "doing [] links=0 blocks=1",
			run: func(w *writeRig) {
				w.look()
				w.now = w.now.Add(2 * time.Hour)
				w.bind("FAKE-1", "/w/fake-1")
				w.now = w.now.Add(2 * time.Hour)
				w.restart()
				w.look()
			}},
		{name: "an old binding", want: "doing [] links=0 blocks=0",
			run: func(w *writeRig) {
				w.bind("FAKE-1", "/w/fake-1")
				w.now = w.now.Add(2 * time.Hour)
				w.look()
			}},
		{name: "the block keeps the lines of a session that ended", want: "doing [session:working] links=2 blocks=1", has: "- PR: [o/r #5]",
			run: func(w *writeRig) {
				w.bind("FAKE-1", "/w/fake-1")
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
				clear(w.work)
				w.look()
				w.look()
			}},
		{name: "no ownership", want: "doing [] links=0 blocks=0",
			run: func(w *writeRig) { w.owns = false; w.session("FAKE-1", session.PhaseWorking); w.look() }},
		{name: "the write-back is off", want: "doing [] links=0 blocks=0",
			run: func(w *writeRig) {
				w.switchOff(settings.Agents, "enabled")
				w.session("FAKE-1", session.PhaseWorking)
				w.look()
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWriteRig(t)
			c.run(w)
			if got := w.state("i1"); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
			if i, _ := w.item("i1"); !strings.Contains(i.Body, c.has) {
				t.Errorf("body:\n%s\nwant a part:\n%s", i.Body, c.has)
			}
			w.eventRows()
		})
	}
}

type engine struct {
	calls int
	err   error
	input ai.AIInput
}

func (e *engine) RunAuto(_ context.Context, t ai.AITask) (ai.AIResult, error) {
	e.calls++
	e.input = t.Input
	return ai.AIResult{Text: "```json\n" + `{"done":["Fixed the door."],"files":["a.go"],"decisions":[],"questions":["Ship it?"]}` + "\n```"}, e.err
}

// The built-in tracker takes the links, the label and the review state. It has no block, so the item text stays.
func TestWriteBackBuiltin(t *testing.T) {
	w := newWriteRig(t)
	home, ref, ids := w.builtin()
	w.switchOff(settings.Agents, "moveToReview") // it is off at first: this sets it on
	w.session("APP-1", session.PhaseWorking)
	w.look()
	w.look()
	item, err := home.Item(t.Context(), ref)
	w.must(err)
	links, err := home.(trackersource.LinkManager).Links(t.Context(), ref)
	w.must(err)
	if item.StatusOptionID != ids["Needs Review"] || !slices.Equal(item.Labels, []string{"session:working"}) ||
		!slices.Equal(links, []string{prURL, runURL}) || item.Body != "The text." {
		t.Errorf("status %s, labels %v, links %v, body %q", item.StatusOptionID, item.Labels, links, item.Body)
	}
}

func TestSessionNote(t *testing.T) {
	const comment = "**Session summary** (OverSire)\n\n**Done**\n- Fixed the door.\n\n**Files**\n- a.go\n\n**Open questions**\n- Ship it?\n"
	type note struct {
		*rig
		e    *engine
		list []session.DaemonSession
		job  *automation.SessionNote
	}
	restart := func(n *note) {
		n.job = automation.NewSessionNote(n.deps(), func() []session.DaemonSession { return n.list }, n.e,
			func(context.Context, session.DaemonSession, session.HistoryBudget) (session.SessionDigest, error) {
				return session.SessionDigest{Last: []session.LastTurn{{Prompt: "Fix the door", Text: "Done."}}}, nil
			})
	}
	look := func(n *note, state session.SessionPhase) error {
		n.list = []session.DaemonSession{{ID: "s1", Key: "work:FAKE-1", State: state}}
		return n.job.Look(n.t.Context())
	}
	end := func(n *note) {
		n.must(look(n, session.PhaseWorking))
		n.must(look(n, session.PhaseDone))
	}
	off := func(section settings.Section, key string) func(n *note) {
		return func(n *note) {
			n.switchOff(section, key)
			end(n)
		}
	}
	for _, c := range []struct {
		name            string
		run             func(n *note)
		calls, comments int
	}{
		{name: "one comment", calls: 1, comments: 1, run: end},
		{name: "a session that is done at the first look", run: func(n *note) { n.must(look(n, session.PhaseDone)) }},
		{name: "a second end of the work", calls: 1, comments: 1, run: func(n *note) { end(n); end(n) }},
		{name: "a session that ends while the daemon is stopped", calls: 1, comments: 1, run: func(n *note) {
			n.must(look(n, session.PhaseWorking))
			restart(n)
			n.must(look(n, session.PhaseDone))
		}},
		{name: "the AI job is off", run: off(settings.AIJobs, "sessionSummary")},
		{name: "the write-back is off", run: off(settings.Agents, "enabled")},
		{name: "the comment is off", run: off(settings.Agents, "sessionComment")},
		{name: "the daily limit, then the next end", calls: 2, comments: 1, run: func(n *note) {
			n.e.err = ai.UnavailableError{Why: "The AI reached its limit."}
			n.must(look(n, session.PhaseWorking))
			if err := look(n, session.PhaseDone); !errors.As(err, new(ai.UnavailableError)) {
				n.t.Errorf("error: %v", err)
			}
			n.must(look(n, session.PhaseDone))
			n.e.err = nil
			end(n)
		}},
		{name: "the comment is in the tracker already", comments: 1, run: func(n *note) {
			n.must(n.f.Comment(n.t.Context(), session.ItemRef{Project: n.p, ID: "i1"}, comment))
			end(n)
		}},
		{name: "no ownership", run: func(n *note) { n.owns = false; end(n) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := &note{rig: newRig(t), e: &engine{}}
			restart(n)
			c.run(n)
			got, err := n.f.Comments(t.Context(), session.ItemRef{Project: n.p, ID: "i1"})
			n.must(err)
			if n.e.calls != c.calls || len(got) != c.comments {
				t.Fatalf("calls %d, comments %+v", n.e.calls, got)
			}
			if c.comments == 1 && got[0].Body != comment {
				t.Errorf("comment: %q", got[0].Body)
			}
			if c.calls > 0 && (n.e.input.Text != "user: Fix the door\nassistant: Done." || n.e.input.Context["key"] != "FAKE-1") {
				t.Errorf("input: %+v", n.e.input)
			}
		})
	}
}

// group is a group of daemons with fixed answers.
type group struct {
	machines []string
	answers  map[string]any // by "machine route"
}

func (g group) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "mbp"} }

func (g group) Members() []fleet.GroupMember {
	var out []fleet.GroupMember
	for _, m := range g.machines {
		out = append(out, fleet.GroupMember{Machine: m})
	}
	return out
}

func (g group) Call(_ context.Context, machine, _, route string, _, out any) error {
	answer, ok := g.answers[machine+" "+route]
	if !ok {
		return errors.New(machine + " is offline")
	}
	data, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func TestBinds(t *testing.T) {
	tree := func(path, repo, from, key string) binding.WorktreeInfo {
		// git gives a path with slashes on each system.
		return binding.WorktreeInfo{Path: filepath.ToSlash(abs(path)), Repo: repo, Branch: "feat", Ahead: 1, Guess: &binding.WorktreeGuess{Key: key, From: from}}
	}
	clean := tree("/w/a/one", "one", "cwd", "FAKE-1")
	clean.Ahead = 0
	for _, c := range []struct {
		name    string
		trees   []binding.WorktreeInfo
		offline bool
		have    string // a group that FAKE-1 has before
		owns    bool
		want    []string // "key dir machine parent"
		review  bool     // a review folder of FAKE-4 and a wrong parent of FAKE-3
		parts   bool     // the review has parts
		unix    bool     // not on Windows
	}{
		{name: "a guess from the path", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "cwd", "FAKE-1")}, want: []string{"FAKE-1 /w/a/one mbp "}},
		{name: "a group of two repos", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "prompt", "FAKE-1"), tree("/w/a/two", "two", "prompt", "FAKE-1")},
			want: []string{"FAKE-1 /w/a mbp "}},
		{name: "a guess from the branch", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "branch", "FAKE-1")}},
		{name: "a worktree with no change", trees: []binding.WorktreeInfo{clean}},
		{name: "an item with a binding", have: "/w/old", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "cwd", "FAKE-1")}, want: []string{"FAKE-1 /w/old mbp "}},
		{name: "a folder of a binding", unix: true, have: "/w/a", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "cwd", "FAKE-3")}, want: []string{"FAKE-1 /w/a mbp "}},
		{name: "an unknown key", trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "cwd", "FAKE-99")}},
		{name: "a machine that is offline", offline: true},
		{name: "no ownership", owns: true, trees: []binding.WorktreeInfo{tree("/w/a/one", "one", "cwd", "FAKE-1")}},
		{name: "a review folder and a moved item", review: true, want: []string{"FAKE-3 /w/three mbp FAKE-1", "FAKE-4 /w/four mini FAKE-1"}},
		{name: "a review with parts is no folder", review: true, parts: true, want: []string{"FAKE-3 /w/three mbp FAKE-1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.unix && runtime.GOOS == "windows" {
				t.Skip("only the home runs binds, and Windows is never the home: owned compares git paths with native paths")
			}
			r := newRig(t)
			r.owns = !c.owns
			x, binder := r.binder()
			g := group{answers: map[string]any{"mbp /v1/worktrees": binding.WorktreesPage{Worktrees: c.trees}}}
			if c.offline {
				g = group{machines: []string{"mini", "mbp"}, answers: g.answers}
			}
			if c.have != "" {
				r.bind("FAKE-1", c.have)
			}
			if c.review {
				_, err := r.f.Create(t.Context(), r.p, trackersource.ItemDraft{Title: "Four", Parent: "i1"})
				r.must(err)
				r.poll()
				r.bind("FAKE-3", "/w/three")
				wrong, _ := x.Get("FAKE-3")
				wrong.Parent = "FAKE-9"
				r.must(fleet.NewCollection[binding.WorktreeBinding](r.oplog, binding.CollectionWorktreeBindings, func() string { return "mbp" }).Put("FAKE-3", wrong))
				g.machines = []string{"mbp", "mini"}
				folder := review.ReviewSummary{Key: "FAKE-4", Kind: review.ReviewCode, Group: abs("/w/four"), Machine: "mini", Root: abs("/w")}
				if c.parts {
					folder.Parts = []review.ReviewPart{{}}
				}
				g.answers["mini /v1/reviews?kind=code"] = review.ReviewsPage{Reviews: []review.ReviewSummary{folder}}
			}
			r.must(automation.NewBinds(r.deps(), g, x, binder).Look(t.Context()))
			var got []string
			for _, b := range x.All() {
				dir := filepath.ToSlash(strings.TrimPrefix(b.Dir(), filepath.VolumeName(b.Dir())))
				got = append(got, fmt.Sprintf("%s %s %s %s", b.Key, dir, b.Machine, b.Parent))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("bindings %q, want %q", got, c.want)
			}
		})
	}
}
