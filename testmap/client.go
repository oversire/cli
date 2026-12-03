package testmap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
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

const clientTimeout = 10 * time.Second

// Client reads and writes the maps of home from each daemon. It keeps the maps that it read in a cache file,
// so a daemon that cannot reach home still selects tests.
// On home it reads the book, and it writes through the loopback routes, so each write gives its event.
type Client struct {
	home  Home
	book  *Book
	local string
	cache string
	hc    *http.Client

	mu sync.Mutex
}

// NewClient makes a client. book is nil on a daemon that is never home. local is the loopback base of this daemon.
// cachePath is <data>/testmaps-cache.json.
func NewClient(home Home, book *Book, local, cachePath string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{}
	}
	return &Client{home: home, book: book, local: local, cache: cachePath, hc: hc}
}

type cacheFile struct {
	Maps map[string]wire.TestMap `json:"maps"`
}

func (c cacheFile) maps() []wire.TestMap {
	var out []wire.TestMap
	for _, m := range c.Maps {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b wire.TestMap) int { return strings.Compare(a.Repo, b.Repo) })
	return out
}

func readCache(path string) cacheFile {
	c := cacheFile{Maps: map[string]wire.TestMap{}}
	if path == "" {
		return c
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	if c.Maps == nil {
		c.Maps = map[string]wire.TestMap{}
	}
	return c
}

func (c *Client) remember(m wire.TestMap) {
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

func (c *Client) cached(repo string) (wire.TestMap, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := readCache(c.cache).Maps[repo]
	return m, ok
}

// Map gives the map of repo. When home does not answer, it gives the cached map.
func (c *Client) Map(ctx context.Context, repo string) (wire.TestMap, bool, error) {
	if _, _, self := c.home.MirrorHome(); self && c.book != nil {
		m, ok, err := c.book.Map(repo)
		if err == nil && ok {
			c.remember(m)
		}
		return m, ok, err
	}
	var page wire.TestMapsPage
	err := c.do(ctx, http.MethodGet, "/v1/test-maps", url.Values{"repo": {repo}}, nil, &page)
	if err != nil {
		if Offline(err) {
			m, ok := c.cached(repo)
			return m, ok, nil
		}
		return wire.TestMap{}, false, err
	}
	for _, v := range page.Maps {
		if v.Repo == repo {
			c.remember(v.TestMap)
			return v.TestMap, true, nil
		}
	}
	return wire.TestMap{}, false, nil
}

// Create puts m as revision 1 with the action created and the actor system. A map that exists already wins.
func (c *Client) Create(ctx context.Context, m wire.TestMap) (wire.TestMap, error) {
	var out wire.TestMap
	err := c.do(ctx, http.MethodPut, "/v1/test-maps", url.Values{"repo": {m.Repo}, "actor": {"system"}},
		wire.TestMapPut{Base: 0, State: m.State, Suites: m.Suites}, &out)
	var he *HomeError
	if errors.As(err, &he) && he.Status == http.StatusConflict {
		got, ok, err := c.Map(ctx, m.Repo)
		if err == nil && ok {
			return got, nil
		}
	}
	if err != nil {
		return wire.TestMap{}, err
	}
	c.remember(out)
	return out, nil
}

// PutGraph sends a graph to home.
func (c *Client) PutGraph(ctx context.Context, g wire.TestGraph) error {
	return c.do(ctx, http.MethodPut, "/v1/test-maps/graph", url.Values{"repo": {g.Repo}}, g, nil)
}

// PutUnmapped sends the unmapped count of a checkout to home.
func (c *Client) PutUnmapped(ctx context.Context, repo string, u wire.TestUnmapped) error {
	return c.do(ctx, http.MethodPut, "/v1/test-maps/unmapped", url.Values{"repo": {repo}}, u, nil)
}

// AddSuspect sends a suspect to home.
func (c *Client) AddSuspect(ctx context.Context, repo string, s wire.TestSuspect) error {
	return c.do(ctx, http.MethodPost, "/v1/test-maps/suspects", url.Values{"repo": {repo}}, s, nil)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	base, token, self := c.home.MirrorHome()
	if self {
		base, token = c.local, ""
	}
	if base == "" {
		return &HomeError{Text: "The group has no home."}
	}
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	u := base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if !self {
		req.Header.Set("X-OverSire-Forwarded", "1")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return &HomeError{Text: "home is offline: " + err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("home answered %d", resp.StatusCode)
		}
		return &HomeError{Status: resp.StatusCode, Text: e.Error}
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}
