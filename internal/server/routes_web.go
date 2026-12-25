package server

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	maxHandoff      = 64 << 10
	keepHandoff     = 10 * time.Minute
	maxKeptHandoffs = 20
)

// Handoffs passes a text from one screen to another one time (OVERSIRE-1323): for example from the shim to the page
// that it opens. The text stays in memory. No log, event or error holds it.
type Handoffs struct {
	now  func() time.Time
	mu   sync.Mutex
	list []handoff // the oldest first
}

type handoff struct {
	id, text string
	at       time.Time
}

// handoffText is the Handoff of notice.json.
type handoffText struct {
	Text string `json:"text"`
}

func NewHandoffs(now func() time.Time) *Handoffs { return &Handoffs{now: now} }

// Routes gives POST /v1/handoff and GET /v1/handoff/{id}. The text is for this daemon only.
func (h *Handoffs) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/handoff", Access: Member, Handle: h.post},
		{Pattern: "GET /v1/handoff/{id}", Access: Member, Handle: h.get},
	}
}

func (h *Handoffs) post(w http.ResponseWriter, r *http.Request) {
	var body handoffText
	// The JSON of a text has more bytes than the text.
	if err := ReadJSON(r, 8*maxHandoff, &body); err != nil || body.Text == "" || len(body.Text) > maxHandoff {
		WriteError(w, http.StatusBadRequest, "The body needs a text of 64 KB or less.")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"id": h.put(body.Text)})
}

func (h *Handoffs) get(w http.ResponseWriter, r *http.Request) {
	text, ok := h.take(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "This text is gone.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, handoffText{text})
}

// drop removes the texts that are too old. The caller holds the lock.
func (h *Handoffs) drop() {
	h.list = slices.DeleteFunc(h.list, func(t handoff) bool { return h.now().Sub(t.at) >= keepHandoff })
}

// put keeps a text and gives its id. A new text over the limit removes the oldest one.
func (h *Handoffs) put(text string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop()
	b := make([]byte, 16)
	_, _ = rand.Read(b) // Read does not fail
	id := "h-" + hex.EncodeToString(b)
	h.list = append(h.list, handoff{id, text, h.now()})
	h.list = h.list[max(0, len(h.list)-maxKeptHandoffs):]
	return id
}

// take gives a text and removes it.
func (h *Handoffs) take(id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop()
	i := slices.IndexFunc(h.list, func(t handoff) bool { return t.id == id })
	if i < 0 {
		return "", false
	}
	text := h.list[i].text
	h.list = slices.Delete(h.list, i, i+1)
	return text, true
}
