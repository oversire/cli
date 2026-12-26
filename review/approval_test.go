package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// approved is a code rig with s1 waiting since before the approve, and the approve done.
func approved(t *testing.T) (*reviewtest.WS, *rig, string) {
	t.Helper()
	w, r, g := codeRig(t)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), filepath.Join(g, "app")))
	if _, err := r.Submit(context.Background(), "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove}); err != nil {
		t.Fatal(err)
	}
	return w, r, g
}

func approvalOfList(t *testing.T, r *rig) *wire.ReviewApproval {
	t.Helper()
	return list(t, r)[0].Approval
}

func TestApproveRecordsHeads(t *testing.T) {
	t.Parallel()
	w, r, g := approved(t)
	tip := w.Git(filepath.Join(g, "app"), "rev-parse", "HEAD")
	s := list(t, r)[0]
	a := s.Approval
	if a == nil || a.Round != 1 || a.Stale || a.StaleBy != "" || !a.At.Equal(r.Clock.Now()) {
		t.Fatalf("%+v", a)
	}
	if want := []wire.ReviewHead{{Repo: "app", SHA: s.Repos[0].Commits[0].SHA}}; !slices.Equal(a.Heads, want) || a.Heads[0].SHA == "" || !strings.HasPrefix(tip, a.Heads[0].SHA) {
		t.Fatalf("%+v %s", a.Heads, tip)
	}
	if row, ok := r.Row(wire.KindReviewApproved); !ok || row.ID != "review:code:APP-1:1" {
		t.Fatalf("%+v", row)
	}
}

func TestApproveRefusedWhileWorking(t *testing.T) {
	t.Parallel()
	_, r, g := codeRig(t)
	ctx := context.Background()
	cwd := filepath.Join(g, "app")
	refused := func(want int) {
		t.Helper()
		_, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove})
		if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "The agent works on APP-1. Approve when it is done.") {
			t.Fatal(err)
		}
		d, _ := r.Get(ctx, "APP-1", "", Fold{})
		if len(d.Rounds) != want || d.Summary.Approval != nil {
			t.Fatalf("%+v", d.Rounds)
		}
	}
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWorking, r.Clock.Now(), cwd))
	refused(0)
	q := reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd)
	q.Reason = wire.ReasonQuestion
	r.Book.Put(q)
	refused(0)

	// A request-changes round counts as working inside sendWait.
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd))
	r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "One."})
	if _, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictRequestChanges}); err != nil {
		t.Fatal(err)
	}
	refused(1)
	r.Clock.Add(sendWait)
	if _, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove}); err != nil {
		t.Fatal(err)
	}
}

func TestApproveRefusedOnConflict(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	w.Commit(app, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	r := newRig(t, w.Root)
	ctx := context.Background()
	if _, err := r.Ready(ctx, "APP-1", wire.ReviewReady{}); err != nil {
		t.Fatal(err)
	}
	if s := list(t, r)[0]; s.State != wire.ReviewConflict {
		t.Fatal(s.State)
	}
	_, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "APP-1 has a merge conflict. Fix it first.") {
		t.Fatal(err)
	}
	if d, _ := r.Get(ctx, "APP-1", "", Fold{}); len(d.Rounds) != 0 {
		t.Fatalf("%+v", d.Rounds)
	}
}

func TestApproveWithPendingCommentsIsAllowed(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	ctx := context.Background()
	r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "One."})
	if _, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove}); err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get(ctx, "APP-1", "", Fold{})
	if d.Comments[0].State != wire.CommentSubmitted || d.Comments[0].Round != 1 || d.Summary.Approval == nil {
		t.Fatalf("%+v", d)
	}
}

