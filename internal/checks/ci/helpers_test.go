package ci

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var t0 = checkstest.T0()

const sha1 = checkstest.SHA1

// env is a feed, a book and an index on them. online is the answer of the online func.
type env struct {
	t      *testing.T
	feed   *checkstest.Feed
	book   *Book
	x      *Index
	clk    *clock
	mu     sync.Mutex
	online bool
}

func (e *env) isOnline() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.online
}

func (e *env) setOnline(v bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.online = v
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, feed: checkstest.NewFeed(), clk: &clock{t: t0}, online: true}
	var err error
	if e.book, err = Open(filepath.Join(t.TempDir(), "ci.db"), e.clk.now); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.book.Close() })
	e.x = NewIndex(e.feed, e.book, e.isOnline, e.clk.now)
	return e
}

// put writes docs to the feed and reads them into the index.
func (e *env) put(docs ...checks.FeedDoc) {
	e.t.Helper()
	e.feed.Put(docs...)
	e.x.sync()
}
