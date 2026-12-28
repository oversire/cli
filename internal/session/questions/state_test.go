package questions

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
)

const (
	other = "tab2:leaf2" // a second Orca pane
	cli   = "cli:abc"
	asked = "Added the line.\n\nShall I go on?"
)

func openDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// daemon is one life of the daemon on db: it loads, then does in, then runs and stops. The stop saves.
func daemon(t *testing.T, db *store.DB, in func(*rig)) *rig {
	t.Helper()
	r := newRig(t)
	k := readKeys(t)
	r.files.file = filepath.Join(screensDir, k.Transcript)
	r.screen.show(true, frame(t, 0))
	if err := r.book.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := r.ch.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if in != nil {
		in(r)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.ch.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.book.Save(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	return r
}

// put puts a session into the book, with a patch of a hook.
func (r *rig) put(id string, runtime string, state session.SessionPhase, message string) {
	p := session.Patch{ID: id, Source: session.FromHook, At: t0, Runtime: &runtime, Harness: ptr("claude"),
		Cwd: ptr("/w"), State: &state, LastMessage: &message}
	if runtime == agent.RuntimeOrca {
		p.Terminal = ptr(term)
	}
	r.book.Apply(p)
}

func TestQuestionsLiveThroughARestart(t *testing.T) {
	db, k := openDB(t), readKeys(t)
	var permission string
	first := daemon(t, db, func(r *rig) {
		r.session(session.PhaseWaiting, "AskUserQuestion", "")
		r.ch.Check(t.Context(), pane)
		r.put(other, agent.RuntimeOrca, session.PhaseDone, asked)
		r.ch.Check(t.Context(), other)
		r.put(cli, agent.RuntimeCLI, session.PhaseWaiting, "")
		r.ch.OnHook(hooks.Event{Name: "PermissionRequest", Session: cli, At: t0,
			Payload: []byte(`{"tool_name":"Bash","tool_input":{"command":"make push"},"tool_use_id":"toolu_1"}`)})
		permission = "form:toolu_1"
		if !r.ch.Dismiss(permission) {
			t.Fatalf("no permission question: %+v", r.ch.Open())
		}
	})
	want := first.ch.Recent()
	form, turn := "form:"+flowTool, fmt.Sprintf("turn:%s:%d", other, t0.UnixMilli())
	ids := func(views []session.QuestionView) (out []string) {
		for _, v := range views {
			out = append(out, v.ID)
		}
		slices.Sort(out)
		return out
	}
	if got := ids(want); !reflect.DeepEqual(got, []string{form, permission, turn}) {
		t.Fatalf("open: %v", got)
	}

	again := daemon(t, db, nil)
	if got := again.ch.Recent(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a restart:\n%+v\nwant\n%+v", got, want)
	}

	daemon(t, db, func(r *rig) {
		var frames [][]string
		for i := 0; i <= 10; i++ {
			frames = append(frames, frame(t, i))
		}
		r.screen.show(true, frames...)
		res, err := r.ch.Answer(t.Context(), form, session.QuestionAnswer{ID: form, Items: k.Answer})
		if err != nil || res.Result != session.AnswerSent || !reflect.DeepEqual(r.screen.sent(), k.Sends) {
			t.Fatalf("form: %+v %v, sends %q", res, err, r.screen.sent())
		}
		res, err = r.ch.Answer(t.Context(), turn, session.QuestionAnswer{ID: turn,
			Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes, go on."}}})
		if sent := r.screen.sent(); err != nil || res.Result != session.AnswerSent || sent[len(sent)-1] != "Yes, go on." {
			t.Fatalf("turn: %+v %v, sends %q", res, err, sent)
		}
		// The answered screen is gone, and the sessions work.
		r.session(session.PhaseWorking, "", "")
		r.put(other, agent.RuntimeOrca, session.PhaseWorking, "")
	})

	last := daemon(t, db, nil).ch.Recent()
	if len(last) != 1 || last[0].ID != permission || !last[0].Dismissed {
		t.Fatalf("after the answers: %+v", last)
	}
}

// A question of a session that ended or went on while the daemon was off goes away.
func TestKeptQuestionOfAnOldPauseGoesAway(t *testing.T) {
	turn := func(at int64) string { return fmt.Sprintf("turn:%s:%d", other, at) }
	end := func(id string) func(*rig) {
		return func(r *rig) { r.book.Apply(session.Patch{ID: id, Source: session.FromHook, At: at(1), End: true}) }
	}
	cases := []struct {
		name    string
		session string
		runtime string
		while   func(*rig) // the daemon was off: the spool replay or the first poll of Orca
		open    []string
	}{
		{"the session works again", other, agent.RuntimeOrca, func(r *rig) {
			r.book.Apply(session.Patch{ID: other, Source: session.FromHook, At: at(1), State: ptr(session.PhaseWorking)})
		}, nil},
		{"the CLI session ended", cli, agent.RuntimeCLI, end(cli), nil},
		{"the Orca pane went away", other, agent.RuntimeOrca, end(other), nil},
		{"a new turn asks the same", other, agent.RuntimeOrca, func(r *rig) {
			r.book.Apply(session.Patch{ID: other, Source: session.FromHook, At: at(1), State: ptr(session.PhaseWorking)})
			r.book.Apply(session.Patch{ID: other, Source: session.FromHook, At: at(2), State: ptr(session.PhaseDone)})
		}, []string{turn(at(2).UnixMilli())}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			daemon(t, db, func(r *rig) {
				r.put(c.session, c.runtime, session.PhaseDone, asked)
				r.ch.Check(t.Context(), c.session)
				if len(r.ch.Open()) != 1 {
					t.Fatalf("open: %+v", r.ch.Open())
				}
			})
			r := daemon(t, db, c.while)
			var got []string
			for _, q := range r.ch.Open() {
				got = append(got, q.ID)
			}
			if !reflect.DeepEqual(got, c.open) {
				t.Fatalf("open %v, want %v", got, c.open)
			}
			// The event of a closed question has no question id.
			closed := fmt.Sprintf("daemon-mbp-%s-question-%d", c.session, t0.UnixNano())
			if !slices.ContainsFunc(r.log.ids(), func(id string) bool { return id == closed }) {
				t.Fatalf("events %v, want %s", r.log.ids(), closed)
			}
			if last := daemon(t, db, nil).ch.Open(); len(last) != len(c.open) {
				t.Fatalf("after the next restart: %+v", last)
			}
		})
	}
}

func (e *events) ids() (out []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.all {
		out = append(out, ev.ID)
	}
	return out
}
