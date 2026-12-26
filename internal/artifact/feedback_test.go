package artifact_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

// TestFeedbackMessageFormat: the message of a batch has the header, the note, each comment with the line of its
// place, and the two commands (testdata/feedback-b7.txt). The version of --addressed is the one after the latest.
// One comment is singular, and no note gives no note line.
func TestFeedbackMessageFormat(t *testing.T) {
	rec := artifact.Record{ID: "onboarding-flow-7k2q", Versions: []artifact.ArtifactVersion{{N: 4}}}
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
	if got, ids := artifact.FeedbackMessage(rec, b, list); got != string(want) || strings.Join(ids, " ") != "c1 c2 c3" {
		t.Fatalf("got %q:\n%s\nwant:\n%s", ids, got, want)
	}
	if got, _ := artifact.FeedbackMessage(rec, artifacts.Batch{ID: "b8", Version: 4, Author: "fritz"}, list[:1]); !strings.HasPrefix(got,
		"Feedback b8 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\nc1 element board phone button \"Get started\" [data-oid=cta]\n") {
		t.Fatalf("one comment and no note:\n%s", got)
	}
	picture, box := &artifacts.ElementAnchor{Tag: "img"}, artifacts.Box{X: 18, Y: 332, W: 524, H: 54}
	for line, a := range map[string]artifacts.Anchor{
		"element board welcome button \"Get started\" [data-oid=cta]": {Board: "welcome", Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Text: "Get started"}},
		"element button [data-oid=cta]":                               {Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button"}},
		"element img":                                                 {Element: &artifacts.ElementAnchor{Tag: "img"}},
		"block pricing":                                               {Block: "pricing"},
		"board desktop":                                               {Board: "desktop"},
		"text in steps \"Three steps\"":                               {Block: "steps", Quote: "Three steps"},
		"text p \"Intro\"":                                            {Quote: "Intro", Element: &artifacts.ElementAnchor{Tag: "p"}},
		// The four kinds of OVERSIRE-1130. A page anchor has no board part.
		"point board welcome hero.png (412, 96) of 1200x800": {Board: "welcome", Element: picture,
			Point: &artifacts.ImagePoint{Path: "img/hero.png", Natural: artifacts.Size{W: 1200, H: 800}, X: 412, Y: 96}},
		"point https://cdn.test/a.png (4, 6) of 10x20": {Element: picture, Point: &artifacts.ImagePoint{Src: "https://cdn.test/a.png", Natural: artifacts.Size{W: 10, H: 20}, X: 4, Y: 6}},
		"region board welcome 524x54 at (18, 332): .fields, .actions": {Board: "welcome", Region: &box,
			Under: []artifacts.ElementAnchor{{Tag: "form", Path: ".fields"}, {Tag: "div", Path: ".actions"}}},
		"region 524x54 at (18, 332) on hero.png px 300,40 380x120": {Region: &box, Image: &artifacts.ImageBox{Path: "img/hero.png", Box: artifacts.Box{X: 300, Y: 40, W: 380, H: 120}}},
		"canvas at (1840, 220) near board welcome":                 {Canvas: &artifacts.Point{X: 1840, Y: 220}, Near: "welcome"},
		"board welcome": {Board: "welcome"},
	} {
		if got := artifact.AnchorLine(a); got != line {
			t.Errorf("anchor %+v gave %q, want %q", a, got, line)
		}
	}
}

// TestFeedbackComments: a batch lists the ids of the comments that its message holds, in the order of the message. The
// cap of the message caps the list.
func TestFeedbackComments(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	for _, text := range []string{"One", "Two", "Three"} {
		writeComment(t, e.comments, rec.ID, text)
	}
	b, err := e.comments.Submit(context.Background(), rec.ID, artifacts.CommentSubmitArgs{Version: 1}, human)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := e.svc.Feedback().Show(context.Background(), b.ID)
	if err != nil || fb.Count != 3 || strings.Join(fb.Comments, " ") != "c1 c2 c3" {
		t.Fatalf("%+v %v", fb, err)
	}
	list := make([]artifacts.Comment, 30)
	for i := range list {
		list[i] = artifacts.Comment{ID: fmt.Sprintf("c%d", i+1), Anchor: cta, Text: "Short."}
	}
	if _, ids := artifact.FeedbackMessage(rec, b, list); len(ids) != artifact.MaxFeedbackComments || ids[0] != "c1" {
		t.Fatalf("ids %q", ids)
	}
}

