package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// journey builds event rows. ago is the time before the clock of the board.
type journey struct {
	now  time.Time
	rows []wire.Event
}

func (j *journey) add(ago time.Duration, kind, item string, actor wire.ActorType, summary, payload string) *wire.Event {
	n := len(j.rows) + 1
	j.rows = append(j.rows, wire.Event{Seq: int64(n), EventDraft: wire.EventDraft{ID: "s" + strconv.Itoa(n), At: j.now.Add(-ago),
		Kind: kind, Item: item, ActorType: actor, Actor: "who", Session: "ses", Summary: summary, Payload: json.RawMessage(payload)}})
	return &j.rows[n-1]
}

type fakeAI struct {
	reply string
	err   error
	got   []wire.AITask
}

func (f *fakeAI) Run(_ context.Context, t wire.AITask) (wire.AIResult, error) {
	f.got = append(f.got, t)
	return wire.AIResult{Text: f.reply}, f.err
}

type catchRig struct {
	*rig
	ups       *work.CatchUps
	journey   journey
	ai        fakeAI
	notPushed []wire.NotPushed
}

// newCatchRig gives FAKE-2 the sub-items FAKE-3 (open), FAKE-20 and FAKE-21 (both closed).
func newCatchRig(t *testing.T) *catchRig {
	t.Helper()
	r := &catchRig{rig: newRig(t, nil)}
	projects, err := r.f.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []provider.Item{{ID: "i20", Key: "FAKE-20", Title: "Events table"}, {ID: "i21", Key: "FAKE-21", Title: "Docs"}} {
		i.ParentID, i.StatusOptionID = "i2", "done"
		r.board.ShowItem(projects[0].Ref, i)
	}
	r.journey.now = r.at
	r.ups = work.NewCatchUps(r.board, work.CatchUpDeps{
		Rows: func(_ context.Context, q wire.EventQuery) (wire.EventPage, error) {
			return wire.EventPage{Events: r.journey.rows}, nil
		},
		NotPushed: func(context.Context) []wire.NotPushed { return r.notPushed },
		Status:    func(string) *wire.CatchStatus { return nil },
		AI:        &r.ai,
		Outputs:   ai.NewOutputs(fleet.NewCollection[wire.AIOutput](r.store, "ai-outputs", device), func() time.Time { return r.at }),
	})
	return r
}