func TestSessionTurnAfterApprovalIsStale(t *testing.T) {
	t.Parallel()
	w, r, g := approved(t)
	cwd := filepath.Join(g, "app")
	r.Clock.Add(time.Minute)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWorking, r.Clock.Now(), cwd))
	s := list(t, r)[0]
	if s.State != wire.ReviewWaiting || !s.Approval.Stale || s.Approval.StaleBy != wire.ApprovalStaleWorked {
		t.Fatalf("%s %+v", s.State, s.Approval)
	}
	r.Clock.Add(time.Minute)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd))
	if a := approvalOfList(t, r); !a.Stale || a.StaleBy != wire.ApprovalStaleWorked {
		t.Fatalf("%+v", a)
	}
	// The session ends and the daemon restarts: the latch was saved.
	r.Book.Clear()
	r.Engine = r.engine(w.Root)
	if a := approvalOfList(t, r); !a.Stale || a.StaleBy != wire.ApprovalStaleWorked {
		t.Fatalf("%+v", a)
	}
}

func TestShortTurnIsLatchedByMoved(t *testing.T) {
	t.Parallel()
	_, r, g := approved(t)
	cwd := filepath.Join(g, "app")
	ctx := context.Background()
	r.Clock.Add(time.Minute)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWorking, r.Clock.Now(), cwd))
	r.moved(ctx, "s1")
	r.Clock.Add(time.Second)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd))
	if a := approvalOfList(t, r); !a.Stale || a.StaleBy != wire.ApprovalStaleWorked {
		t.Fatalf("%+v", a)
	}
}

func TestReasonChangeWhileWaitingIsNotStale(t *testing.T) {
	t.Parallel()
	_, r, g := approved(t)
	cwd := filepath.Join(g, "app")
	ctx := context.Background()
	r.Clock.Add(time.Minute)
	other := reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd)
	other.Reason = wire.ReasonInterrupted
	r.Book.Put(other)
	r.moved(ctx, "s1")
	if a := approvalOfList(t, r); a.Stale {
		t.Fatalf("%+v", a)
	}
	r.Clock.Add(time.Minute)
	q := reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd)
	q.Reason = wire.ReasonQuestion
	r.Book.Put(q)
	r.moved(ctx, "s1")
	if a := approvalOfList(t, r); a.Stale {
		t.Fatalf("%+v", a)
	}
}

func TestDaemonRestartIsNotStale(t *testing.T) {
	t.Parallel()
	w, r, g := approved(t)
	cwd := filepath.Join(g, "app")
	ctx := context.Background()
	r.Clock.Add(time.Minute)
	r.Engine = r.engine(w.Root)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd))
	r.moved(ctx, "s1")
	if a := approvalOfList(t, r); a.Stale {
		t.Fatalf("%+v", a)
	}
	r.Book.Put(reviewtest.Session("s2", wire.PhaseStarting, r.Clock.Now(), cwd))
	r.moved(ctx, "s2")
	if a := approvalOfList(t, r); a.Stale {
		t.Fatalf("%+v", a)
	}
}

func TestNewCommitAfterApprovalIsStale(t *testing.T) {
	t.Parallel()
	w, r, g := approved(t)
	w.Commit(filepath.Join(g, "app"), "More", map[string]string{"more.go": "package lib\n"})
	if a := approvalOfList(t, r); !a.Stale || a.StaleBy != wire.ApprovalStaleHeads {
		t.Fatalf("%+v", a)
	}

	w2, r2, g2 := approved(t)
	w2.Write(filepath.Join(g2, "app", "new.txt"), "x\n")
	// The list cache does not watch untracked files. A live read of the detail does.
	d, _ := r2.Get(context.Background(), "APP-1", "", Fold{})
	if a := d.Summary.Approval; !a.Stale || a.StaleBy != wire.ApprovalStaleHeads {
		t.Fatalf("%+v", a)
	}
}

func TestHandOffAfterApprovalIsStale(t *testing.T) {
	t.Parallel()
	_, r, _ := approved(t)
	r.Clock.Add(time.Minute)
	if _, err := r.Ready(context.Background(), "APP-1", wire.ReviewReady{}); err != nil {
		t.Fatal(err)
	}
	if a := approvalOfList(t, r); !a.Stale || a.StaleBy != wire.ApprovalStaleWorked {
		t.Fatalf("%+v", a)
	}
}