// TestFeedbackMessageCaps: a message has 20 comments at most, then the count of the rest. A long note and a long
// comment text are cut at 400 characters. A message of long comments stays under the cap.
func TestFeedbackMessageCaps(t *testing.T) {
	rec := artifact.Record{ID: "ui-preview-7k2q"}
	b := artifacts.Batch{ID: "b7", Version: 1, Author: "fritz", Note: strings.Repeat("n", 500)}
	list := make([]artifacts.Comment, 30)
	for i := range list {
		list[i] = artifacts.Comment{ID: fmt.Sprintf("c%d", i+1), Anchor: cta, Text: "Short."}
	}
	got, _ := artifact.FeedbackMessage(rec, b, list)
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
	if got, _ = artifact.FeedbackMessage(rec, b, list); strings.Contains(got, long) || !strings.Contains(got, strings.Repeat("é", 399)+"…") ||
		len(got) > artifact.MaxFeedbackMessage || !strings.Contains(got, "… and ") {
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
	if _, err := e.svc.SetLink(context.Background(), "ui-preview", artifact.ArtifactSessionSet{Session: session}, you, "set"); err != nil {
		t.Fatal(err)
	}
}

// delivery reads the delivery of the batch id.
func delivery(t *testing.T, e *env, id string) artifact.ArtifactDelivery {
	t.Helper()
	d, err := e.comments.Delivery(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// delivered tells if the batch id is delivered.
func delivered(e *env, id string) func() bool {
	return func() bool { return delivery(e.t, e, id).State == artifact.ArtifactDeliveryDone }
}

// TestSubmittedRuntimeSends: a submit with a link to an Orca pane sends the message to that session at once. The
// batch is delivered with the path runtime, and one row says so. The row has the count only.
func TestSubmittedRuntimeSends(t *testing.T) {
	e := newEnv(t, 0)
	e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	submit(t, e, rec.ID)
	got := e.texts(1)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Feedback b1 on artifact "+rec.ID+", v1 (1 comment, from you).\n") || !strings.Contains(got[0], "Move this.") ||
		!strings.HasSuffix(got[0], "Answer: oversire artifact comment reply <c> \"<text>\" [--addressed v2]") {
		t.Fatalf("text %q", got)
	}
	await(t, delivered(e, "b1"))
	if d := delivery(t, e, "b1"); d.Path != artifact.ArtifactPathRuntime || d.Session != "pane-1" || d.At == nil || !d.At.Equal(linkT0) {
		t.Fatalf("delivery %+v", d)
	}
	e.sender.mu.Lock()
	ses := e.sender.sent[0].session
	e.sender.mu.Unlock()
	if ses.ID != "pane-1" {
		t.Fatalf("the text went to %q", ses.ID)
	}
	// The row comes just after the state of the batch.
	await(t, func() bool { return len(e.events.of("artifact.feedback.delivered")) > 0 })
	rows := e.events.of("artifact.feedback.delivered")
	if len(rows) != 1 || rows[0].ID != "artifact:"+rec.ID+":feedback.delivered:b1" || rows[0].ActorType != event.ActorSystem || rows[0].Actor != "daemon" ||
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
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	release := make(chan struct{})
	e.sender.deliver = func(context.Context, session.DaemonSession, string) error {
		<-release
		return nil
	}
	b := submit(t, e, rec.ID)
	e.texts(1)
	if d := delivery(t, e, b.ID); d.State != artifact.ArtifactDeliverySending {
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
		state   session.SessionPhase
		link    string // the book id of the link; "" links none
		ends    bool   // the linked session ends before the submit
		sent    int
		label   string
	}{
		{"orca pane at rest", agentdef.RuntimeOrca, session.PhaseDone, "pane-1", false, 1, ""},
		{"visor session in a turn", agentdef.RuntimeOversire, session.PhaseWorking, "v-1", false, 1, ""},
		{"terminal session", agentdef.RuntimeCLI, session.PhaseDone, "cli:h1", false, 0, "Queued: goes in at the next turn"},
		{"no link", agentdef.RuntimeOrca, session.PhaseDone, "", false, 0, "Waiting: no linked session"},
		{"ended session", agentdef.RuntimeOrca, session.PhaseDone, "pane-1", true, 0, "Waiting: the session ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := putPage(t, e, "ui-preview")
			e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "orca", session.PhaseDone, session.ReasonTurnEnd, 0)
			e.bookSession("v-1", agentdef.RuntimeOversire, "claude", "visor", session.PhaseWorking, "", 0)
			e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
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
			out, err := e.svc.Comments("ui-preview", artifacts.CommentsListArgs{}, 0)
			if d.State != artifact.ArtifactDeliveryQueued || err != nil || len(out.Batches) != 1 || out.Batches[0].Delivery == nil || out.Batches[0].Delivery.Label != tc.label ||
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
	clock := e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	calls := 0
	e.sender.deliver = func(context.Context, session.DaemonSession, string) error {
		calls++
		if calls == 1 {
			return errors.New("boom")
		}
		return nil
	}
	submit(t, e, rec.ID)
	await(t, func() bool { return delivery(t, e, "b1").Error == "boom" })
	if d := delivery(t, e, "b1"); d.State != artifact.ArtifactDeliveryQueued || d.Path != "" {
		t.Fatalf("after the failure %+v", d)
	}
	e.svc.Feedback().Kick(context.Background())
	if len(e.texts(0)) != 1 {
		t.Fatal("a tick before 30 s sent the batch again")
	}
	clock.advance(artifact.RetryFor)
	e.svc.Feedback().Kick(context.Background())
	e.texts(2)
	await(t, delivered(e, "b1"))
}

// TestQueuedSendsWhenLinkTurnsLive: a link to a terminal session keeps the batch queued. A new link to an Orca pane
// makes the next tick send the batch.
func TestQueuedSendsWhenLinkTurnsLive(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "orca", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:h1")
	submit(t, e, rec.ID)
	time.Sleep(100 * time.Millisecond)
	if len(e.texts(0)) != 0 {
		t.Fatal("the terminal session got the text")
	}
	linkTo(t, e, "pane-1")
	e.svc.Feedback().Kick(context.Background())
	e.texts(1)
	await(t, delivered(e, "b1"))
}

// TestTake: a hook call takes the oldest queued batch of an artifact linked to its session. A call of another
// session takes nothing. The link can name the harness session id only. Stop and a prompt deliver at once.
func TestTake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		link  func(t *testing.T, e *env, id string)
		call  sessionhooks.FeedCall
		taken bool
		path  string
	}{
		{"another session", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			sessionhooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:other", HarnessSession: "other"}, false, ""},
		{"stop", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			sessionhooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:h1", HarnessSession: "h1"}, true, artifact.ArtifactPathStop},
		{"prompt", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:h1") },
			sessionhooks.FeedCall{Harness: "claude", Event: "UserPromptSubmit", Session: "cli:h1", HarnessSession: "h1"}, true, artifact.ArtifactPathPrompt},
		{"harness session id only", func(t *testing.T, e *env, id string) {
			rec, _ := e.svc.Book().Get(id)
			rec.Session = &artifact.SessionLink{HarnessSession: "h1", Harness: "claude", By: "claude", Cause: "put"}
			if err := e.svc.Book().Put(rec); err != nil {
				t.Fatal(err)
			}
		}, sessionhooks.FeedCall{Harness: "claude", Event: "Stop", Session: "cli:h1", HarnessSession: "h1"}, true, artifact.ArtifactPathStop},
		{"opencode plugin", func(t *testing.T, e *env, _ string) { linkTo(t, e, "cli:oc") },
			sessionhooks.FeedCall{Harness: "opencode", Event: sessionhooks.FeedbackPending, Session: "cli:oc", HarnessSession: "oc", Confirm: true}, true, artifact.ArtifactPathPlugin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := putPage(t, e, "ui-preview")
			e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
			e.bookSession("cli:oc", agentdef.RuntimeCLI, "opencode", "oc", session.PhaseDone, session.ReasonTurnEnd, 0)
			tc.link(t, e, rec.ID)
			b := submit(t, e, rec.ID)
			time.Sleep(50 * time.Millisecond)
			it, ok := e.svc.Feedback().Take(context.Background(), tc.call)
			d := delivery(t, e, b.ID)
			if ok != tc.taken || ok && (!strings.HasPrefix(it.Text, "Feedback b1 on artifact "+rec.ID+",") || it.Batch != "b1" || d.Path != tc.path) {
				t.Fatalf("taken %v item %+v delivery %+v", ok, it, d)
			}
			// The plugin keeps the batch as sending until its confirm. A Claude hook delivers at once.
			want := artifact.ArtifactDeliveryQueued
			if tc.taken {
				want = artifact.ArtifactDeliveryDone
				if tc.call.Confirm {
					want = artifact.ArtifactDeliverySending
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
	e.bookSession("cli:oc", agentdef.RuntimeCLI, "opencode", "oc", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:oc")
	call := sessionhooks.FeedCall{Harness: "opencode", Event: sessionhooks.FeedbackPending, Session: "cli:oc", HarnessSession: "oc", Confirm: true}
	ctx := context.Background()
	submit(t, e, rec.ID)
	if _, ok := e.svc.Feedback().Take(ctx, call); !ok {
		t.Fatal("the plugin took nothing")
	}
	e.svc.Feedback().Settle(ctx, "oc", "b1", true, "")
	if d := delivery(t, e, "b1"); d.State != artifact.ArtifactDeliveryDone || d.Path != artifact.ArtifactPathPlugin || d.Session != "cli:oc" {
		t.Fatalf("after the prompt %+v", d)
	}
	if rows := e.events.of("artifact.feedback.delivered"); len(rows) != 1 || !strings.HasSuffix(rows[0].Summary, " by the OpenCode plugin") {
		t.Fatalf("rows %+v", rows)
	}
	submit(t, e, rec.ID)
	if _, ok := e.svc.Feedback().Take(ctx, call); !ok {
		t.Fatal("the plugin took nothing")
	}
	e.svc.Feedback().Settle(ctx, "oc", "b2", false, "no prompt")
	if d := delivery(t, e, "b2"); d.State != artifact.ArtifactDeliveryQueued || d.Error != "no prompt" || d.Path != "" {
		t.Fatalf("after the failed prompt %+v", d)
	}
	// A confirm that comes late for a queued batch changes nothing.
	e.svc.Feedback().Settle(ctx, "oc", "b2", false, "late")
	if d := delivery(t, e, "b2"); d.Error != "no prompt" {
		t.Fatalf("a late confirm changed the batch: %+v", d)
	}
	// A prompt that ran delivers the queued batch: after a restart of the daemon the batch is queued again.
	e.svc.Feedback().Settle(ctx, "oc", "b2", true, "")
	if d := delivery(t, e, "b2"); d.State != artifact.ArtifactDeliveryDone || d.Path != artifact.ArtifactPathPlugin {
		t.Fatalf("after the late prompt %+v", d)
	}
}

// TestSendingResetsAtStart: a send that ran when the daemon stopped left the batch sending. Run sets it back to
// queued, and a delivered batch stays delivered.
func TestSendingResetsAtStart(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	submit(t, e, rec.ID)
	submit(t, e, rec.ID)
	if _, err := e.comments.Claim(context.Background(), "b1", []string{artifact.ArtifactDeliveryQueued}, artifact.ArtifactDelivery{State: artifact.ArtifactDeliverySending}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.comments.Claim(context.Background(), "b2", []string{artifact.ArtifactDeliveryQueued}, artifact.ArtifactDelivery{State: artifact.ArtifactDeliveryDone, Path: artifact.ArtifactPathWait}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.svc.Feedback().Run(ctx) }()
	await(t, func() bool { return delivery(t, e, "b1").State == artifact.ArtifactDeliveryQueued })
	if d := delivery(t, e, "b2"); d.State != artifact.ArtifactDeliveryDone {
		t.Fatalf("a delivered batch changed: %+v", d)
	}
}

// wait starts a feedback wait of the artifact ui-preview in the background. cancel ends it. The channel gives the page
// when the wait ends.
func wait(e *env, w artifact.ArtifactFeedbackWait) (context.CancelFunc, <-chan artifact.ArtifactFeedbackPage) {
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan artifact.ArtifactFeedbackPage, 1)
	go func() {
		page, _ := e.svc.Feedback().Wait(ctx, "ui-preview", w)
		out <- page
	}()
	return cancel, out
}

// waiterIsPresent tells if a feedback wait of the artifact of the record is present.
func waiterIsPresent(e *env, rec artifact.Record) func() bool {
	return func() bool { return e.svc.Feedback().Present(rec.ID) }
}

// endedWait runs one wait of the session h1 and ends it at once, so the artifact keeps a present waiter for the grace.
func endedWait(t *testing.T, e *env, rec artifact.Record) {
	t.Helper()
	cancel, page := wait(e, artifact.ArtifactFeedbackWait{Session: "h1", Harness: "claude"})
	await(t, waiterIsPresent(e, rec))
	cancel()
	<-page
}

// noBatches is a sink that keeps each batch in the store, for a test that routes a batch by hand.
type noBatches struct{}

func (noBatches) BatchSubmitted(context.Context, artifacts.Batch) {}

// TestSubmittedWaiterWins: an open wait and a link to an Orca pane: the waiter takes the batch, the runtime sends
// nothing, and the link moves to the waiter.
func TestSubmittedWaiterWins(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "orca", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "claude", "h2", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	cancel, page := wait(e, artifact.ArtifactFeedbackWait{Session: "h2", Harness: "claude"})
	defer cancel()
	await(t, waiterIsPresent(e, rec))
	submit(t, e, rec.ID)
	var got artifact.ArtifactFeedbackPage
	select {
	case got = <-page:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter got no batch")
	}
	if len(got.Batches) != 1 || got.Batches[0].Batch != "b1" || got.Batches[0].Delivery != (artifact.ArtifactDelivery{State: artifact.ArtifactDeliveryDone, Path: artifact.ArtifactPathWait,
		Session: "cli:h2", At: got.Batches[0].Delivery.At, Label: "Given to the waiting session"}) {
		t.Fatalf("page %+v", got)
	}
	await(t, delivered(e, "b1"))
	time.Sleep(100 * time.Millisecond)
	if rec, _ = e.svc.Book().Get(rec.ID); rec.Session == nil || rec.Session.Session != "cli:h2" || rec.Session.Cause != "wait" || len(e.texts(0)) != 0 {
		t.Fatalf("link %+v texts %q", rec.Session, e.texts(0))
	}
}

// TestWaitMovesTheLink: a wait from another session takes a queued batch and moves the link to that session. The
// old link goes to the history, and one row says the move. A wait with no session keeps the link. A session that the
// book does not know links by its harness session id. The same session again changes nothing.
func TestWaitMovesTheLink(t *testing.T) {
	for _, tc := range []struct {
		name    string
		w       artifact.ArtifactFeedbackWait
		link    string // the book id of the link before the wait; "" links none
		session string // the book id of the link after it; "" is a link by the harness session id
		hs      string // the harness session id of the link after it
		cause   string
		history int
		moves   int // the rows of a link with the cause wait
	}{
		{"another session", artifact.ArtifactFeedbackWait{Session: "h2", Harness: "claude"}, "cli:h1", "cli:h2", "h2", "wait", 1, 1},
		{"no session", artifact.ArtifactFeedbackWait{}, "cli:h1", "cli:h1", "h1", "set", 0, 0},
		{"unknown session", artifact.ArtifactFeedbackWait{Session: "h9", Harness: "claude"}, "", "", "h9", "wait", 0, 1},
		{"the same session", artifact.ArtifactFeedbackWait{Session: "h1", Harness: "claude"}, "cli:h1", "cli:h1", "h1", "set", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := putPage(t, e, "ui-preview")
			e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
			e.bookSession("cli:h2", agentdef.RuntimeCLI, "claude", "h2", session.PhaseDone, session.ReasonTurnEnd, 0)
			if tc.link != "" {
				linkTo(t, e, tc.link)
			}
			submit(t, e, rec.ID)
			page, err := e.svc.Feedback().Wait(context.Background(), "ui-preview", tc.w)
			if err != nil || len(page.Batches) != 1 || page.Batches[0].Batch != "b1" || delivery(t, e, "b1").Path != artifact.ArtifactPathWait {
				t.Fatalf("%v %+v", err, page)
			}
			rec, _ = e.svc.Book().Get(rec.ID)
			if rec.Session == nil || rec.Session.Session != tc.session || rec.Session.HarnessSession != tc.hs || rec.Session.Cause != tc.cause || len(rec.Links) != tc.history {
				t.Fatalf("link %+v history %+v", rec.Session, rec.Links)
			}
			var moves []event.Draft
			for _, r := range e.events.of("artifact.session.linked") {
				if strings.Contains(string(r.Payload), `"cause":"wait"`) {
					moves = append(moves, r)
				}
			}
			if len(moves) != tc.moves {
				t.Fatalf("rows of a move: %+v", moves)
			}
			if tc.moves == 1 && tc.link != "" && (moves[0].Summary != "Moved the link of ui-preview to the claude session h2 that waits for feedback" ||
				moves[0].ActorType != event.ActorAgent || moves[0].Actor != "claude" || moves[0].Via != "cli" || moves[0].Session != "h2" ||
				string(moves[0].Payload) != `{"cause":"wait","harness":"claude","id":"`+rec.ID+`","name":"ui-preview","previous":"cli:h1","session":"cli:h2","version":1}`) {
				t.Fatalf("the row of the move: %+v", moves[0])
			}
		})
	}
}

// TestWaitMakesTheChipLive: a wait makes the link of the artifact live while the waiter is present, and each change of
// the presence sends one frame. Five seconds after the last call the link is queued again.
func TestWaitMakesTheChipLive(t *testing.T) {
	e := newEnv(t, 0)
	clock := e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:h1")
	frames := e.changes.count
	view := func() artifact.ArtifactSessionLink {
		rec, _ := e.svc.Book().Get(rec.ID)
		return e.svc.Links().View(rec.ID, rec.Session)
	}
	before := frames()
	cancel, page := wait(e, artifact.ArtifactFeedbackWait{Session: "h1", Harness: "claude"})
	await(t, func() bool { return frames() == before+1 })
	if got := view(); got.State != artifact.ArtifactSessionLive || got.Reason != "An agent waits for feedback." {
		t.Fatalf("with a waiter: %+v", got)
	}
	cancel()
	<-page
	if got := view(); got.State != artifact.ArtifactSessionLive {
		t.Fatalf("in the grace: %+v", got)
	}
	clock.advance(artifact.WaitGrace)
	e.svc.Feedback().Kick(context.Background())
	if got := view(); got.State != artifact.ArtifactSessionQueued || got.Reason == "" || frames() != before+2 {
		t.Fatalf("after the grace: %+v frames %d", got, frames()-before)
	}
}

// TestWaitGraceKeepsWaiter: a waiter stays present for 5 s after its last call. A submit in that time reserves the
// batch for it, and the next call takes it.
func TestWaitGraceKeepsWaiter(t *testing.T) {
	e := newEnv(t, 0)
	clock := e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	endedWait(t, e, rec)
	clock.advance(2 * time.Second)
	submit(t, e, rec.ID)
	await(t, func() bool { return delivery(t, e, "b1").State == artifact.ArtifactDeliveryReserved })
	if d := delivery(t, e, "b1"); d.Path != artifact.ArtifactPathWait {
		t.Fatalf("the reservation: %+v", d)
	}
	clock.advance(time.Second)
	page, err := e.svc.Feedback().Wait(context.Background(), "ui-preview", artifact.ArtifactFeedbackWait{Session: "h1", Harness: "claude"})
	if err != nil || len(page.Batches) != 1 || delivery(t, e, "b1").Path != artifact.ArtifactPathWait || delivery(t, e, "b1").Session != "cli:h1" {
		t.Fatalf("%v %+v", err, page)
	}
}

// TestReservationExpires: a reservation lasts 30 s. A tick before its end keeps it. After it, the batch goes back to
// queued, and the linked Orca pane gets it.
func TestReservationExpires(t *testing.T) {
	e := newEnv(t, 0)
	clock := e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "orca", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	endedWait(t, e, rec)
	submit(t, e, rec.ID)
	await(t, func() bool { return delivery(t, e, "b1").State == artifact.ArtifactDeliveryReserved })
	e.svc.Feedback().Kick(context.Background())
	if len(e.texts(0)) != 0 {
		t.Fatal("a tick before the end of the reservation sent the batch")
	}
	clock.advance(artifact.ReserveFor)
	e.svc.Feedback().Kick(context.Background())
	e.texts(1)
	await(t, delivered(e, "b1"))
	if d := delivery(t, e, "b1"); d.Path != artifact.ArtifactPathRuntime || d.Session != "pane-1" {
		t.Fatalf("delivery %+v", d)
	}
}

// TestWaitTakesQueuedAtOnce: a wait takes a queued batch at once and links the artifact to the waiter. With no batch,
// the wait ends with an empty page after max, or with the end of its context.
func TestWaitTakesQueuedAtOnce(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	start := time.Now()
	page, err := e.svc.Feedback().Wait(context.Background(), "ui-preview", artifact.ArtifactFeedbackWait{Max: "20ms"})
	if err != nil || page.Batches == nil || len(page.Batches) != 0 || time.Since(start) < 20*time.Millisecond {
		t.Fatalf("no batch: %v %+v", err, page)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if page, err = e.svc.Feedback().Wait(ctx, "ui-preview", artifact.ArtifactFeedbackWait{}); err != nil || len(page.Batches) != 0 {
		t.Fatalf("a canceled wait: %v %+v", err, page)
	}
	submit(t, e, rec.ID)
	page, err = e.svc.Feedback().Wait(context.Background(), "ui-preview", artifact.ArtifactFeedbackWait{Session: "h1", Harness: "claude"})
	if r, _ := e.svc.Book().Get(rec.ID); err != nil || len(page.Batches) != 1 || r.Session == nil || r.Session.Session != "cli:h1" || r.Session.Cause != "wait" {
		t.Fatalf("%v %+v link %+v", err, page, r.Session)
	}
}

// TestWaitRefusals: a max above 25s, or not above 0, is Invalid. An unknown artifact is NotFound.
func TestWaitRefusals(t *testing.T) {
	e := newEnv(t, 0)
	putPage(t, e, "ui-preview")
	ctx := context.Background()
	for _, max := range []string{"26s", "1m", "0", "-1s", "abc", "25"} {
		if _, err := e.svc.Feedback().Wait(ctx, "ui-preview", artifact.ArtifactFeedbackWait{Max: max}); !app.Invalid.Of(err) || err.Error() != "The max is above 0 and at most 25s." {
			t.Errorf("max %q gave %v", max, err)
		}
	}
	if _, err := e.svc.Feedback().Wait(ctx, "nope", artifact.ArtifactFeedbackWait{}); !app.NotFound.Of(err) || err.Error() != "No artifact nope." {
		t.Errorf("an unknown artifact gave %v", err)
	}
}

// TestDeliverOnce: the hooks, a wait and a runtime send race on one queued batch. One path delivers it, and one row
// says so.
func TestDeliverOnce(t *testing.T) {
	e := newEnv(t, 0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "claude", "h2", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "pane-1")
	e.svc.SetBatches(noBatches{})
	submit(t, e, rec.ID)
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			e.svc.Feedback().Take(ctx, sessionhooks.FeedCall{Harness: "claude", Event: "Stop", Session: "pane-1", HarnessSession: "h1"})
		}()
		go func() {
			defer wg.Done()
			// A wait that loses the race ends by its max, so the test does not wait 25 s.
			_, _ = e.svc.Feedback().Wait(ctx, "ui-preview", artifact.ArtifactFeedbackWait{Session: "h2", Harness: "claude", Max: "200ms"})
		}()
		go func() { defer wg.Done(); e.svc.Feedback().SendRuntime(ctx, rec.ID, "b1") }()
	}
	wg.Wait()
	if d := delivery(t, e, "b1"); d.State != artifact.ArtifactDeliveryDone || len(e.events.of("artifact.feedback.delivered")) != 1 || len(e.texts(0)) > 1 {
		t.Fatalf("delivery %+v texts %q", d, e.texts(0))
	}
}

// TestFeedbackRoutes: the wait route answers one batch, or an empty page after max. A max of 26s is 400 and an
// unknown artifact is 404. show gives one batch, and 404 for an unknown batch. open=1 lists only the batches that
// have open comments.
func TestFeedbackRoutes(t *testing.T) {
	e := newEnv(t, 0)
	e.clock(linkT0)
	rec := putPage(t, e, "ui-preview")
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	linkTo(t, e, "cli:h1")
	submit(t, e, rec.ID)
	time.Sleep(50 * time.Millisecond)
	// got reads the page of an answer, and tells if its one batch is b1 delivered to the waiter.
	got := func(w *httptest.ResponseRecorder) (artifact.ArtifactFeedbackPage, bool) {
		t.Helper()
		var page artifact.ArtifactFeedbackPage
		err := json.Unmarshal(w.Body.Bytes(), &page)
		ok := err == nil && w.Code == http.StatusOK && len(page.Batches) == 1
		if ok {
			fb := page.Batches[0]
			d := fb.Delivery
			ok = fb.Batch == "b1" && fb.Artifact == rec.ID && fb.Name == "ui-preview" && fb.Version == 1 && fb.Count == 1 &&
				strings.HasPrefix(fb.Message, "Feedback b1 on artifact "+rec.ID+", v1 (1 comment, from you).") && strings.HasSuffix(fb.Message, "[--addressed v2]") &&
				d.State == artifact.ArtifactDeliveryDone && d.Path == artifact.ArtifactPathWait && d.Session == "cli:h1" && d.At != nil && d.At.Equal(linkT0) &&
				d.Label == "Given to the waiting session"
		}
		return page, ok
	}
	base := "/v1/artifacts/" + rec.ID + "/feedback/wait"
	w := api(t, e, http.MethodPost, base, `{"session":"h1","harness":"claude"}`, "")
	if _, ok := got(w); !ok {
		t.Fatalf("wait: %d %s", w.Code, w.Body)
	}
	for body, want := range map[string]string{`{"max":"20ms"}`: `{"batches":[]}`, `{"max":"26s"}`: "The max is above 0 and at most 25s.", `{`: "unexpected EOF"} {
		if w := api(t, e, http.MethodPost, base, body, ""); w.Code != http.StatusOK && w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s, want %s", body, w.Code, w.Body, want)
		}
	}
	if w := api(t, e, http.MethodPost, "/v1/artifacts/nope/feedback/wait", `{}`, ""); w.Code != http.StatusNotFound {
		t.Errorf("an unknown artifact: %d %s", w.Code, w.Body)
	}
	w = api(t, e, http.MethodGet, "/v1/artifact-feedback/b1?crops=1", "", "")
	if _, ok := got(w); !ok {
		t.Fatalf("show: %d %s", w.Code, w.Body)
	}
	if w := api(t, e, http.MethodGet, "/v1/artifact-feedback/b9", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("an unknown batch: %d %s", w.Code, w.Body)
	}
	if w := api(t, e, http.MethodGet, "/v1/artifact-feedback?open=1", "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"batch":"b1"`) {
		t.Errorf("open: %d %s", w.Code, w.Body)
	}
	if _, err := e.comments.Resolve(context.Background(), "c1", human); err != nil {
		t.Fatal(err)
	}
	if w := api(t, e, http.MethodGet, "/v1/artifact-feedback?open=1", "", ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"batches":[]}` {
		t.Errorf("open after the resolve: %d %s", w.Code, w.Body)
	}
	if w := api(t, e, http.MethodGet, "/v1/artifact-feedback", "", ""); w.Code != http.StatusBadRequest {
		t.Errorf("no open: %d %s", w.Code, w.Body)
	}
}
