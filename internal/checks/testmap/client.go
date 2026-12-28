package testmap

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
)

// Home finds the home of the group. fleet.Roster implements it.
type Home interface {
	MirrorHome() (base, token string, self bool)
}

// Offline tells if home did not answer.
func Offline(err error) bool {
	var he *checks.HomeError
	return errors.As(err, &he) && (he.Status == 0 || he.Status >= 502)
}

// Peers calls the /v1 API of a daemon (internal/adapter/peer). A *[]byte out of Do gets the bytes of the answer as
// they came, also of a cut one.
type Peers interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
}

const (
	clientTimeout = 10 * time.Second
	maxHomeReply  = 32 << 20
	// The module does not import net/http.
	statusConflict = 409
	// cacheKind is the kind of the map cache: one document for each repo.
	cacheKind = "checks.testmap.cache"
)

// Client reads and writes the maps of home from each daemon. It keeps the maps that it read in a cache in core.db,
// so a daemon that cannot reach home still selects tests.
// On home it reads the book, and it writes through the loopback routes, so each write gives its event.
type Client struct {
	home   Home
	book   *Book
	local  string
	cache  *store.Docs
	peers  Peers // for the daemon of this machine
	member Peers // for a different home: it marks each call as forwarded
}

// NewClient makes a client. book is nil on a daemon that is never home. local is the loopback base of this daemon.
// db keeps the map cache. forwarded sends the calls of a member.
func NewClient(home Home, book *Book, local string, db *store.DB, peers, forwarded Peers) *Client {
	return &Client{home: home, book: book, local: local, cache: db.Docs(cacheKind), peers: peers, member: forwarded}
}

// cachedMaps gives the maps of the cache, sorted by repo.
func cachedMaps(ctx context.Context, cache *store.Docs) ([]checks.TestMap, error) {
	docs, err := cache.All(ctx)
	if err != nil {
		return nil, err
	}
	var out []checks.TestMap
	for _, d := range docs {
		var m checks.TestMap
		if json.Unmarshal(d.Body, &m) == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

// remember keeps m in the cache. It writes only a map that changed. A cache that cannot be written stays as it is.
func (c *Client) remember(ctx context.Context, m checks.TestMap) {
	ctx = context.WithoutCancel(ctx)
	body, err := json.Marshal(m)
	if err != nil {
		return
	}
	var old json.RawMessage
	if _, err := c.cache.Get(ctx, m.Repo, &old); err == nil && bytes.Equal(old, body) {
		return
	}
	if err := c.cache.Put(ctx, m.Repo, json.RawMessage(body)); err != nil {
		slog.WarnContext(ctx, "testmap: cannot keep the map", "repo", m.Repo, "err", err)
	}
}

func (c *Client) cached(ctx context.Context, repo string) (checks.TestMap, bool) {
	var m checks.TestMap
	ok, err := c.cache.Get(context.WithoutCancel(ctx), repo, &m)
	return m, ok && err == nil
}

// Map gives the map of repo. When home does not answer, it gives the cached map.
func (c *Client) Map(ctx context.Context, repo string) (checks.TestMap, bool, error) {
	if _, _, self := c.home.MirrorHome(); self && c.book != nil {
		m, ok, err := c.book.Map(repo)
		if err == nil && ok {
			c.remember(ctx, m)
		}
		return m, ok, err
	}
	var page checks.TestMapsPage
	err := c.do(ctx, "GET", "/v1/test-maps", url.Values{"repo": {repo}}, nil, &page)
	if err != nil {
		if Offline(err) {
			m, ok := c.cached(ctx, repo)
			return m, ok, nil
		}
		return checks.TestMap{}, false, err
	}
	for _, v := range page.Maps {
		if v.Repo == repo {
			c.remember(ctx, v.TestMap)
			return v.TestMap, true, nil
		}
	}
	return checks.TestMap{}, false, nil
}

// Create puts m as revision 1 with the action created and the actor system. A map that exists already wins.
func (c *Client) Create(ctx context.Context, m checks.TestMap) (checks.TestMap, error) {
	var out checks.TestMap
	err := c.do(ctx, "PUT", "/v1/test-maps", url.Values{"repo": {m.Repo}, "actor": {"system"}},
		checks.TestMapPut{Base: 0, State: m.State, Suites: m.Suites}, &out)
	var he *checks.HomeError
	if errors.As(err, &he) && he.Status == statusConflict {
		got, ok, err := c.Map(ctx, m.Repo)
		if err == nil && ok {
			return got, nil
		}
	}
	if err != nil {
		return checks.TestMap{}, err
	}
	c.remember(ctx, out)
	return out, nil
}

// PutGraph sends a graph to home.
func (c *Client) PutGraph(ctx context.Context, g checks.TestGraph) error {
	return c.do(ctx, "PUT", "/v1/test-maps/graph", url.Values{"repo": {g.Repo}}, g, nil)
}

// PutUnmapped sends the unmapped count of a checkout to home.
func (c *Client) PutUnmapped(ctx context.Context, repo string, u checks.TestUnmapped) error {
	return c.do(ctx, "PUT", "/v1/test-maps/unmapped", url.Values{"repo": {repo}}, u, nil)
}

// AddSuspect sends a suspect to home.
func (c *Client) AddSuspect(ctx context.Context, repo string, s checks.TestSuspect) error {
	return c.do(ctx, "POST", "/v1/test-maps/suspects", url.Values{"repo": {repo}}, s, nil)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	base, token, self := c.home.MirrorHome()
	peers := c.member
	if self {
		base, token, peers = c.local, "", c.peers
	}
	if base == "" {
		return &checks.HomeError{Text: "The group has no home."}
	}
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	u := base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var data []byte
	err := peers.Do(ctx, method, u, token, body, &data)
	var remote *app.RemoteError
	switch {
	case errors.As(err, &remote):
		return &checks.HomeError{Status: remote.Code, Text: cmp.Or(remote.Text, fmt.Sprintf("home answered %d", remote.Code))}
	case errors.Is(err, app.ErrDown):
		var noAnswer *url.Error
		if errors.As(err, &noAnswer) {
			err = noAnswer // the text has no words of Peers
		}
		return &checks.HomeError{Text: "home is offline: " + err.Error()}
	case err != nil && !errors.Is(err, app.ErrBadAnswer):
		return err
	}
	// A cut answer is good when the part that came holds the value.
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data[:min(len(data), maxHomeReply)], out)
}
