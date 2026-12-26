package orca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/session"
)

// TabBook keeps the Orca tab of each tab key: the main workspace, the tab id and the title. It is a JSON
// file, so a tab is found again after a restart of the daemon. One lock for each key lets one start of a tab run at a time.
type TabBook struct {
	path string

	mu    sync.Mutex // the file
	locks map[string]*keyLock
}

// tabEntry is one tab of the book.
type tabEntry struct {
	Worktree string `json:"worktree"` // the id of the main workspace
	TabID    string `json:"tabId"`
	Title    string `json:"title"`
}

// bookFile is the JSON of the book.
type bookFile struct {
	Tabs map[string]tabEntry `json:"tabs"`
}

func NewTabBook(path string) *TabBook {
	return &TabBook{path: path, locks: map[string]*keyLock{}}
}

// keyLock is the lock of one tab key. uses counts the holder and the waiters, so the map stays small.
type keyLock struct {
	mu   sync.Mutex
	uses int
}

// lock lets one start of the tab key run at a time.
func (b *TabBook) lock(key string) (unlock func()) {
	b.mu.Lock()
	l := b.locks[key]
	if l == nil {
		l = &keyLock{}
		b.locks[key] = l
	}
	l.uses++
	b.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		b.mu.Lock()
		if l.uses--; l.uses == 0 {
			delete(b.locks, key)
		}
		b.mu.Unlock()
	}
}

// get gives the tab of the key.
func (b *TabBook) get(key string) (tabEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tabs, err := b.read()
	if err != nil {
		return tabEntry{}, false
	}
	e, ok := tabs[key]
	return e, ok
}

// put keeps the tab of the key.
func (b *TabBook) put(key string, e tabEntry) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	tabs, err := b.read()
	if err != nil {
		return err
	}
	tabs[key] = e
	return b.write(tabs)
}

// forget removes each tab with the tab id.
func (b *TabBook) forget(tabID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	tabs, err := b.read()
	if err != nil {
		return err
	}
	for key, e := range tabs {
		if e.TabID == tabID {
			delete(tabs, key)
		}
	}
	return b.write(tabs)
}

// tabIDs gives the ids of the tabs of the workspace in the book.
func (b *TabBook) tabIDs(worktree string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	tabs, err := b.read()
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range tabs {
		if e.Worktree == worktree && e.TabID != "" {
			ids = append(ids, e.TabID)
		}
	}
	return ids
}

// read gives the tabs of the file. A missing file has no tabs.
func (b *TabBook) read() (map[string]tabEntry, error) {
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]tabEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f bookFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("orca tabs %s: %w", b.path, err)
	}
	if f.Tabs == nil {
		f.Tabs = map[string]tabEntry{}
	}
	return f.Tabs, nil
}

// write saves the tabs in a new file and moves it over the old one.
func (b *TabBook) write(tabs map[string]tabEntry) error {
	raw, err := json.MarshalIndent(bookFile{Tabs: tabs}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.path)
}

// WithTabs makes the driver open tab starts as panes of a tab of the main workspace. The book keeps the tabs.
func (o *Orca) WithTabs(b *TabBook) *Orca {
	o.tabs = b
	return o
}

// layouts is `visualLayouts` of terminal list: one entry for each workspace with terminals.
// root is a tab, or a split of tabs.
type layouts []struct {
	Root tabLayout `json:"root"`
}

type tabLayout struct {
	TabID  string     `json:"tabId"`
	Title  string     `json:"title"`
	First  *tabLayout `json:"first"`
	Second *tabLayout `json:"second"`
}

func (l layouts) tabs() []tabLayout {
	var out []tabLayout
	for _, e := range l {
		out = append(out, e.Root.tabs()...)
	}
	return out
}

func (t *tabLayout) tabs() []tabLayout {
	if t == nil {
		return nil
	}
	if t.TabID != "" {
		return []tabLayout{*t}
	}
	return append(t.First.tabs(), t.Second.tabs()...)
}

// inTab tells if the pane is in the tab. terminal list can give pty ids where terminal create gave a
// stable id, so the pane key counts too.
func (t terminal) inTab(tabID string) bool {
	return tabID != "" && (t.TabID == tabID || strings.HasPrefix(t.paneKey(), tabID+":"))
}

