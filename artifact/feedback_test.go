package artifact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/wire"
)

// TestFeedbackMessageFormat: the message of a batch has the header, the note, each comment with the line of its
// place, and the two commands (testdata/feedback-b7.txt). The version of --addressed is the one after the latest.
// One comment is singular, and no note gives no note line.
func TestFeedbackMessageFormat(t *testing.T) {
	rec := Record{ID: "onboarding-flow-7k2q", Versions: []wire.ArtifactVersion{{N: 4}}}
	list := []artifacts.Comment{
		{ID: "c1", Anchor: artifacts.Anchor{Board: "phone", Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Text: "Get started"}},
			Text: "Make this full width on the phone board too."},
		{ID: "c2", Anchor: artifacts.Anchor{Board: "phone", Quote: "Ship faster", Element: &artifacts.ElementAnchor{Tag: "h1", Text: "Hero heading"}},
			Text: "Shorten this to one line."},
		{ID: "c3", Anchor: artifacts.Anchor{Board: "desktop", Block: "pricing card"}, Text: "Add the price under the title."},
	}
	b := artifacts.Batch{ID: "b7", ArtifactID: rec.ID, Version: 4, Note: "Please look at the phone board first.", Author: "fritz"}
	want, err := os.ReadFile("testdata/feedback-b7.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := feedbackMessage(rec, b, list); got != string(want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := feedbackMessage(rec, artifacts.Batch{ID: "b8", Version: 4, Author: "fritz"}, list[:1]); !strings.HasPrefix(got,
		"Feedback b8 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\nc1 element board phone button \"Get started\" [data-oid=cta]\n") {
		t.Fatalf("one comment and no note:\n%s", got)
	}
	for line, a := range map[string]artifacts.Anchor{
		"element board welcome button \"Get started\" [data-oid=cta]": {Board: "welcome", Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Text: "Get started"}},
		"element button [data-oid=cta]":                               {Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button"}},
		"element img":                                                 {Element: &artifacts.ElementAnchor{Tag: "img"}},
		"block pricing":                                               {Block: "pricing"},
		"board desktop":                                               {Board: "desktop"},
		"text in steps \"Three steps\"":                               {Block: "steps", Quote: "Three steps"},
		"text p \"Intro\"":                                            {Quote: "Intro", Element: &artifacts.ElementAnchor{Tag: "p"}},
	} {
		if got := anchorLine(a); got != line {
			t.Errorf("anchor %+v gave %q, want %q", a, got, line)
		}
	}
}

// TestFeedbackMessageCaps: a message has 20 comments at most, then the count of the rest. A long note and a long
// comment text are cut at 400 characters. A message of long comments stays under the cap.
func TestFeedbackMessageCaps(t *testing.T) {
	rec := Record{ID: "ui-preview-7k2q"}
	b := artifacts.Batch{ID: "b7", Version: 1, Author: "fritz", Note: strings.Repeat("n", 500)}
	list := make([]artifacts.Comment, 30)
	for i := range list {
		list[i] = artifacts.Comment{ID: fmt.Sprintf("c%d", i+1), Anchor: cta, Text: "Short."}
	}
	got := feedbackMessage(rec, b, list)
	if n := strings.Count(got, "\nc"); n != 20 || strings.Contains(got, strings.Repeat("n", 401)) || !strings.HasSuffix(got,
		"… and 10 more: oversire artifact feedback show b7\nCrops: oversire artifact feedback show b7 --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v1]") {
		t.Fatalf("%d comments:\n%s", n, got)
	}
	long := strings.Repeat("é", 500)
	list[0].Text = long
	for i := 1; i < len(list); i++ {
		list[i].Text = strings.Repeat("y", 400)
		list[i].Anchor = artifacts.Anchor{Board: strings.Repeat("b", 200), Block: strings.Repeat("k", 200)}
	}
	if got = feedbackMessage(rec, b, list); strings.Contains(got, long) || !strings.Contains(got, strings.Repeat("é", 399)+"…") ||
		len(got) > maxFeedbackMessage || !strings.Contains(got, "… and ") {
		t.Fatalf("len %d:\n%s", len(got), got)
	}
}

