package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/catalog"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/lease"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// homeSettings keeps the settings book of this machine and its doc in the mirror (OVERSIRE-1253).
type homeSettings struct {
	c       *cli
	book    *settings.Book
	mirrors *mirror.Store
	keeper  *lease.Keeper
	// The doc needs these parts. serve sets them before the first write.
	feed     *docs.Book
	desk     *vendors.Desk
	accounts *vendors.Accounts
	registry *provider.Registry
}

// openSettings opens the book. A new book takes the values that the app has on this machine.
func (c *cli) openSettings(machine string, rows settings.Rows, mirrors *mirror.Store, keeper *lease.Keeper) *homeSettings {
	book, err := settings.Open(settings.Options{Path: c.paths.Settings(), Machine: machine, Rows: rows, Log: c.log})
	if err != nil {
		c.log.Warn("settings: the daemon keeps the file and refuses each change", "err", err)
	}
	h := &homeSettings{c: c, book: book, mirrors: mirrors, keeper: keeper}
	if !book.Usable() {
		h.importDoc()
	}
	// A daemon with a home override (a test or a second daemon) does not read the config of the app.
	app := ""
	if config.Home() == "" {
		app = filepath.Join(filepath.Dir(c.paths.Dir), "config.json")
	}
	if err := book.ImportEngine(app); err != nil {
		c.log.Warn("settings: import the AI engine", "err", err)
	}
	return h
}

// importDoc takes the settings doc that an app put in the mirror.
func (h *homeSettings) importDoc() {
	d, ok := h.mirrors.Doc(wire.MirrorSettings, "home")
	if !ok || d.Deleted {
		return
	}
	if _, err := h.book.Import(d.Body); err != nil {
		h.c.log.Warn("settings: import the doc of the app", "err", err)
	}
}

// openCatalog makes the catalog book. A book with no cache takes the lists of the last catalog doc.
func (h *homeSettings) openCatalog(path string, put func(context.Context, json.RawMessage) error) *catalog.Book {
	book := catalog.New(catalog.Options{Path: path, Vendors: h.desk, Settings: h.book, Put: put, Log: h.c.log})
	if d, ok := h.mirrors.Doc(wire.MirrorCatalog, "home"); ok && !d.Deleted {
		book.Import(d.Body)
	}
	return book
}

// write puts the settings doc in the mirror, while the daemon owns.
func (h *homeSettings) write(ctx context.Context) {
	if h.feed == nil || !h.keeper.Owns() {
		return
	}
	body := h.book.Doc(h.summaries(ctx))
	if body == nil {
		return
	}
	err := h.feed.PutSettings(ctx, body)
	if err != nil && !errors.Is(err, mirror.ErrAppReads) {
		h.c.log.Warn("settings: write the doc", "err", err)
	}
}

// summaries gives one entry for each vendor with an account, as AccountSummary.list of the app.
func (h *homeSettings) summaries(ctx context.Context) []settings.AccountSummary {
	records := h.accounts.List()
	var out []settings.AccountSummary
	for _, layer := range []provider.Layer{provider.LayerTracker, provider.LayerCodeHost, provider.LayerCI} {
		for _, d := range h.registry.Descriptors(layer) {
			var ids, problems []string
			caps := []string{}
			for _, r := range records {
				if r.Account.Provider != d.ID {
					continue
				}
				ids = append(ids, r.Account.ID)
				if state, _, problem := h.desk.State(r.Account); state == "failed" {
					problems = append(problems, r.Account.ID+": "+problem)
				}
				if p, err := h.desk.Provider(ctx, r.Account); err == nil {
					for _, c := range provider.Capabilities(p) {
						caps = append(caps, string(c))
					}
				}
			}
			if len(ids) == 0 {
				continue
			}
			slices.Sort(caps)
			out = append(out, settings.AccountSummary{Kind: string(layer), Provider: d.ID, DisplayName: d.Name,
				Detail: strings.Join(ids, ", "), Status: cmp.Or(strings.Join(problems, " · "), "ok"), Features: slices.Compact(caps)})
		}
	}
	return out
}