// findTab gives a live pane of the tab of t in the main workspace main, or "" when Orca has no such tab.
// A tab that the book knows is used. Else a tab with the title of t goes into the book.
func (o *Orca) findTab(ctx context.Context, main string, t session.LaunchTab) (string, error) {
	var list struct {
		Terminals []terminal `json:"terminals"`
		Layouts   layouts    `json:"visualLayouts"`
	}
	if err := o.callInto(ctx, 20*time.Second, &list, "terminal", "list", "--worktree", "id:"+main, "--include-visual-layouts"); err != nil {
		return "", err
	}
	pane := func(tabID string) string {
		for _, term := range list.Terminals {
			if term.Handle != "" && term.inTab(tabID) {
				return term.Handle
			}
		}
		return ""
	}
	if e, ok := o.tabs.get(t.Key); ok {
		if h := pane(e.TabID); h != "" {
			return h, nil
		}
	}
	for _, tab := range list.Layouts.tabs() {
		if tab.Title != t.Title {
			continue
		}
		if h := pane(tab.TabID); h != "" {
			if err := o.tabs.put(t.Key, tabEntry{Worktree: main, TabID: tab.TabID, Title: t.Title}); err != nil {
				o.log.WarnContext(ctx, "orca: tab book", "err", err)
			}
			return h, nil
		}
	}
	return "", nil
}

// splitPane splits a new pane in the tab of the pane handle and runs command in it. A timeout of Orca
// does not mean that the pane failed: the call runs again for the pane id that Orca gives.
func (o *Orca) splitPane(ctx context.Context, handle, command string) (terminal, error) {
	args := []string{"terminal", "split", "--terminal", handle, "--direction", "vertical"}
	if command != "" {
		args = append(args, "--command", command)
	}
	args = append(args, "--keep-open")
	raw, err := o.call(ctx, 30*time.Second, args...)
	var e *Error
	if errors.As(err, &e) && e.LeafID != "" {
		o.log.InfoContext(ctx, "orca: the split timed out; wait for the pane", "leaf", e.LeafID)
		raw, err = o.call(ctx, 30*time.Second, append(args, "--retry-split", e.LeafID)...)
	}
	if err != nil {
		return terminal{}, err
	}
	var made struct {
		Split    terminal `json:"split"`
		Terminal terminal `json:"terminal"`
	}
	if err := json.Unmarshal(raw, &made); err != nil {
		return terminal{}, fmt.Errorf("orca terminal split: %w", err)
	}
	t := made.Split
	if t.Handle == "" {
		t = made.Terminal
	}
	if t.Handle == "" {
		return terminal{}, errors.New("Orca made no pane.") //nolint:staticcheck // a person reads the text
	}
	return t, nil
}

// paneTitle sets the title of one pane. It needs the Orca desktop.
func (o *Orca) paneTitle(ctx context.Context, handle, title string) error {
	_, err := o.call(ctx, 20*time.Second, "terminal", "set-pane-title", "--terminal", handle, "--title", title)
	return err
}

// tabTerminal makes the pane of a tab start. The tab of the key is found in the book and in the live
// terminals of the main workspace: an open tab gets a split, and a missing tab is made. The pane gets
// the title r.Title. An empty command gives a shell pane. The session belongs to the main workspace.
func (o *Orca) tabTerminal(ctx context.Context, r session.LaunchRequest, command string) (terminal, error) {
	if o.tabs == nil {
		return terminal{}, errors.New("This Orca driver has no book of tabs, so it cannot open a tab.") //nolint:staticcheck // a person reads the text
	}
	main, err := o.mainWorkspace(ctx, r.Repo)
	if err != nil {
		return terminal{}, err
	}
	unlock := o.tabs.lock(r.Tab.Key)
	defer unlock()
	handle, err := o.findTab(ctx, main, *r.Tab)
	if err != nil {
		return terminal{}, err
	}
	var t terminal
	if handle != "" {
		if t, err = o.splitPane(ctx, handle, command); err != nil {
			return terminal{}, err
		}
	} else {
		if t, err = o.createTerminal(ctx, "id:"+main, r.Tab.Title, command); err != nil {
			return terminal{}, err
		}
		if err := o.tabs.put(r.Tab.Key, tabEntry{Worktree: main, TabID: t.TabID, Title: r.Tab.Title}); err != nil {
			o.log.WarnContext(ctx, "orca: tab book", "err", err)
		}
	}
	t.Worktree = main
	if err := o.paneTitle(ctx, t.Handle, r.Title); err != nil {
		o.log.WarnContext(ctx, "orca: pane title", "terminal", t.Handle, "err", err)
	}
	return t, nil
}

// forgetEmptyTab removes the tabs of the workspace of s that have no live pane. Orca closes a tab when its last pane closes.
func (o *Orca) forgetEmptyTab(ctx context.Context, s session.SessionRef) {
	if o.tabs == nil {
		return
	}
	ids := o.tabs.tabIDs(s.Workspace.ID)
	if len(ids) == 0 {
		return
	}
	var list struct {
		Terminals []terminal `json:"terminals"`
	}
	if err := o.callInto(ctx, 20*time.Second, &list, "terminal", "list", "--worktree", "id:"+s.Workspace.ID); err != nil {
		return
	}
	for _, id := range ids {
		if slices.ContainsFunc(list.Terminals, func(t terminal) bool { return t.Handle != "" && t.inTab(id) }) {
			continue
		}
		if err := o.tabs.forget(id); err != nil {
			o.log.WarnContext(ctx, "orca: tab book", "err", err)
		}
	}
}
