package artifact

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/live"

	"github.com/oversire/cli/wire"
)

// draftTick is the scan rate of the watcher of a draft.
const draftTick = 250 * time.Millisecond

// draftFrameWindow is the least time between two frames of the draft of one artifact.
const draftFrameWindow = 2 * time.Second

// liveEntry is the stream of the draft of one artifact: the hub of its viewers, the watcher
// of its folder, and the throttle of its frames.
type liveEntry struct {
	hub     *live.Hub
	cancel  context.CancelFunc
	id      string
	tickets []string

	mu        sync.Mutex
	lastFrame time.Time
	trailing  *time.Timer
}

// liveHubs keeps the stream of the draft of each artifact that a viewer listens to.
type liveHubs struct {
	mu      sync.Mutex
	entries map[string]*liveEntry
}

func newLiveHubs() *liveHubs { return &liveHubs{entries: map[string]*liveEntry{}} }

// get gives the entry of the draft of an artifact, and starts its watcher on the first call.
func (s *Service) get(rec Record) *liveEntry {
	s.hubs.mu.Lock()
	defer s.hubs.mu.Unlock()
	if e, ok := s.hubs.entries[rec.ID]; ok {
		return e
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &liveEntry{hub: live.NewHub(), cancel: cancel, id: rec.ID, tickets: rec.Tickets}
	s.hubs.entries[rec.ID] = e
	w := live.NewWatcher(s.draftDir(rec.ID), draftTick)
	changes := make(chan live.Change, 8)
	go func() { _ = w.Run(ctx, changes) }()
	go func() {
		for {
			select {
			case c := <-changes:
				s.publishDraft(e, c)
			case <-ctx.Done():
				return
			}
		}
	}()
	return e
}

// release stops the watcher of an artifact when its last viewer left.
func (s *Service) release(id string) {
	s.hubs.mu.Lock()
	defer s.hubs.mu.Unlock()
	e, ok := s.hubs.entries[id]
	if !ok {
		return
	}
	if e.hub.Clients() > 0 {
		return
	}
	e.cancel()
	delete(s.hubs.entries, id)
}

// publishDraft sends the changed paths to the viewers and sends a draft frame, at most once
// each window. A change inside the window sets a trailing frame.
func (s *Service) publishDraft(e *liveEntry, c live.Change) {
	e.hub.Send(c)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if e.trailing == nil && now.Sub(e.lastFrame) >= draftFrameWindow {
		e.lastFrame = now
		s.draftFrame(e)
		return
	}
	if e.trailing != nil {
		return
	}
	delay := draftFrameWindow - now.Sub(e.lastFrame)
	if delay < 0 {
		delay = 0
	}
	e.trailing = time.AfterFunc(delay, func() {
		e.mu.Lock()
		e.trailing = nil
		e.lastFrame = time.Now()
		e.mu.Unlock()
		s.draftFrame(e)
	})
}

// draftFrame sends the frame of a change of a draft.
func (s *Service) draftFrame(e *liveEntry) {
	if s.notify != nil {
		s.notify(wire.ArtifactFrame{Type: "artifact", ID: e.id, Tickets: e.tickets, Draft: true})
	}
}

// liveRoute serves the host page of the draft of an artifact. An empty or not yet valid draft
// gets a waiting page that loads again on the first files event.
func (s *Service) liveRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(s.draftDir(rec.ID)); err != nil {
		http.NotFound(w, r)
		return
	}
	l, err := s.host.Link(r.Context(), rec.ID+DraftSuffix, 1, "owner", artifacts.DefaultLinkTTL)
	if err != nil {
		s.waitingPage(w, r, rec, token, err)
		return
	}
	cap := strings.TrimSuffix(strings.TrimPrefix(l.HostURL, "/h/"), "/")
	if err := s.host.ServeHost(w, r, cap, artifacts.HostPageOptions{Bridge: "/bridge", Reload: "/artifacts/" + token + "/events"}); err != nil {
		s.waitingPage(w, r, rec, token, err)
	}
}

// eventsRoute serves the SSE stream of the draft of an artifact.
func (s *Service) eventsRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(s.draftDir(rec.ID)); err != nil {
		http.NotFound(w, r)
		return
	}
	e := s.get(rec)
	e.hub.ServeHTTP(w, r)
	s.release(rec.ID)
}

// waitingPage answers the page that a viewer sees before the first file of a draft lands. It
// listens to the change stream and loads again on the first files event.
func (s *Service) waitingPage(w http.ResponseWriter, r *http.Request, rec Record, token string, cause error) {
	var invalid *artifacts.InvalidError
	if !errors.As(cause, &invalid) {
		http.Error(w, "the draft could not be read", http.StatusNotFound)
		return
	}
	nonce := randomNonce()
	reload := "/artifacts/" + token + "/events"
	body := waitingHTML(html.EscapeString(titleOf(rec)), reload, nonce)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", fmt.Sprintf(
		"default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; connect-src %s; base-uri 'none'; form-action 'none'", nonce, reload))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

func titleOf(rec Record) string {
	if rec.Title != "" {
		return rec.Title
	}
	return rec.Name
}

func randomNonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

func waitingHTML(name, reload, nonce string) string {
	return `<!doctype html><html><head><meta charset="utf-8"><title>Waiting for the first file</title>
<style>body{font:15px -apple-system,system-ui,sans-serif;color:#333;padding:40px}</style>
</head><body><p>Waiting for the first file of ` + name + `.</p>
<script nonce="` + nonce + `">const s=new EventSource("` + reload + `");s.addEventListener("files",()=>location.reload());</script>
</body></html>`
}