func (r *catchRig) get() wire.CatchUp {
	r.t.Helper()
	got, err := r.ups.CatchUp(r.t.Context(), "fake-2")
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// look sets the last look of the user at ago before the clock of the board.
func (r *catchRig) look(ago time.Duration) {
	r.t.Helper()
	at := r.at
	r.at = at.Add(-ago)
	if err := r.ups.Seen(r.t.Context(), "FAKE-2", event.Actor{Type: wire.ActorHuman, Via: "web"}); err != nil {
		r.t.Fatal(err)
	}
	r.at = at
}

const hour = time.Hour

// shipped: FAKE-3 merged and released, FAKE-20 waits for review round 2 after your look, then CI failed and passed.
func shipped(j *journey) {
	j.add(100*hour, "review.approved", "FAKE-3", wire.ActorHuman, "Approved 3", `{"kind":"code"}`)
	j.add(99*hour, "pr.merged", "FAKE-3", wire.ActorProvider, "cli#88 merged", `{}`)
	j.add(98*hour, "release.published", "FAKE-2", wire.ActorProvider, "v0.14.0", `{"tag":"v0.14.0","items":["fake-3"]}`)
	j.add(30*hour, "question.answered", "FAKE-20", wire.ActorHuman, "SQLite", `{"question":"One store."}`)
	j.add(29*hour, "review.ready", "FAKE-20", wire.ActorAgent, "Review of 20 is ready", `{"kind":"code","round":1}`)
	j.add(28*hour, "review.submitted", "FAKE-20", wire.ActorHuman, "Keep the comments in SQLite.", `{"kind":"code"}`)
	// Your last look is here.
	j.add(10*hour, "git.commit", "FAKE-20", wire.ActorAgent, "Keep the comments", `{}`)
	j.add(9*hour, "ci.completed", "FAKE-20", wire.ActorProvider, "cli test #1 failed: TestMerge", `{"conclusion":"failure","failed":[{}]}`)
	j.add(8*hour, "git.commit", "FAKE-20", wire.ActorAgent, "Fix the merge", `{}`)
	j.add(7*hour, "ci.completed", "FAKE-20", wire.ActorProvider, "cli test #2 passed", `{"conclusion":"success"}`)
	j.add(6*hour, "review.ready", "FAKE-20", wire.ActorAgent, "Review of 20 is ready, round 2", `{"kind":"code","round":2}`)
	j.add(5*hour, "release.published", "FAKE-2", wire.ActorProvider, "cli v0.9.2", `{"tag":"cli v0.9.2","items":["FAKE-20"]}`)
}

func TestCatchUp(t *testing.T) {
	works := func(j *journey) {
		j.add(2*hour, "review.submitted", "FAKE-20", wire.ActorHuman, "Rename the table.", `{}`)
		j.add(hour, "turn.started", "FAKE-20", wire.ActorAgent, "Turn 6", `{"turn":6}`)
	}
	for _, tc := range []struct {
		name      string
		rows      func(*journey)
		look      time.Duration // 0: no look
		notPushed []wire.NotPushed
		now       string // mark, key, action and text
		board     []string
		pending   []string
		lines     []wire.CatchMark
		counts    wire.CatchCounts
		folded    bool
		words     string
		decided   []string
	}{
		{name: "your review waits", rows: shipped, look: 20 * hour,
			notPushed: []wire.NotPushed{{Repo: "cli", Base: "main", Ahead: 2, Items: []string{"fake-20"}},
				{Repo: "docs", Base: "main", Ahead: 4}},
			now: "yours FAKE-20 reviewCode Your turn: 20: code review round 2 · not merged",
			board: []string{"FAKE-20 yours code review round 2 · not merged [cli v0.9.2]", "FAKE-21 merged done []",
				"FAKE-3 merged merged Sun [v0.14.0]"},
			pending: []string{"review Review 20, code review round 2.", "notPushed Not pushed: cli main +2"},
			lines:   []wire.CatchMark{wire.CatchFailed, wire.CatchYours, wire.CatchRelease},
			counts:  wire.CatchCounts{Commits: 2, CIFails: 1, CIFixed: 1, Releases: 1},
			words:   "Keep the comments in SQLite.", decided: []string{"Approved 3", "SQLite"}},
		{name: "an agent works and nothing is new", rows: works, look: time.Minute,
			now:    "works FAKE-20  Agent works on 20 · turn 6",
			board:  []string{"FAKE-20 works agent works · turn 6 []", "FAKE-21 merged done []", "FAKE-3 todo no events []"},
			folded: true, words: "Rename the table."},
		{name: "a question and no look", look: 0,
			rows: func(j *journey) {
				j.add(hour, "wait.started", "FAKE-3", wire.ActorAgent, "Which port?", `{"reason":"question"}`)
			},
			now:     "yours FAKE-3 answer Your turn: 3: waits for your question",
			board:   []string{"FAKE-20 merged done []", "FAKE-21 merged done []", "FAKE-3 yours waits for your question []"},
			pending: []string{"question Answer 3: waits for your question."}},
		{name: "a failed CI", look: 0,
			rows: func(j *journey) {
				j.add(hour, "ci.completed", "", wire.ActorProvider, "cli test #1 failed: TestMerge", `{"conclusion":"failure","failed":[{}]}`)
			},
			now:   "failed FAKE-2  FAKE-2: CI failed: TestMerge",
			board: []string{"FAKE-20 merged done []", "FAKE-21 merged done []", "FAKE-3 todo no events []"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCatchRig(t)
			r.notPushed = tc.notPushed
			if tc.look > 0 {
				r.look(tc.look)
			}
			tc.rows(&r.journey)
			got := r.get()
			var board, pending, decided []string
			var lines []wire.CatchMark
			for _, b := range got.Board {
				board = append(board, b.Key+" "+string(b.Mark)+" "+b.Note+" ["+strings.Join(b.Ships, ",")+"]")
			}
			slices.Sort(board)
			for _, p := range got.Pending {
				pending = append(pending, string(p.Kind)+" "+p.Text)
			}
			for _, l := range got.Lines {
				lines = append(lines, l.Mark)
			}
			for _, d := range got.Decided {
				decided = append(decided, d.Text)
			}
			var line, words string
			if n := got.Now; n != nil {
				line = string(n.Mark) + " " + n.Key + " " + string(n.Action) + " " + n.Text
			}
			if got.LastWords != nil {
				words = got.LastWords.Text
			}
			if line != tc.now || got.Folded != tc.folded || got.Counts != tc.counts || words != tc.words {
				t.Errorf("now %q, folded %v, counts %+v, words %q", line, got.Folded, got.Counts, words)
			}
			for _, c := range [][2][]string{{board, tc.board}, {pending, tc.pending}, {decided, tc.decided}} {
				if !slices.Equal(c[0], c[1]) {
					t.Errorf("got %q\nwant %q", c[0], c[1])
				}
			}
			if !slices.Equal(lines, tc.lines) {
				t.Errorf("lines %q, want %q", lines, tc.lines)
			}
		})
	}
}

func TestSeen(t *testing.T) {
	r := newCatchRig(t)
	r.look(0)
	r.writer.Flush(t.Context())
	if n := len(r.rows.got); n != 1 || r.rows.got[0].Kind != "item.viewed" || r.rows.got[0].Item != "FAKE-2" {
		t.Fatalf("rows %+v", r.rows.got)
	}
	mark, _, err := fleet.NewCollection[wire.ReadMark](r.store, wire.CollectionReadMarks, device).Get("FAKE-2")
	if err != nil || mark.LookedAt == nil || !mark.LookedAt.Equal(r.at) {
		t.Fatalf("mark %+v, %v", mark, err)
	}
	if _, err := r.ups.CatchUp(t.Context(), "FAKE-99"); !app.NotFound.Of(err) {
		t.Fatalf("err %v", err)
	}
}

func TestRecap(t *testing.T) {
	r := newCatchRig(t)
	ctx := t.Context()
	if err := r.ups.Recap(ctx, "FAKE-2"); !app.Conflict.Of(err) {
		t.Fatalf("with no look: %v", err)
	}
	r.look(20 * hour)
	shipped(&r.journey)
	r.journey.add(4*hour, "prompt.submitted", "FAKE-20", wire.ActorHuman, "my secret prompt", `{}`).Private = true

	for _, tc := range []struct {
		name string
		err  error
		text string
		want app.Kind
	}{
		{name: "no engine", err: ai.ErrNotConfigured, want: app.Conflict},
		{name: "the engine fails", err: errors.New("No answer."), want: app.Unavailable},
		{name: "no JSON", text: "not json", want: app.Unavailable},
	} {
		r.ai.err, r.ai.reply = tc.err, tc.text
		if err := r.ups.Recap(ctx, "FAKE-2"); !tc.want.Of(err) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}

	long := "This is a sentence that ends here. " + strings.Repeat("word ", 30)
	r.ai.err = nil
	r.ai.reply = "```json\n" + `{"lines":[{"text":"CI failed, then passed.","ids":["s8"]},{"text":"Made up.","ids":["nope"]},{"text":"No ids."},
		{"text":"` + long + `","ids":["s9"]}],
		"decided":[{"text":"SQLite","reason":"One store.","ids":["nope","s7"]}],
		"choices":[{"text":"Comments stay in SQLite.","ids":["s7"]},{"text":"Bad","ids":[]}]}` + "\n```"
	for range 2 { // the second call reads no AI: the rows are the same
		if err := r.ups.Recap(ctx, "fake-2"); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.ai.got) != 4 {
		t.Fatalf("calls %d", len(r.ai.got))
	}
	in := r.ai.got[3].Input
	if !strings.Contains(in.Text, "(private)") || strings.Contains(in.Text, "secret") || !strings.HasPrefix(in.Text, "[s7] ") ||
		in.Context["key"] != "FAKE-2" {
		t.Fatalf("input %+v", in)
	}
	got := r.get()
	lines := got.Recap.Lines
	if len(lines) != 2 || lines[0].Text != "CI failed, then passed." || lines[1].Text != "This is a sentence that ends here. "+
		strings.TrimSuffix(strings.Repeat("word ", 20), " ")+"…" || len(got.Recap.Decided) != 1 ||
		!slices.Equal(got.Recap.Decided[0].IDs, []string{"s7"}) {
		t.Fatalf("recap %+v", got.Recap)
	}
	choice := got.Pending[len(got.Pending)-1]
	if choice.Kind != wire.CatchPendingChoice || choice.Key != "FAKE-20" || choice.Text != "Comments stay in SQLite." || choice.Event != "s7" {
		t.Fatalf("choice %+v", choice)
	}
	if err := r.ups.Confirm(r.t.Context(), "FAKE-2", "other"); !app.NotFound.Of(err) {
		t.Fatalf("err %v", err)
	}
	if err := r.ups.Confirm(r.t.Context(), "FAKE-2", choice.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.get(); got.Recap == nil || slices.ContainsFunc(got.Pending, func(p wire.CatchPending) bool { return p.ID != "" }) {
		t.Fatalf("after confirm %+v", got.Pending)
	}

	r.journey.add(hour, "git.commit", "FAKE-20", wire.ActorAgent, "One more", `{}`)
	if got := r.get(); got.Recap != nil {
		t.Fatalf("new rows make the recap old: %+v", got.Recap)
	}
}
