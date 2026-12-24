package artifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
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
	e := &liveEntry{hub: live.NewHub(s.draftDir(rec.ID)), cancel: cancel, id: rec.ID, tickets: rec.Tickets}
	s.hubs.entries[rec.ID] = e
	// A stream that connects gets the last timeline first.
	e.hub.SendTimeline(s.timeline(rec))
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

// draftFrame sends the frame of a change of a draft, and the timeline that counts the change.
func (s *Service) draftFrame(e *liveEntry) {
	if s.notify != nil {
		s.notify(wire.ArtifactFrame{Type: "artifact", ID: e.id, Tickets: e.tickets, Draft: true})
	}
	if rec, ok := s.book.Get(e.id); ok {
		s.pushTimeline(rec)
	}
}

// liveRoute sends the old live link to the stable link, which shows the newest state. The
// query of the request stays. An unknown token is a 404.
func (s *Service) liveRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if _, ok := s.book.ByToken(token); !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, (&url.URL{Path: "/artifacts/" + token, RawQuery: r.URL.RawQuery}).String(), http.StatusSeeOther)
}

// stateRoute answers whether a draft still waits: its entry file is the starter, or the draft is
// not valid. The waiting page reads it on each files event and loads again when the wait ends.
func (s *Service) stateRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	dir := s.draftDir(rec.ID)
	if _, err := os.Stat(dir); err != nil {
		http.NotFound(w, r)
		return
	}
	waiting := s.waiting(rec)
	if !waiting {
		_, err := artifacts.Check(r.Context(), os.DirFS(dir), artifacts.CheckOptions{})
		var invalid *artifacts.InvalidError
		waiting = errors.As(err, &invalid)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = fmt.Fprintf(w, "{\"waiting\":%t}", waiting)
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

// waitingPage answers the page that a viewer sees while a draft still shows its starter, or
// before its first valid file lands. It listens to the change stream and loads again when the
// state route says that the wait ended.
func (s *Service) waitingPage(w http.ResponseWriter, r *http.Request, rec Record, token string) {
	nonce := randomNonce()
	reload := "/artifacts/" + token + "/events"
	state := "/artifacts/" + token + "/state"
	body := waitingHTML(html.EscapeString(titleOf(rec)), html.EscapeString(rec.Name), reload, state, nonce)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", fmt.Sprintf(
		"default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; connect-src %s %s; img-src data:; base-uri 'none'; form-action 'none'", nonce, reload, state))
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

// stripImport removes each @import rule of a style sheet. The house style starts with a font
// import that the waiting page cannot load.
func stripImport(css []byte) []byte {
	out := make([]byte, 0, len(css))
	for len(css) > 0 {
		i := bytes.Index(css, []byte("@import"))
		if i < 0 {
			return append(out, css...)
		}
		out = append(out, css[:i]...)
		rest := css[i:]
		j := bytes.IndexByte(rest, ';')
		if j < 0 {
			return out
		}
		css = rest[j+1:]
	}
	return out
}

// waitingHTML gives the waiting view of a draft: the header of the host page, the chip that
// says that the newest state is in progress, disabled Share and Export buttons, a spinner and
// two lines of text. A hidden page closes its stream, because a browser permits six connections
// to one host. The name and the title are HTML-escaped by the caller.
func waitingHTML(title, name, reload, state, nonce string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<title>Waiting · ` + title + `</title>
<link rel="icon" type="image/svg+xml" href="` + artifacts.HostIcon(artifacts.HostWaiting) + `">
<style>` + string(stripImport(houseCSS)) + `
html, body { margin: 0; height: 100%; background: var(--t-background); color: var(--t-foreground); font: 13px/1.4 var(--t-font-sans, system-ui, sans-serif); }
.bar { position: relative; display: flex; align-items: center; gap: 8px; padding: 6px 10px; border-bottom: 1px solid var(--t-border); font-size: 13px; }
.bar h1 { margin: 0; font: 600 13px/1.4 var(--os-font-body, var(--t-font-sans, system-ui, sans-serif)); color: var(--t-foreground); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.chip { display: inline-flex; align-items: center; gap: 5px; padding: 1px 7px; border: 1px solid var(--t-border); border-radius: 999px; font-size: 12px; color: var(--t-muted-foreground); white-space: nowrap; }
.chip .live { width: 7px; height: 7px; border-radius: 50%; background: var(--t-ok); }
.spacer { flex: 1; }
.btn { display: inline-flex; align-items: center; gap: 6px; min-height: 28px; padding: 2px 10px; font: inherit; font-size: 13px; color: var(--t-foreground); background: none; border: 1px solid var(--t-border); border-radius: 6px; cursor: pointer; }
.btn:disabled { opacity: .5; cursor: default; }
.wait { position: absolute; inset: 0; display: grid; place-items: center; text-align: center; }
.wait .in { display: grid; justify-items: center; gap: 12px; max-width: 420px; }
.spin { width: 18px; height: 18px; box-sizing: border-box; border: 2px solid var(--t-border); border-top-color: var(--t-primary); border-radius: 50%; animation: spin .8s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) { .spin { animation-duration: 3s; } }
.wait h2 { margin: 0; font: 600 var(--os-step-2, 1.25rem)/1.3 var(--os-font-head, var(--t-font-sans, system-ui, sans-serif)); }
.wait p { margin: 0; color: var(--t-muted-foreground); font-size: 14px; }
</style></head><body>
<header class="bar">
<h1>` + title + `</h1>
<span class="chip"><span class="live" aria-hidden="true"></span>Latest · in progress</span>
<span class="spacer"></span>
<button class="btn" type="button" disabled title="Available after the first edit">Share</button>
<button class="btn" type="button" disabled title="Available after the first edit">Export</button>
</header>
<main class="wait" role="status" aria-busy="true"><div class="in">
<span class="spin" aria-hidden="true"></span>
<h2>Waiting for the first edit</h2>
<p>The agent is writing <b>` + name + `</b>. The page shows here as soon as it has content.</p>
</div></main>
<script nonce="` + nonce + `">let s=null;const check=async()=>{try{const r=await fetch("` + state + `",{cache:"no-store"});if((await r.json()).waiting===false)location.reload();}catch{}};
const follow=()=>{s?.close();s=null;if(document.hidden)return;s=new EventSource("` + reload + `");s.addEventListener("files",check);check();};
document.addEventListener("visibilitychange",follow);follow();</script>
</body></html>`
}
