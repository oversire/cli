package artifact

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	pathpkg "path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/server"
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
// maxFeedbackMessage bytes. The rest stays in the store, and the agent reads it with comment ls. It also gives the
// ids of the comments that it holds, in its order: the crops of the batch go by these ids.
func feedbackMessage(rec Record, b artifacts.Batch, list []artifacts.Comment) (string, []string) {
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
		b.ID, rec.LatestVersion()+1)
	var ids []string
	for i, com := range list {
		block := fmt.Sprintf("%s %s\n%s\n", com.ID, wire.ClipWithEllipsis(anchorLine(com.Anchor), maxFeedbackText), wire.ClipWithEllipsis(com.Text, maxFeedbackText))
		more := fmt.Sprintf("… and %d more: oversire artifact feedback show %s\n", len(list)-i, b.ID)
		if i == maxFeedbackComments || m.Len()+len(block)+len(more)+len(tail) > maxFeedbackMessage {
			m.WriteString(more)
			break
		}
		m.WriteString(block)
		ids = append(ids, com.ID)
	}
	return m.String() + tail, ids
}

// anchorLine names the place of a comment for an agent: the kind, the board, the tag of the element, the text or
// the quote, and the data-oid. A pixel names its picture, its pixel and the size of the picture. A region names
// its size and its place, the picture under it, and the elements in it. A canvas position names its place and the
// nearest board.
func anchorLine(a artifacts.Anchor) string {
	kind, parts := a.Kind(), []string{string(a.Kind())}
	if a.Board != "" && kind != artifacts.AnchorBoard {
		parts = append(parts, "board "+a.Board)
	}
	if kind != artifacts.AnchorPoint && a.Element != nil && a.Element.Tag != "" {
		parts = append(parts, a.Element.Tag)
	}
	return strings.Join(append(parts, anchorPlace(a)...), " ")
}

// anchorPlace gives the parts of anchorLine that depend on the kind of the anchor.
func anchorPlace(a artifacts.Anchor) []string {
	switch a.Kind() {
	case artifacts.AnchorPoint:
		p := a.Point
		return []string{fmt.Sprintf("%s (%d, %d) of %dx%d", pictureName(p.Path, p.Src), p.X, p.Y, p.Natural.W, p.Natural.H)}
	case artifacts.AnchorRegion:
		return []string{regionPlace(a)}
	case artifacts.AnchorText:
		if a.Block != "" {
			return []string{"in " + a.Block, strconv.Quote(a.Quote)}
		}
		return []string{strconv.Quote(a.Quote)}
	case artifacts.AnchorElement:
		var parts []string
		if a.Element.Text != "" {
			parts = append(parts, strconv.Quote(a.Element.Text))
		}
		if a.Element.OID != "" {
			parts = append(parts, "[data-oid="+a.Element.OID+"]")
		}
		return parts
	case artifacts.AnchorBlock:
		return []string{a.Block}
	case artifacts.AnchorCanvas:
		parts := []string{fmt.Sprintf("at (%g, %g)", a.Canvas.X, a.Canvas.Y)}
		if a.Near != "" {
			parts = append(parts, "near board "+a.Near)
		}
		return parts
	case artifacts.AnchorBoard:
		return []string{a.Board}
	}
	return nil
}

// regionPlace names the size and the place of a region, the picture under it and the elements in it.
func regionPlace(a artifacts.Anchor) string {
	r := a.Region
	size := fmt.Sprintf("%gx%g at (%g, %g)", r.W, r.H, r.X, r.Y)
	if a.Image != nil {
		size += fmt.Sprintf(" on %s px %g,%g %gx%g", pictureName(a.Image.Path, a.Image.Src), a.Image.Box.X, a.Image.Box.Y, a.Image.Box.W, a.Image.Box.H)
	}
	var under []string
	for _, el := range a.Under {
		under = append(under, cmp.Or(el.Path, el.ID, el.Tag))
	}
	if len(under) > 0 {
		size += ": " + strings.Join(under, ", ")
	}
	return size
}

