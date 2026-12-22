package artifact

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/wire"
)

// The caps of the message of a batch.
const (
	maxFeedbackText     = 400
	maxFeedbackComments = 20
	maxFeedbackMessage  = 8000
)

// feedbackMessage makes the short text that the daemon gives to the agent for the batch b of the record: the batch,
// the note, each comment with the line of its place, and the commands to read more and to answer. A comment text
// and a place line are maxFeedbackText characters at most. A message holds maxFeedbackComments comments and
// maxFeedbackMessage bytes. The rest stays in the store, and the agent reads it with comment ls.
func feedbackMessage(rec Record, b artifacts.Batch, list []artifacts.Comment) string {
	var m strings.Builder
	word := "comments"
	if len(list) == 1 {
		word = "comment"
	}
	fmt.Fprintf(&m, "Feedback %s on artifact %s, v%d (%d %s, from %s).\n", b.ID, rec.ID, b.Version, len(list), word, b.Author)
	if b.Note != "" {
		fmt.Fprintf(&m, "Note: %s\n", wire.ClipWithEllipsis(b.Note, maxFeedbackText))
	}
	tail := fmt.Sprintf("Crops: oversire artifact feedback show %s --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v%d]",
		b.ID, latestVersion(rec)+1)
	for i, com := range list {
		block := fmt.Sprintf("%s %s\n%s\n", com.ID, wire.ClipWithEllipsis(anchorLine(com.Anchor), maxFeedbackText), wire.ClipWithEllipsis(com.Text, maxFeedbackText))
		more := fmt.Sprintf("… and %d more: oversire artifact feedback show %s\n", len(list)-i, b.ID)
		if i == maxFeedbackComments || m.Len()+len(block)+len(more)+len(tail) > maxFeedbackMessage {
			m.WriteString(more)
			break
		}
		m.WriteString(block)
	}
	return m.String() + tail
}

// anchorLine names the place of a comment for an agent: the kind, the board, the block, the tag of the element, the
// text or the quote, and the data-oid.
func anchorLine(a artifacts.Anchor) string {
	var b strings.Builder
	kind := a.Kind()
	b.WriteString(string(kind))
	if a.Board != "" && kind != artifacts.AnchorBoard {
		b.WriteString(" board " + a.Board)
	}
	if a.Element != nil && a.Element.Tag != "" {
		b.WriteString(" " + a.Element.Tag)
	}
	switch kind {
	case artifacts.AnchorText:
		if a.Block != "" {
			b.WriteString(" in " + a.Block)
		}
		fmt.Fprintf(&b, " %q", a.Quote)
	case artifacts.AnchorElement:
		if a.Element.Text != "" {
			fmt.Fprintf(&b, " %q", a.Element.Text)
		}
		if a.Element.OID != "" {
			b.WriteString(" [data-oid=" + a.Element.OID + "]")
		}
	case artifacts.AnchorBlock:
		b.WriteString(" " + a.Block)
	case artifacts.AnchorBoard:
		b.WriteString(" " + a.Board)
	}
	return b.String()
}

// feedbackTick is the period of the check of the batches, and retryFor the time between two runtime sends of one
// batch.
const (
	feedbackTick = 5 * time.Second
	retryFor     = 30 * time.Second
)

// Feedback gives each submitted batch of comments to the session of its agent by the best path that is open: a
// feedback wait, a runtime send, the OpenCode plugin, or the hooks of Claude Code. It is the sink of the comment store
// and the inbox of the hooks. The store delivers each batch one time: each change of its delivery is one claim.
type Feedback struct {
	s *Service
	// mu keeps tried, the time of the last runtime send of each batch.
	mu    sync.Mutex
	tried map[string]time.Time
}

func newFeedback(s *Service) *Feedback {
	return &Feedback{s: s, tried: map[string]time.Time{}}
}

// BatchSubmitted takes a batch that a submit made. It runs in the request of the browser, so it returns at once and
// sends the batch in the background.
func (f *Feedback) BatchSubmitted(ctx context.Context, b artifacts.Batch) {
	go f.sendRuntime(context.WithoutCancel(ctx), b.ArtifactID, b.ID)
}

