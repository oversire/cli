package artifact

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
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

// route answers GET /artifact-snapshots/{key}: the copy of the DOM with no script, so the page
// shows the state of the screen and runs nothing. It answers 404 for a request that is not from
// loopback, an unknown key, a used key or an old key.
func (s *snapshots) route(w http.ResponseWriter, r *http.Request) {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err != nil || !ap.Addr().Unmap().IsLoopback() {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	e, ok := s.byKey[r.PathValue("key")]
	delete(s.byKey, r.PathValue("key"))
	if ok && !s.now().Before(e.expires) {
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	var snap artifacts.DOMSnapshot
	if raw, err := os.ReadFile(e.path); err != nil || json.Unmarshal(raw, &snap) != nil {
		http.NotFound(w, r)
		return
	}
	u, _ := url.Parse(e.base)
	origin := u.Scheme + "://" + u.Host
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", fmt.Sprintf("sandbox; default-src 'none'; script-src 'none'; style-src %s %s/_t/ 'unsafe-inline'; img-src %s data:; font-src %s %s/_t/ data:",
		e.base, origin, e.base, e.base, origin))
	_, _ = w.Write(withBase([]byte(snap.HTML), []byte(e.base)))
}

// withBase puts <base href> first in the head of an HTML document.
func withBase(doc, base []byte) []byte {
	lower := bytes.ToLower(doc)
	for _, tag := range []string{"<head>", "<head ", "<html>", "<html "} {
		i := bytes.Index(lower, []byte(tag))
		if i < 0 {
			continue
		}
		j := bytes.IndexByte(lower[i:], '>')
		if j < 0 {
			continue
		}
		out := make([]byte, 0, len(doc)+len(base)+16)
		out = append(out, doc[:i+j+1]...)
		out = append(out, `<base href="`...)
		out = append(out, base...)
		out = append(out, `">`...)
		return append(out, doc[i+j+1:]...)
	}
	return doc
}