// pictureName names a picture for an agent: the file name of its path in the bundle, else its URL.
func pictureName(path, src string) string {
	if path == "" {
		return src
	}
	return pathpkg.Base(path)
}

// feedbackTick is the period of the check of the batches, and retryFor the time between two runtime sends of one
// batch. A waiter stays present for waitGrace after its last call, so the next call of the CLI keeps it. A
// reservation of a batch for a waiter lasts reserveFor.
const (
	feedbackTick = 5 * time.Second
	retryFor     = 30 * time.Second
	waitGrace    = 5 * time.Second
	reserveFor   = 30 * time.Second
	maxWait      = 25 * time.Second
)

// waiter is the state of the feedback waits of one artifact: the channels of its open calls and the time of its last
// call.
type waiter struct {
	calls []chan string
	last  time.Time
}

// Feedback gives each submitted batch of comments to the session of its agent by the best path that is open: a
// feedback wait, a runtime send, the OpenCode plugin, or the hooks of Claude Code. It is the sink of the comment store
// and the inbox of the hooks. The store delivers each batch one time: each change of its delivery is one claim.
type Feedback struct {
	s *Service
	// mu keeps the waiters of each artifact, the end of the reservation of each batch, and the time of the last
	// runtime send of each batch.
	mu       sync.Mutex
	waiters  map[string]*waiter
	reserved map[string]time.Time
	tried    map[string]time.Time
}

func newFeedback(s *Service) *Feedback {
	return &Feedback{s: s, waiters: map[string]*waiter{}, reserved: map[string]time.Time{}, tried: map[string]time.Time{}}
}

// BatchSubmitted takes a batch that a submit made. It runs in the request of the browser, so it returns at once and
// routes the batch in the background.
func (f *Feedback) BatchSubmitted(ctx context.Context, b artifacts.Batch) {
	go f.route(context.WithoutCancel(ctx), b.ArtifactID, b.ID)
}

// route gives a submitted batch to the best path that is open. A waiter that is present gets a reservation, and its
// open waits wake up. Else a linked session that takes typed text gets the message. Else the batch stays queued for
// the plugin, the hooks, a wait or a read.
func (f *Feedback) route(ctx context.Context, artifact, batch string) {
	if !f.present(artifact) {
		f.sendRuntime(ctx, artifact, batch)
		return
	}
	d := wire.ArtifactDelivery{State: wire.ArtifactDeliveryReserved, Path: wire.ArtifactPathWait}
	if ok, err := f.s.comments.Claim(ctx, batch, []string{wire.ArtifactDeliveryQueued}, d); err == nil && ok {
		f.mu.Lock()
		f.reserved[batch] = f.s.now().Add(reserveFor)
		f.mu.Unlock()
		f.wake(artifact, batch)
	}
}

// Wait blocks until a batch of the artifact comes for the session of the waiter, or until max ends (25 s at most).
// It first takes the oldest batch that waits, also one reserved for a wait. Else it marks the waiter present: a
// submit then reserves the batch for it. With a batch and a session, the link of the artifact moves to that session
// with the cause wait. With no session, the wait takes the batch and the link stays. A present waiter makes the link
// of the artifact live.
// Errors: NotFound for an unknown artifact; Invalid for a max that is not above 0 and at most 25s.
func (f *Feedback) Wait(ctx context.Context, ref string, w wire.ArtifactFeedbackWait) (wire.ArtifactFeedbackPage, error) {
	max, err := waitFor(w.Max)
	if err != nil {
		return wire.ArtifactFeedbackPage{}, err
	}
	rec, ok := f.s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactFeedbackPage{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	ch := f.arrive(rec.ID)
	defer f.leave(rec.ID, ch)
	// The session is an id of the session book, else a harness session id. The book may not know it yet.
	ses, _ := f.s.links.find(SessionLink{Session: w.Session, HarnessSession: w.Session})
	t := time.NewTimer(max)
	defer t.Stop()
	for {
		if page, took, err := f.takeWaiting(ctx, rec, ses, w); took {
			return page, err
		}
		select {
		case <-ctx.Done():
			return wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{}}, nil
		case <-t.C:
			return wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{}}, nil
		case <-ch:
		}
	}
}