// sendRuntime gives the batch to the linked session of the artifact as typed text: a claim to sending, the send, then
// a claim to delivered, or a claim back to queued with the error. It does nothing when the session takes no typed
// text, another path has the batch, or a send ran less than retryFor ago.
func (f *Feedback) sendRuntime(ctx context.Context, artifact, batch string) {
	rec, _ := f.s.book.Get(artifact)
	ses, ok := f.s.links.typed(rec.Session)
	if !ok || !f.idle(batch) {
		return
	}
	d := wire.ArtifactDelivery{State: wire.ArtifactDeliverySending, Path: wire.ArtifactPathRuntime, Session: ses.ID}
	if ok, err := f.s.comments.Claim(ctx, batch, []string{wire.ArtifactDeliveryQueued}, d); err != nil || !ok {
		return
	}
	f.mu.Lock()
	f.tried[batch] = f.s.now()
	f.mu.Unlock()
	text, err := f.message(ctx, rec, batch)
	if err == nil {
		err = f.s.links.sender.Deliver(ctx, ses, text)
	}
	// A failed send keeps the batch queued with the error, so a tick sends it again.
	d.State, d.Path, d.Session, d.Error = wire.ArtifactDeliveryQueued, "", "", ""
	if err == nil {
		d.State, d.Path, d.Session = wire.ArtifactDeliveryDone, wire.ArtifactPathRuntime, ses.ID
	} else {
		d.Error = err.Error()
	}
	f.s.comments.Claim(ctx, batch, []string{wire.ArtifactDeliverySending}, d)
}

// idle tells if the batch had no runtime send in the last retryFor.
func (f *Feedback) idle(batch string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	last, ok := f.tried[batch]
	return !ok || f.s.now().Sub(last) >= retryFor
}

// Take gives the oldest queued batch of an artifact linked to the session of the hook call, and claims it. A Claude
// hook delivers the batch at once: at the end of a turn, or with the next prompt. The OpenCode plugin sends it, and
// Settle ends the claim. It gives false when no such batch waits.
func (f *Feedback) Take(ctx context.Context, c hooks.FeedCall) (hooks.FeedItem, bool) {
	batches, err := f.s.comments.Batches(ctx, BatchFilter{States: []string{wire.ArtifactDeliveryQueued}})
	if err != nil {
		return hooks.FeedItem{}, false
	}
	caller := wire.DaemonSession{ID: c.Session, HarnessSession: c.HarnessSession}
	for _, b := range batches {
		rec, ok := f.s.book.Get(b.ArtifactID)
		if !ok || rec.Session == nil || !rec.Session.names(caller) {
			continue
		}
		d := wire.ArtifactDelivery{State: wire.ArtifactDeliveryDone, Path: wire.ArtifactPathPrompt, Session: c.Session}
		if c.Event == "Stop" {
			d.Path = wire.ArtifactPathStop
		}
		if c.Confirm {
			d.State, d.Path = wire.ArtifactDeliverySending, wire.ArtifactPathPlugin
		}
		if ok, err := f.s.comments.Claim(ctx, b.ID, []string{wire.ArtifactDeliveryQueued}, d); err != nil || !ok {
			continue
		}
		text, err := f.message(ctx, rec, b.ID)
		if err != nil {
			return hooks.FeedItem{}, false
		}
		return hooks.FeedItem{Batch: b.ID, Text: text}, true
	}
	return hooks.FeedItem{}, false
}

// Settle ends the claim of a plugin prompt. ok delivers the batch. Else the batch goes back to queued with the reason.
func (f *Feedback) Settle(ctx context.Context, harnessSession, batch string, ok bool, reason string) {
	from := []string{wire.ArtifactDeliverySending}
	d := wire.ArtifactDelivery{State: wire.ArtifactDeliveryQueued, Error: reason}
	if ok {
		// A confirm that comes after a restart still counts: the batch is queued then.
		from = append(from, wire.ArtifactDeliveryQueued)
		d = wire.ArtifactDelivery{State: wire.ArtifactDeliveryDone, Path: wire.ArtifactPathPlugin, Session: harnessSession}
		if ses, found := f.s.links.find(SessionLink{HarnessSession: harnessSession}); found {
			d.Session = ses.ID
		}
	}
	f.s.comments.Claim(ctx, batch, from, d)
}

// Show gives the batch id with its message and its delivery. It only reads. Errors: NotFound for an unknown batch.
func (f *Feedback) Show(ctx context.Context, id string) (wire.ArtifactFeedback, error) {
	b, err := f.s.comments.Batch(ctx, id)
	if err != nil {
		return wire.ArtifactFeedback{}, err
	}
	rec, _ := f.s.book.Get(b.ArtifactID)
	list, err := f.s.comments.BatchComments(ctx, id)
	if err != nil {
		return wire.ArtifactFeedback{}, err
	}
	d, err := f.s.comments.Delivery(ctx, id)
	if err != nil {
		return wire.ArtifactFeedback{}, err
	}
	d.Label = deliveryLabel(d, f.s.links.view(rec.Session))
	return wire.ArtifactFeedback{Batch: b.ID, Artifact: b.ArtifactID, Name: rec.Name, Version: b.Version, Count: len(list),
		Message: feedbackMessage(rec, b, list), Delivery: d}, nil
}

