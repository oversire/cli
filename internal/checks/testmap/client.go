package testmap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
)

// Home finds the home of the group. group.Store implements it.
type Home interface {
	MirrorHome() (base, token string, self bool)
}

// HomeError is an error answer of home. Status 0 means that home did not answer.
type HomeError struct {
	Status int
	Text   string
}

func (e *HomeError) Error() string { return e.Text }

// Offline tells if home did not answer.
func Offline(err error) bool {
	var he *HomeError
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
)

// Client reads and writes the maps of home from each daemon. It keeps the maps that it read in a cache file,
// so a daemon that cannot reach home still selects tests.
// On home it reads the book, and it writes through the loopback routes, so each write gives its event.
type Client struct {
	home   Home
	book   *Book
	local  string
	cache  string
	peers  Peers // for the daemon of this machine
	member Peers // for a different home: it marks each call as forwarded

	mu sync.Mutex
}

// NewClient makes a client. book is nil on a daemon that is never home. local is the loopback base of this daemon.
// cachePath is <data>/testmaps-cache.json. forwarded sends the calls of a member.
func NewClient(home Home, book *Book, local, cachePath string, peers, forwarded Peers) *Client {
	return &Client{home: home, book: book, local: local, cache: cachePath, peers: peers, member: forwarded}
}

type cacheFile struct {
	Maps map[string]checks.TestMap `json:"maps"`
}

func (c cacheFile) maps() []checks.TestMap {
	var out []checks.TestMap
	for _, m := range c.Maps {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b checks.TestMap) int { return strings.Compare(a.Repo, b.Repo) })
	return out
}

func readCache(path string) cacheFile {
	c := cacheFile{Maps: map[string]checks.TestMap{}}
	if path == "" {
		return c
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	if c.Maps == nil {
		c.Maps = map[string]checks.TestMap{}
	}
	return c
}

func (c *Client) remember(m checks.TestMap) {
	if c.cache == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f := readCache(c.cache)
	f.Maps[m.Repo] = m
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(c.cache), 0o700)
	tmp := c.cache + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, c.cache)
	}
}

func (c *Client) cached(repo string) (checks.TestMap, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := readCache(c.cache).Maps[repo]
	return m, ok
}

// Map gives the map of repo. When home does not answer, it gives the cached map.
func (c *Client) Map(ctx context.Context, repo string) (checks.TestMap, bool, error) {
	if _, _, self := c.home.MirrorHome(); self && c.book != nil {
		m, ok, err := c.book.Map(repo)
		if err == nil && ok {
			c.remember(m)
		}
		return m, ok, err
	}
	var page checks.TestMapsPage
	err := c.do(ctx, "GET", "/v1/test-maps", url.Values{"repo": {repo}}, nil, &page)
	if err != nil {
		if Offline(err) {
			m, ok := c.cached(repo)
			return m, ok, nil
		}
		return checks.TestMap{}, false, err
	}
	for _, v := range page.Maps {
		if v.Repo == repo {
			c.remember(v.TestMap)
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
	var he *HomeError
	if errors.As(err, &he) && he.Status == statusConflict {
		got, ok, err := c.Map(ctx, m.Repo)
		if err == nil && ok {
			return got, nil
		}
	}
	if err != nil {
		return checks.TestMap{}, err
	}
	c.remember(out)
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
		return &HomeError{Text: "The group has no home."}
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
		return &HomeError{Status: remote.Code, Text: cmp.Or(remote.Text, fmt.Sprintf("home answered %d", remote.Code))}
	case errors.Is(err, app.ErrDown):
		var noAnswer *url.Error
		if errors.As(err, &noAnswer) {
			err = noAnswer // the text has no words of Peers
		}
		return &HomeError{Text: "home is offline: " + err.Error()}
	case err != nil && !errors.Is(err, app.ErrBadAnswer):
		return err
	}
	// A cut answer is good when the part that came holds the value.
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data[:min(len(data), maxHomeReply)], out)
}