// waitFor gives the time of a feedback wait from the max of its call.
func waitFor(text string) (time.Duration, error) {
	if text == "" {
		return maxWait, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 || d > maxWait {
		return 0, app.Refuse(app.Invalid, "The max is above 0 and at most 25s.")
	}
	return d, nil
}

// takeWaiting claims the oldest batch of the artifact of rec that waits, for the session ses of the call. took is
// false when no batch waits or another path took it.
func (f *Feedback) takeWaiting(ctx context.Context, rec Record, ses wire.DaemonSession, w wire.ArtifactFeedbackWait) (page wire.ArtifactFeedbackPage, took bool, err error) {
	batches, err := f.s.comments.Batches(ctx, art.BatchFilter{Artifact: rec.ID, States: []string{wire.ArtifactDeliveryQueued, wire.ArtifactDeliveryReserved}})
	if err != nil || len(batches) == 0 {
		return page, false, nil
	}
	d := wire.ArtifactDelivery{State: wire.ArtifactDeliveryDone, Path: wire.ArtifactPathWait, Session: cmp.Or(ses.ID, w.Session)}
	if ok, err := f.s.comments.Claim(ctx, batches[0].ID, []string{wire.ArtifactDeliveryQueued, wire.ArtifactDeliveryReserved}, d); err != nil || !ok {
		return page, false, nil
	}
	if w.Session != "" && (ses.ID != "" || w.Harness != "") {
		f.s.linkWait(ctx, rec, ses, w.Session, w.Harness)
	}
	fb, err := f.Show(ctx, batches[0].ID)
	return wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{fb}}, true, err
}

// arrive marks a wait call of the artifact open. The first present waiter of the artifact sends a frame, so the chip
// of the page shows the link live.
func (f *Feedback) arrive(artifact string) chan string {
	f.mu.Lock()
	present := f.presentLocked(artifact)
	ch := make(chan string, 1)
	w := f.waiters[artifact]
	if w == nil {
		w = &waiter{}
		f.waiters[artifact] = w
	}
	w.calls = append(w.calls, ch)
	f.mu.Unlock()
	if !present {
		f.changed(artifact)
	}
	return ch
}

// leave ends a wait call of the artifact. The waiter stays present for waitGrace.
func (f *Feedback) leave(artifact string, ch chan string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.waiters[artifact]
	w.last = f.s.now()
	if i := slices.Index(w.calls, ch); i >= 0 {
		w.calls = slices.Delete(w.calls, i, i+1)
	}
}

// wake tells each open wait of the artifact that a batch waits for it.
func (f *Feedback) wake(artifact, batch string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.waiters[artifact].calls {
		select {
		case ch <- batch:
		default:
		}
	}
}

// present tells if a feedback wait of the artifact is open now, or ended less than waitGrace ago.
func (f *Feedback) present(artifact string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.presentLocked(artifact)
}

func (f *Feedback) presentLocked(artifact string) bool {
	w := f.waiters[artifact]
	return w != nil && (len(w.calls) > 0 || f.s.now().Sub(w.last) < waitGrace)
}

// ended tells if the reservation of the batch is over. A daemon that restarted forgets a reservation, and its waiter.
func (f *Feedback) ended(batch string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	until, ok := f.reserved[batch]
	return !ok || !f.s.now().Before(until)
}

// endWaits forgets each waiter whose last call ended more than waitGrace ago, and sends a frame for its artifact.
func (f *Feedback) endWaits() {
	f.mu.Lock()
	var gone []string
	for id, w := range f.waiters {
		if len(w.calls) == 0 && f.s.now().Sub(w.last) >= waitGrace {
			delete(f.waiters, id)
			gone = append(gone, id)
		}
	}
	f.mu.Unlock()
	for _, id := range gone {
		f.changed(id)
	}
}