// submit writes a pending comment on v1 of the artifact id and submits it as one batch.
func submit(t *testing.T, e *env, id string) artifacts.Batch {
	t.Helper()
	writeComment(t, e.comments, id, "Move this.")
	b, err := e.comments.Submit(context.Background(), id, artifacts.CommentSubmitArgs{Version: 1}, human)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// linkTo links the artifact ui-preview to the session of the book.
func linkTo(t *testing.T, e *env, session string) {
	t.Helper()
	if _, err := e.svc.setLink(context.Background(), "ui-preview", wire.ArtifactSessionSet{Session: session}, you, "set"); err != nil {
		t.Fatal(err)
	}
}

// delivery reads the delivery of the batch id.
func delivery(t *testing.T, e *env, id string) wire.ArtifactDelivery {
	t.Helper()
	d, err := e.comments.Delivery(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// delivered tells if the batch id is delivered.
func delivered(e *env, id string) func() bool {
	return func() bool { return delivery(e.t, e, id).State == wire.ArtifactDeliveryDone }
}

// TestSubmittedRuntimeSends: a submit with a link to an Orca pane sends the message to that session at once. The
// batch is delivered with the path runtime, and one row says so. The row has the count only.
func TestSubmittedRuntimeSends(t *testing.T) {
	e := newEnv(t, 0)
	at := linkT0
	e.clock(&at)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", wire.RuntimeOrca, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	submit(t, e, rec.ID)
	got := e.texts(1)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Feedback b1 on artifact "+rec.ID+", v1 (1 comment, from you).\n") || !strings.Contains(got[0], "Move this.") ||
		!strings.HasSuffix(got[0], "Answer: oversire artifact comment reply <c> \"<text>\" [--addressed v2]") {
		t.Fatalf("text %q", got)
	}
	await(t, delivered(e, "b1"))
	if d := delivery(t, e, "b1"); d.Path != wire.ArtifactPathRuntime || d.Session != "pane-1" || d.At == nil || !d.At.Equal(at) {
		t.Fatalf("delivery %+v", d)
	}
	e.sender.mu.Lock()
	ses := e.sender.sent[0].session
	e.sender.mu.Unlock()
	if ses.ID != "pane-1" {
		t.Fatalf("the text went to %q", ses.ID)
	}
	rows := e.events.of(wire.KindArtifactFeedbackDelivered)
	if len(rows) != 1 || rows[0].ID != "artifact:"+rec.ID+":feedback.delivered:b1" || rows[0].ActorType != wire.ActorSystem || rows[0].Actor != "daemon" ||
		rows[0].Via != "runtime" || rows[0].Session != "pane-1" || rows[0].Item != "ACME-142" ||
		rows[0].Summary != "Delivered feedback b1 on ui-preview v1 (1 comment) by runtime send" ||
		string(rows[0].Payload) != `{"batch":"b1","count":1,"id":"`+rec.ID+`","name":"ui-preview","path":"runtime","version":1}` {
		t.Fatalf("rows %+v", rows)
	}
}

// TestSubmittedReturnsAtOnce: the send of a session can block. BatchSubmitted runs in the request of the browser, so
// it returns before the send ends.
func TestSubmittedReturnsAtOnce(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", wire.RuntimeOrca, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	release := make(chan struct{})
	e.sender.deliver = func(context.Context, wire.DaemonSession, string) error {
		<-release
		return nil
	}
	b := submit(t, e, rec.ID)
	e.texts(1)
	if d := delivery(t, e, b.ID); d.State != wire.ArtifactDeliverySending {
		t.Fatalf("the send did not start: %+v", d)
	}
	close(release)
	await(t, delivered(e, b.ID))
}

// TestSubmittedRoutesByTheLink: a submit sends the batch to a linked session that takes typed text, also in a turn.
// Else the batch stays queued, and its label says who takes it.
func TestSubmittedRoutesByTheLink(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runtime string
		state   wire.SessionPhase
		link    string // the book id of the link; "" links none
		ends    bool   // the linked session ends before the submit
		sent    int
		label   string
	}{
		{"orca pane at rest", wire.RuntimeOrca, wire.PhaseDone, "pane-1", false, 1, ""},
		{"visor session in a turn", wire.RuntimeOversire, wire.PhaseWorking, "v-1", false, 1, ""},
		{"terminal session", wire.RuntimeCLI, wire.PhaseDone, "cli:h1", false, 0, "Queued: goes in at the next turn"},
		{"no link", wire.RuntimeOrca, wire.PhaseDone, "", false, 0, "Waiting: no linked session"},
		{"ended session", wire.RuntimeOrca, wire.PhaseDone, "pane-1", true, 0, "Waiting: the session ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := putPage(t, e, "ui-preview")
			e.bookSession("pane-1", wire.RuntimeOrca, "claude", "orca", wire.PhaseDone, wire.ReasonTurnEnd, 0)
			e.bookSession("v-1", wire.RuntimeOversire, "claude", "visor", wire.PhaseWorking, "", 0)
			e.bookSession("cli:h1", wire.RuntimeCLI, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
			if tc.link != "" {
				linkTo(t, e, tc.link)
			}
			if tc.ends {
				e.endSession(tc.link)
			}
			submit(t, e, rec.ID)
			if tc.sent == 0 {
				time.Sleep(100 * time.Millisecond)
			}
			texts := e.texts(tc.sent)
			d := delivery(t, e, "b1")
			if len(texts) != tc.sent {
				t.Fatalf("texts %q delivery %+v", texts, d)
			}
			if tc.sent == 1 {
				await(t, delivered(e, "b1"))
				return
			}
			out, err := e.svc.Comments("ui-preview", "", 0)
			if d.State != wire.ArtifactDeliveryQueued || err != nil || len(out.Batches) != 1 || out.Batches[0].Delivery == nil || out.Batches[0].Delivery.Label != tc.label ||
				out.Batches[0].Delivery.State != artifacts.DeliveryQueued {
				t.Fatalf("delivery %+v batches %+v %v", d, out.Batches, err)
			}
		})
	}
}

// TestRuntimeFailRetries: a failed send keeps the batch queued with the error. A tick before 30 s sends nothing. The
// tick after 30 s sends again, and delivers.
func TestRuntimeFailRetries(t *testing.T) {
	e := newEnv(t, 0)
	at := linkT0
	e.clock(&at)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", wire.RuntimeOrca, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	calls := 0
	e.sender.deliver = func(context.Context, wire.DaemonSession, string) error {
		calls++
		if calls == 1 {
			return errors.New("boom")
		}
		return nil
	}
	submit(t, e, rec.ID)
	await(t, func() bool { return delivery(t, e, "b1").Error == "boom" })
	if d := delivery(t, e, "b1"); d.State != wire.ArtifactDeliveryQueued || d.Path != "" {
		t.Fatalf("after the failure %+v", d)
	}
	e.svc.feedback.kick(context.Background())
	if len(e.texts(0)) != 1 {
		t.Fatal("a tick before 30 s sent the batch again")
	}
	at = at.Add(retryFor)
	e.svc.feedback.kick(context.Background())
	e.texts(2)
	await(t, delivered(e, "b1"))
}

// TestQueuedSendsWhenLinkTurnsLive: a link to a terminal session keeps the batch queued. A new link to an Orca pane
// makes the next tick send the batch.
func TestQueuedSendsWhenLinkTurnsLive(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", wire.RuntimeOrca, "claude", "orca", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	e.bookSession("cli:h1", wire.RuntimeCLI, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:h1")
	submit(t, e, rec.ID)
	time.Sleep(100 * time.Millisecond)
	if len(e.texts(0)) != 0 {
		t.Fatal("the terminal session got the text")
	}
	linkTo(t, e, "pane-1")
	e.svc.feedback.kick(context.Background())
	e.texts(1)
	await(t, delivered(e, "b1"))
}

// TestTake: a hook call takes the oldest queued batch of an artifact linked to its session. A call of another
// session takes nothing. The link can name the harness session id only. Stop and a prompt deliver at once.
func TestTake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		link  func(t *testing.T, e *env, id string)
		call  hooks.FeedCall
		taken bool
		path  string
	}{
		{"another session", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			hooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:other", HarnessSession: "other"}, false, ""},
		{"stop", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			hooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:h1", HarnessSession: "h1"}, true, wire.ArtifactPathStop},
		{"prompt", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			hooks.FeedCall{Harness: "claude", Event: "UserPromptSubmit", Session: "cli:h1", HarnessSession: "h1"}, true, wire.ArtifactPathPrompt},
		{"harness session id only", func(t *testing.T, e *env, id string) {
			rec, _ := e.svc.book.Get(id)
			rec.Session = &SessionLink{HarnessSession: "h1", Harness: "claude", By: "claude", Cause: "put"}
			if err := e.svc.book.Put(rec); err != nil {
				t.Fatal(err)
			}
		}, hooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:h1", HarnessSession: "h1"}, true, wire.ArtifactPathStop},
		{"opencode plugin", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:oc") },
			hooks.FeedCall{Harness: "opencode", Event: hooks.FeedbackPending, Session: "cli:oc", HarnessSession: "oc", Confirm: true}, true, wire.ArtifactPathPlugin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := putPage(t, e, "ui-preview")
			e.bookSession("cli:h1", wire.RuntimeCLI, "claude", "h1", wire.PhaseDone, wire.ReasonTurnEnd, 0)
			e.bookSession("cli:oc", wire.RuntimeCLI, "opencode", "oc", wire.PhaseDone, wire.ReasonTurnEnd, 0)
			tc.link(t, e, rec.ID)
			b := submit(t, e, rec.ID)
			time.Sleep(50 * time.Millisecond)
			it, ok := e.svc.feedback.Take(context.Background(), tc.call)
			d := delivery(t, e, b.ID)
			if ok != tc.taken || ok && (!strings.HasPrefix(it.Text, "Feedback b1 on artifact "+rec.ID+",") || it.Batch != "b1" || d.Path != tc.path) {
				t.Fatalf("taken %v item %+v delivery %+v", ok, it, d)
			}
			// The plugin keeps the batch as sending until its confirm. A Claude hook delivers at once.
			want := wire.ArtifactDeliveryQueued
			if tc.taken {
				want = wire.ArtifactDeliveryDone
				if tc.call.Confirm {
					want = wire.ArtifactDeliverySending
				}
			}
			if d.State != want {
				t.Fatalf("state %q, want %q", d.State, want)
			}
		})
	}
}

// TestTakeConfirmSettles: the OpenCode plugin takes a batch as sending until it reports the prompt. A prompt that
// ran delivers the batch with the path plugin. A prompt that failed sends the batch back to queued with the error.
func TestTakeConfirmSettles(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("cli:oc", wire.RuntimeCLI, "opencode", "oc", wire.PhaseDone, wire.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:oc")
	call := hooks.FeedCall{Harness: "opencode", Event: hooks.FeedbackPending, Session: "cli:oc", HarnessSession: "oc", Confirm: true}
	ctx := context.Background()
	submit(t, e, rec.ID)
	if _, ok := e.svc.feedback.Take(ctx, call); !ok {
		t.Fatal("the plugin took nothing")
	}
	e.svc.feedback.Settle(ctx, "oc", "b1", true, "")
	if d := delivery(t, e, "b1"); d.State != wire.ArtifactDeliveryDone || d.Path != wire.ArtifactPathPlugin || d.Session != "cli:oc" {
		t.Fatalf("after the prompt %+v", d)
	}
	if rows := e.events.of(wire.KindArtifactFeedbackDelivered); len(rows) != 1 || !strings.HasSuffix(rows[0].Summary, " by the OpenCode plugin") {
		t.Fatalf("rows %+v", rows)
	}
	submit(t, e, rec.ID)
	if _, ok := e.svc.feedback.Take(ctx, call); !ok {
		t.Fatal("the plugin took nothing")
	}
	e.svc.feedback.Settle(ctx, "oc", "b2", false, "no prompt")
	if d := delivery(t, e, "b2"); d.State != wire.ArtifactDeliveryQueued || d.Error != "no prompt" || d.Path != "" {
		t.Fatalf("after the failed prompt %+v", d)
	}
	// A confirm that comes late for a queued batch changes nothing.
	e.svc.feedback.Settle(ctx, "oc", "b2", false, "late")
	if d := delivery(t, e, "b2"); d.Error != "no prompt" {
		t.Fatalf("a late confirm changed the batch: %+v", d)
	}
}

// TestSendingResetsAtStart: a send that ran when the daemon stopped left the batch sending. Run sets it back to
// queued, and a delivered batch stays delivered.
func TestSendingResetsAtStart(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	submit(t, e, rec.ID)
	submit(t, e, rec.ID)
	if _, err := e.comments.Claim(context.Background(), "b1", []string{wire.ArtifactDeliveryQueued}, wire.ArtifactDelivery{State: wire.ArtifactDeliverySending}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.comments.Claim(context.Background(), "b2", []string{wire.ArtifactDeliveryQueued}, wire.ArtifactDelivery{State: wire.ArtifactDeliveryDone, Path: wire.ArtifactPathWait}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.svc.Feedback().Run(ctx) }()
	await(t, func() bool { return delivery(t, e, "b1").State == wire.ArtifactDeliveryQueued })
	if d := delivery(t, e, "b2"); d.State != wire.ArtifactDeliveryDone {
		t.Fatalf("a delivered batch changed: %+v", d)
	}
}
