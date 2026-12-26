package artifact

import (
	"sync"

	artifacts "github.com/trebi-ai/trebi-artifacts"
)

// commentHub is the stream of the tray: one list of subscribers for each artifact. A subscriber
// with a full channel drops a frame: the next frame makes the page read the list again.
type commentHub struct {
	mu   sync.Mutex
	subs map[string]map[chan artifacts.CommentChange]struct{}
}

func newCommentHub() *commentHub {
	return &commentHub{subs: map[string]map[chan artifacts.CommentChange]struct{}{}}
}

// publish gives a change to each open stream of the artifact id.
func (h *commentHub) publish(id string, ch artifacts.CommentChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs[id] {
		select {
		case sub <- ch:
		default:
		}
	}
}

// WatchComments gives the changes of the comments of the artifact id, until the caller calls stop.
func (s *Service) WatchComments(id string) (changes <-chan artifacts.CommentChange, stop func()) {
	h, sub := s.commentHub, make(chan artifacts.CommentChange, 1)
	h.mu.Lock()
	if h.subs[id] == nil {
		h.subs[id] = map[chan artifacts.CommentChange]struct{}{}
	}
	h.subs[id][sub] = struct{}{}
	h.mu.Unlock()
	return sub, func() {
		h.mu.Lock()
		delete(h.subs[id], sub)
		if len(h.subs[id]) == 0 {
			delete(h.subs, id)
		}
		h.mu.Unlock()
	}
}
