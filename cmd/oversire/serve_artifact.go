package main

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/artifact"
	art "github.com/oversire/cli/internal/artifact"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/ask"
	webui "github.com/oversire/cli/web"
)

// buildArtifacts builds the artifacts and the link opener.
func (c *cli) buildArtifacts(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, reg, serveCfg, accounts := p.cfg, p.data, p.pageSignals, p.reg, p.serveCfg, p.accounts
	book, capt, ingest, screen, store, syncer := p.book, p.capt, p.ingest, p.screen, p.store, p.syncer
	prefs, web, srv, acts := p.prefs, p.web, p.srv, p.acts
	// The artifacts of the daemon: the store, the This Mac host page, the comments and the routes.
	artifactsDir := filepath.Join(data, "artifacts")
	var artifactSvc *artifact.Service
	artComments, err := art.OpenCommentStore(artifactsDir, time.Now, func(ch art.CommentChange) {
		if artifactSvc != nil {
			artifactSvc.CommentChanged(ch)
		}
	})
	if err != nil {
		return err
	}
	shares, err := artifact.NewShareBook(filepath.Join(artifactsDir, "shares.json"), time.Now)
	if err != nil {
		return err
	}
	// The page features of This Mac (OVERSIRE-1007): the documents, the uploads and the reader.
	pageData, err := art.OpenPageData(artifactsDir, time.Now)
	if err != nil {
		return err
	}
	artHost, artStore, err := artifact.NewHost(artifactsDir, artifact.HostParts{
		Comments: artComments,
		// The service is built after the host: the closure reads it at the first call.
		Allow: func(ctx context.Context, c artifacts.Cap) error {
			if artifactSvc == nil {
				return nil
			}
			return artifactSvc.AllowCap(ctx, c)
		},
		Handlers: map[artifacts.Capability]artifacts.Handler{
			artifacts.CapDB:     pageData,
			artifacts.CapAssets: pageData.Assets(),
			artifacts.CapUser:   art.User{Name: art.OwnerName()},
		},
	})
	if err != nil {
		return err
	}
	// The asker comes before the artifact service: the link of an artifact asks it who can get a message.
	asker := ask.NewAsker(book, screen, reg, time.Now)
	// The renderer of an export loads the page from the loopback port of this daemon.
	artifactSvc, err = artifact.NewService(artifact.Deps{Root: artifactsDir, Store: artStore, Host: artHost, Machine: cfg.Machine(),
		Home:     func() string { _, home := store.Info(); return home },
		Group:    store,
		Loopback: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())),
		Web:      web.Get, Link: ticketLink(acts, cfg.Machine()), Events: capt, Accounts: accounts, Clock: time.Now, Shares: shares,
		Changed:  func() { pageSignals.Changed(webserver.SignalArtifacts) },
		Sessions: book, Sender: asker, Comments: artComments})
	if err != nil {
		return err
	}
	// The hooks of Claude Code and the OpenCode plugin take a batch of comments from the artifact service.
	ingest.WithInbox(artifactSvc.Feedback())
	prefs.shareTargets(artifactSvc, syncer)
	artifactRoutes := artifact.NewRoutes(artifactSvc)
	srv.Handle(artifactRoutes.Routes()...)
	srv.Handle(webserver.SessionAccountRoutes(accounts)...)
	srv.HandleWeb([]string{"/a/", "/_t/", "/h/", "/artifacts/", "/artifact-snapshots/", "/share/", "/bridge", "/bridge/confirm"}, artifactRoutes.Web())
	srv.HandleWeb([]string{"/ui/", "/{$}"}, webui.NewHandler(webui.Dist(), srv.PageOrigin))
	opener := webserver.NewOpener(srv, store, capt, time.Now)
	opener.Log = c.log
	opener.Home = func() (string, bool) { base, _, self := store.MirrorHome(); return base, self }
	srv.Handle(opener.Routes()...)
	srv.Web = web.Get
	p.artifactsDir, p.artifactSvc, p.asker = artifactsDir, artifactSvc, asker
	return nil
}
