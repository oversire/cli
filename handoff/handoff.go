// Package handoff passes a text from one screen to another one time (OVERSIRE-1323): for example from the shim to the
// page that it opens. The text stays in memory. No log, event or error holds it.
package handoff

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxText = 64 << 10
	keepFor = 10 * time.Minute
	maxKept = 20
)

// Store holds the texts that wait for their one read.
type Store struct {
	now  func() time.Time
	mu   sync.Mutex
	list []text // the oldest first
}

type text struct {
	wire.Handoff
	id string
	at time.Time
}

func New(now func() time.Time) *Store { return &Store{now: now} }

// drop removes the texts that are too old. The caller holds the lock.
func (s *Store) drop() {
	s.list = slices.DeleteFunc(s.list, func(t text) bool { return s.now().Sub(t.at) >= keepFor })
}

// Put keeps a text and gives its id. A new text over the limit removes the oldest one.
func (s *Store) Put(h wire.Handoff) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := "h-" + hex.EncodeToString(b)
	s.list = append(s.list, text{h, id, s.now()})
	s.list = s.list[max(0, len(s.list)-maxKept):]
	return id
}

// Take gives a text and removes it.
func (s *Store) Take(id string) (wire.Handoff, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop()
	i := slices.IndexFunc(s.list, func(t text) bool { return t.id == id })
	if i < 0 {
		return wire.Handoff{}, false
	}
	h := s.list[i].Handoff
	s.list = slices.Delete(s.list, i, i+1)
	return h, true
}

// Routes gives POST /v1/handoff and GET /v1/handoff/{id}. The text is for this daemon only.
func (s *Store) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/handoff", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			var h wire.Handoff
			// The JSON of a text has more bytes than the text.
			if err := server.ReadJSON(r, 8*maxText, &h); err != nil || h.Text == "" || len(h.Text) > maxText {
				server.WriteError(w, http.StatusBadRequest, "The body needs a text of 64 KB or less.")
				return
			}
			server.WriteJSON(w, http.StatusOK, wire.HandoffRef{ID: s.Put(h)})
		}},
		{Pattern: "GET /v1/handoff/{id}", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			h, ok := s.Take(r.PathValue("id"))
			if !ok {
				server.WriteError(w, http.StatusNotFound, "This text is gone.")
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			server.WriteJSON(w, http.StatusOK, h)
		}},
	}
}