func TestRequestChangesEndsTheApproval(t *testing.T) {
	t.Parallel()
	_, r, _ := approved(t)
	ctx := context.Background()
	r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "One."})
	r.Clock.Add(sendWait)
	if _, err := r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictRequestChanges}); err != nil {
		t.Fatal(err)
	}
	s := list(t, r)[0]
	if s.Approval != nil || s.State != wire.ReviewWaiting {
		t.Fatalf("%s %+v", s.State, s.Approval)
	}
}

func TestUnapprove(t *testing.T) {
	t.Parallel()
	_, r, _ := approved(t)
	ctx := context.Background()
	if err := r.Unapprove(ctx, "bad key"); !kindIs(err, server.Invalid) {
		t.Fatal(err)
	}
	if err := r.Unapprove(ctx, "APP-1"); err != nil {
		t.Fatal(err)
	}
	if a := approvalOfList(t, r); a != nil {
		t.Fatalf("%+v", a)
	}
	d, _ := r.Get(ctx, "APP-1", "", Fold{})
	if len(d.Rounds) != 1 || d.Rounds[0].Verdict != wire.VerdictApprove {
		t.Fatalf("%+v", d.Rounds)
	}
	row, ok := r.Row(wire.KindReviewUnapproved)
	if !ok || row.ID != "review:code:APP-1:1:unapprove" || row.ActorType != wire.ActorHuman || string(row.Payload) != `{"kind":"code","round":1}` {
		t.Fatalf("%+v", row)
	}
	if err := r.Unapprove(ctx, "APP-1"); !kindIs(err, server.NotFound) || !strings.Contains(err.Error(), "APP-1 has no approval.") {
		t.Fatal(err)
	}
	if err := r.Unapprove(ctx, "APP-9"); !kindIs(err, server.NotFound) {
		t.Fatal(err)
	}
}

func TestUnapproveStaleAndMerged(t *testing.T) {
	t.Parallel()
	w, r, g := approved(t)
	w.Commit(filepath.Join(g, "app"), "More", map[string]string{"more.go": "package lib\n"})
	if a := approvalOfList(t, r); !a.Stale {
		t.Fatalf("%+v", a)
	}
	if err := r.Unapprove(context.Background(), "APP-1"); err != nil {
		t.Fatal(err)
	}

	c := mergeApp(t, true, false)
	if err := c.r.Unapprove(context.Background(), "APP-1"); !kindIs(err, server.Conflict) {
		t.Fatal(err)
	}
}

func TestSessionMoveNotifies(t *testing.T) {
	t.Parallel()
	_, r, g := approved(t)
	cwd := filepath.Join(g, "app")
	ctx := context.Background()
	changed := func() int {
		n := 0
		for _, e := range r.eventNames() {
			if e == wire.EventReviewChanged {
				n++
			}
		}
		return n
	}
	before := changed()
	r.Clock.Add(time.Minute)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWorking, r.Clock.Now(), cwd))
	r.moved(ctx, "s1")
	if n := changed(); n != before+1 {
		t.Fatal(n, before)
	}
	r.moved(ctx, "s1")
	if n := changed(); n != before+1 {
		t.Fatal("a move with no change notifies", n)
	}
	r.Clock.Add(time.Minute)
	r.Book.Put(reviewtest.Session("s1", wire.PhaseWaiting, r.Clock.Now(), cwd))
	r.moved(ctx, "s1")
	if n := changed(); n != before+2 {
		t.Fatal(n, before)
	}
}

func TestMovedFindsSessionByStartKey(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	ctx := context.Background()
	s := reviewtest.Session("k1", wire.PhaseWorking, r.Clock.Now(), os.TempDir())
	s.Key = "work:APP-1"
	r.Book.Put(s)
	r.moved(ctx, "k1")
	if ev := r.events; len(ev) != 1 || ev[0].Key != "APP-1" || ev[0].Kind != wire.ReviewCode {
		t.Fatalf("%+v", ev)
	}
}
