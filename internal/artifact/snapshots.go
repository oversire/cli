package artifact

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"
)

// snapshotTTL is how long a key of a snapshot opens its copy.
const snapshotTTL = 2 * time.Minute

// snapshots keeps the keys of the copies of the DOM that the browser sends with a comment
// (DOMSnapshot), until the crop renders them. Each copy is a file of its JSON. A key opens one
// copy one time, from loopback only. The data is private: it never goes into a comment, an event
// or the cloud.
type snapshots struct {
	mu    sync.Mutex
	byKey map[string]snapshotEntry
	now   func() time.Time
}

// snapshotEntry is one copy of the DOM: its file, its HTML, the width of its frame, the URL of the folder of its
// page, and the end of its key.
type snapshotEntry struct {
	path, base string
	HTML       string
	Viewport   artifacts.Size
	expires    time.Time
}

// mint keeps the copy at path for one render. base is the URL of the folder of the page of the
// copy, with a slash at its end, so the copy loads the files of that page. It gives the key.
func (s *snapshots) mint(path, base string) string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	key := hex.EncodeToString(raw[:])
	s.mu.Lock()
	s.byKey[key] = snapshotEntry{path: path, base: base, expires: s.now().Add(snapshotTTL)}
	s.mu.Unlock()
	return key
}

// take gives the copy of a key one time.
func (s *snapshots) take(key string) (path, base string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byKey[key]
	delete(s.byKey, key)
	if !ok || !s.now().Before(e.expires) {
		return "", "", false
	}
	return e.path, e.base, true
}

// TakeDOMCopy gives the file and the folder URL of the copy of the DOM of a key, and ends the key. ok is false for
// an unknown key, a used key and an old key.
func (s *Service) TakeDOMCopy(key string) (path, base string, ok bool) { return s.snapshots.take(key) }