// changed sends the frame of the artifact when the daemon knows it.
func (f *Feedback) changed(artifact string) {
	if rec, ok := f.s.book.Get(artifact); ok {
		f.s.changed(rec)
	}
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
func (f *Feedback) Take(ctx context.Context, c sessionhooks.FeedCall) (sessionhooks.FeedItem, bool) {
	batches, err := f.s.comments.Batches(ctx, art.BatchFilter{States: []string{wire.ArtifactDeliveryQueued}})
	if err != nil {
		return sessionhooks.FeedItem{}, false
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
			return sessionhooks.FeedItem{}, false
		}
		return sessionhooks.FeedItem{Batch: b.ID, Text: text}, true
	}
	return sessionhooks.FeedItem{}, false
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
	d.Label = deliveryLabel(d, f.s.links.view(rec.ID, rec.Session))
	message, ids := feedbackMessage(rec, b, list)
	return wire.ArtifactFeedback{Batch: b.ID, Artifact: b.ArtifactID, Name: cmp.Or(rec.Name, b.ArtifactID), Version: b.Version, Count: len(list),
		Comments: ids, Message: message, Delivery: d}, nil
}

// Open gives each batch that has open comments, oldest first, with its message and its delivery. It only reads.
func (f *Feedback) Open(ctx context.Context) (wire.ArtifactFeedbackPage, error) {
	batches, err := f.s.comments.Batches(ctx, art.BatchFilter{Open: true})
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
// queued. It then kicks the check of the anchors of the comments of each artifact: a row that a stop left out is
// filled. Then each pass sends the frame of a link whose state changed, and gives each queued batch to its linked
// session when the session takes typed text. It ends with ctx.
func (f *Feedback) Run(ctx context.Context) error {
	sending := []string{wire.ArtifactDeliverySending}
	if batches, err := f.s.comments.Batches(ctx, art.BatchFilter{States: sending}); err == nil {
		for _, b := range batches {
			f.s.comments.Claim(ctx, b.ID, sending, wire.ArtifactDelivery{State: wire.ArtifactDeliveryQueued})
		}
	}
	for _, rec := range f.s.book.List(Filter{}) {
		f.s.reanchor.Kick(rec.ID)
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

// kick does the work that reads the session book: the frame of a link whose state changed. A reservation that ended
// goes back to queued. Then each queued batch goes to its linked session when the session takes typed text.
func (f *Feedback) kick(ctx context.Context) {
	f.endWaits()
	f.s.checkLinks()
	for _, state := range []string{wire.ArtifactDeliveryReserved, wire.ArtifactDeliveryQueued} {
		batches, err := f.s.comments.Batches(ctx, art.BatchFilter{States: []string{state}})
		if err != nil {
			return
		}
		for _, b := range batches {
			if state == wire.ArtifactDeliveryReserved {
				if !f.ended(b.ID) {
					continue
				}
				if ok, err := f.s.comments.Claim(ctx, b.ID, []string{state}, wire.ArtifactDelivery{State: wire.ArtifactDeliveryQueued}); err != nil || !ok {
					continue
				}
			}
			f.sendRuntime(ctx, b.ArtifactID, b.ID)
		}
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
	message, _ := feedbackMessage(rec, b, list)
	return message, nil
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

// feedbackWaitRoute answers POST /v1/artifacts/{id}/feedback/wait: zero batches or one, after the wait of the body.
func (s *Service) feedbackWaitRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactFeedbackWait
	if !server.Decode(w, r, maxPutBody, "artifact feedback wait: ", &in) {
		return
	}
	server.MarkRead(r.Context())
	page, err := s.feedback.Wait(r.Context(), r.PathValue("id"), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// feedbackOpenRoute answers GET /v1/artifact-feedback?open=1: each batch that has open comments, oldest first.
func (s *Service) feedbackOpenRoute(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("open") != "1" {
		server.Fail(w, app.Refuse(app.Invalid, "Give open=1."))
		return
	}
	page, err := s.feedback.Open(r.Context())
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// feedbackShowRoute answers GET /v1/artifact-feedback/{batch}: one batch. The query crops does nothing: an old
// CLI sends it. The crops come from the crop route.
func (s *Service) feedbackShowRoute(w http.ResponseWriter, r *http.Request) {
	fb, err := s.feedback.Show(r.Context(), r.PathValue("batch"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{fb}})
}