// Open gives each batch that has open comments, oldest first, with its message and its delivery. It only reads.
func (f *Feedback) Open(ctx context.Context) (wire.ArtifactFeedbackPage, error) {
	batches, err := f.s.comments.Batches(ctx, BatchFilter{Open: true})
	if err != nil {
		return wire.ArtifactFeedbackPage{}, err
	}
	page := wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{}}
	for _, b := range batches {
		fb, err := f.Show(ctx, b.ID)
		if err != nil {
			return page, err
		}
		page.Batches = append(page.Batches, fb)
	}
	return page, nil
}

// Run reads the session book on each change and on each tick. A send that ran when the daemon stopped goes back to
// queued. Then each pass sends the frame of a link whose state changed, and gives each queued batch to its linked
// session when the session takes typed text. It ends with ctx.
func (f *Feedback) Run(ctx context.Context) error {
	sending := []string{wire.ArtifactDeliverySending}
	if batches, err := f.s.comments.Batches(ctx, BatchFilter{States: sending}); err == nil {
		for _, b := range batches {
			f.s.comments.Claim(ctx, b.ID, sending, wire.ArtifactDelivery{State: wire.ArtifactDeliveryQueued})
		}
	}
	var changes <-chan string
	var cancel func() = func() {}
	if f.s.links.sessions != nil {
		changes, cancel = f.s.links.sessions.Watch()
	}
	defer cancel()
	t := time.NewTicker(feedbackTick)
	defer t.Stop()
	for {
		f.kick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-changes:
		case <-t.C:
		}
	}
}

// kick does the work that reads the session book: the frame of a link whose state changed, and a runtime send for
// each queued batch whose linked session takes typed text.
func (f *Feedback) kick(ctx context.Context) {
	f.s.checkLinks()
	batches, err := f.s.comments.Batches(ctx, BatchFilter{States: []string{wire.ArtifactDeliveryQueued}})
	if err != nil {
		return
	}
	for _, b := range batches {
		f.sendRuntime(ctx, b.ArtifactID, b.ID)
	}
}

// message reads the batch and gives the text that goes to the agent.
func (f *Feedback) message(ctx context.Context, rec Record, id string) (string, error) {
	b, err := f.s.comments.Batch(ctx, id)
	if err != nil {
		return "", err
	}
	list, err := f.s.comments.BatchComments(ctx, id)
	if err != nil {
		return "", err
	}
	return feedbackMessage(rec, b, list), nil
}

// deliveryLabel gives the line of the tray for a delivery. link is the link of the artifact as the daemon reads it
// now: a queued batch waits for the session of its link.
func deliveryLabel(d wire.ArtifactDelivery, link wire.ArtifactSessionLink) string {
	switch d.State {
	case wire.ArtifactDeliveryDone:
		switch d.Path {
		case wire.ArtifactPathWait:
			return "Given to the waiting session"
		case wire.ArtifactPathStop:
			return "Given at the end of a turn"
		case wire.ArtifactPathPrompt:
			return "Added to your next prompt"
		}
		return "Sent to the session"
	case wire.ArtifactDeliveryReserved:
		return "Sending to the waiting session"
	case wire.ArtifactDeliverySending:
		return "Sending to the session"
	}
	switch link.State {
	case wire.ArtifactSessionNone:
		return "Waiting: no linked session"
	case wire.ArtifactSessionBroken:
		return "Waiting: the session ended"
	case wire.ArtifactSessionQueued:
		if s := link.Session; s != nil && linkable(s.Harness) {
			return "Queued: goes in at the next turn"
		}
		return "Waiting: an agent reads it"
	}
	return "Sending to the session"
}

// pathWord names the path of a delivery in the summary of its event.
func pathWord(path string) string {
	switch path {
	case wire.ArtifactPathWait:
		return "by the feedback wait"
	case wire.ArtifactPathPlugin:
		return "by the OpenCode plugin"
	case wire.ArtifactPathStop:
		return "at the end of a turn"
	case wire.ArtifactPathPrompt:
		return "with the next prompt"
	}
	return "by runtime send"
}
