package artifact

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

// Share is a share link in the book of the daemon. The token stays in the book; the URL is
// made at read time, from the scope of the share and the web base of the daemon.
type Share struct {
	wire.ArtifactShare
	Token string `json:"token"`
}

// shareFile is the JSON of the book: its version and its shares.
type shareFile struct {
	V      int     `json:"v"`
	Shares []Share `json:"shares"`
}

// ShareBook keeps the share links of the daemon in <root>/shares.json. A share has a random
// id and a random token of 128 bits. A revoke keeps the share and marks its end: the list
// shows it, and a second revoke writes no event.
type ShareBook struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	shares []Share
}

// NewShareBook opens the book at path. A missing file is an empty book. now is the clock of
// the book; nil is time.Now. A book with no path keeps its shares in memory.
func NewShareBook(path string, now func() time.Time) (*ShareBook, error) {
	if now == nil {
		now = time.Now
	}
	b := &ShareBook{path: path, now: now}
	if path == "" {
		return b, nil
	}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return b, nil
	case err != nil:
		return nil, err
	}
	var file shareFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("the share book %s is not valid: %w", path, err)
	}
	b.shares = file.Shares
	return b, nil
}

// Make makes a share of the artifact. An empty scope is tailnet. With reuse, an active share
// of the same artifact, scope and version comes back, and made is false. The id is s-<8> and
// the token has 128 bits of base32, with no padding.
func (b *ShareBook) Make(artifact string, in wire.ArtifactShareNew, by string) (share Share, made bool, err error) {
	scope := in.Scope
	if scope == "" {
		scope = wire.ArtifactShareScopeTailnet
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if in.Reuse {
		for _, s := range b.shares {
			if s.Artifact == artifact && s.Scope == scope && s.Version == in.Version && s.RevokedAt == nil {
				return s, false, nil
			}
		}
	}
	id, err := b.newID()
	if err != nil {
		return Share{}, false, err
	}
	token, err := shareToken()
	if err != nil {
		return Share{}, false, err
	}
	share = Share{ArtifactShare: wire.ArtifactShare{
		ID: id, Artifact: artifact, Scope: scope, Version: in.Version, Label: in.Label, By: by, CreatedAt: b.now().UTC(),
	}, Token: token}
	b.shares = append(b.shares, share)
	if err := b.save(); err != nil {
		return Share{}, false, err
	}
	return share, true, nil
}

// List gives the shares of the artifact, the revoked ones too, newest first.
func (b *ShareBook) List(artifact string) []Share {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Share
	for i := len(b.shares) - 1; i >= 0; i-- {
		if s := b.shares[i]; s.Artifact == artifact {
			out = append(out, s)
		}
	}
	return out
}

// ByToken gives the share of a token, active or revoked.
func (b *ShareBook) ByToken(token string) (Share, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.Token == token {
			return s, true
		}
	}
	return Share{}, false
}

// ByID gives the share of an id.
func (b *ShareBook) ByID(id string) (Share, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.ID == id {
			return s, true
		}
	}
	return Share{}, false
}

// Revoke ends a share of the artifact. A share that is already revoked comes back with
// revoked false, so the caller writes no second event. An unknown id gives os.ErrNotExist.
func (b *ShareBook) Revoke(artifact, id string) (share Share, revoked bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.shares {
		s := &b.shares[i]
		if s.Artifact != artifact || s.ID != id {
			continue
		}
		if s.RevokedAt != nil {
			return *s, false, nil
		}
		at := b.now().UTC()
		s.RevokedAt = &at
		if err := b.save(); err != nil {
			return Share{}, false, err
		}
		return *s, true, nil
	}
	return Share{}, false, os.ErrNotExist
}

// Active tells if the id names a share that is not revoked.
func (b *ShareBook) Active(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.ID == id {
			return s.RevokedAt == nil
		}
	}
	return false
}

// Drop forgets each share of the artifact, when an artifact goes away. The daemon has no
// delete of an artifact today, so no caller yet.
func (b *ShareBook) Drop(artifact string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.shares[:0]
	for _, s := range b.shares {
		if s.Artifact != artifact {
			kept = append(kept, s)
		}
	}
	b.shares = kept
	return b.save()
}

// newID gives an id of the book that no share has: s-<8> of base32.
func (b *ShareBook) newID() (string, error) {
	for try := 0; try < 8; try++ {
		raw := make([]byte, 5)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		id := "s-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
		taken := false
		for _, s := range b.shares {
			if s.ID == id {
				taken = true
			}
		}
		if !taken {
			return id, nil
		}
	}
	return "", errors.New("the share book could not make a new id")
}

// shareToken gives the secret of a share link: 128 bits of base32, with no padding.
func shareToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)), nil
}

// save writes the book through a temp file and a rename. A book with no path keeps its shares
// in memory.
func (b *ShareBook) save() error {
	if b.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(shareFile{V: 1, Shares: b.shares}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(b.path), ".shares-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, b.path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// AllowCap checks a content link for the host: a share cap whose share is not active is
// revoked. An owner cap and an export cap pass.
func (s *Service) AllowCap(_ context.Context, c artifacts.Cap) error {
	if id, ok := c.Share(); ok && (s.shares == nil || !s.shares.Active(id)) {
		return artifacts.ErrCapRevoked
	}
	return nil
}

// MakeShareLink makes a share link of an artifact. An empty scope is tailnet; version 0
// follows the latest version. A scope that is off answers Unavailable with its reason, an
// artifact with no version answers Invalid, and an unknown scope or version answers Invalid
// or NotFound. A new share writes artifact.share_created; a reused one writes no event.
func (s *Service) MakeShareLink(ctx context.Context, ref string, in wire.ArtifactShareNew, actor Actor) (wire.ArtifactShare, bool, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactShare{}, false, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	if len(rec.Versions) == 0 {
		return wire.ArtifactShare{}, false, app.Refuse(app.Invalid, "Save a version first.")
	}
	scope := in.Scope
	if scope == "" {
		scope = wire.ArtifactShareScopeTailnet
	}
	var sc ShareScope
	for _, cand := range s.scopes() {
		if cand.Info().Scope == scope {
			sc = cand
		}
	}
	if sc == nil {
		return wire.ArtifactShare{}, false, app.Refuse(app.Invalid, "The scope %q is not one of tailnet or public.", scope)
	}
	if info := sc.Info(); !info.Available {
		return wire.ArtifactShare{}, false, app.Refuse(app.Unavailable, "%s", info.Reason)
	}
	if in.Version != 0 && !rec.HasVersion(in.Version) {
		return wire.ArtifactShare{}, false, app.Refuse(app.NotFound, "No version %d of %s.", in.Version, rec.Name)
	}
	share, made, err := s.shares.Make(rec.ID, in, actor.Name)
	if err != nil {
		return wire.ArtifactShare{}, false, err
	}
	out := share.ArtifactShare
	if out.URL, err = sc.URL(share.Token); err != nil {
		return wire.ArtifactShare{}, false, err
	}
	if made {
		s.event(ctx, rec, wire.ArtifactPut{}, wire.KindArtifactShareCreated, actor.Type, actor.Name, actor.Via,
			fmt.Sprintf("Shared %s of %s on %s.", rec.Name, eventItem(rec), scope),
			map[string]any{"id": rec.ID, "name": rec.Name, "share": share.ID, "scope": scope})
	}
	return out, made, nil
}

// ShareLinks gives the shares of an artifact with the info of each scope. A revoked share
// keeps its URL, so the list can show what it was.
func (s *Service) ShareLinks(ref string) (wire.ArtifactSharesPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSharesPage{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	return s.SharePage(rec), nil
}

// RevokeShareLink ends a share: its link stops at the next load. A new revoke writes
// artifact.share_revoked; a second revoke gives the share with no event.
func (s *Service) RevokeShareLink(ctx context.Context, ref, id string, actor Actor) (wire.ArtifactShare, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactShare{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	share, revoked, err := s.shares.Revoke(rec.ID, id)
	if errors.Is(err, os.ErrNotExist) {
		return wire.ArtifactShare{}, app.Refuse(app.NotFound, "No share %s of %s.", id, rec.Name)
	}
	if err != nil {
		return wire.ArtifactShare{}, err
	}
	out := share.ArtifactShare
	out.URL = s.shareURL(share)
	if revoked {
		s.event(ctx, rec, wire.ArtifactPut{}, wire.KindArtifactShareRevoked, actor.Type, actor.Name, actor.Via,
			fmt.Sprintf("Revoked the share %s of %s of %s.", share.ID, rec.Name, eventItem(rec)),
			map[string]any{"id": rec.ID, "name": rec.Name, "share": share.ID, "scope": share.Scope, "version": share.Version})
	}
	return out, nil
}

// SharePage gives the shares of a record with the info of each scope.
func (s *Service) SharePage(rec Record) wire.ArtifactSharesPage {
	page := wire.ArtifactSharesPage{Shares: []wire.ArtifactShare{}, Scopes: s.scopeInfos()}
	for _, share := range s.shares.List(rec.ID) {
		out := share.ArtifactShare
		out.URL = s.shareURL(share)
		page.Shares = append(page.Shares, out)
	}
	return page
}

// shareURL gives the link of a share from its scope. A scope that is off gives no link.
func (s *Service) shareURL(share Share) string {
	for _, sc := range s.scopes() {
		if sc.Info().Scope == share.Scope {
			u, err := sc.URL(share.Token)
			if err != nil {
				return ""
			}
			return u
		}
	}
	return ""
}

// eventItem gives the ticket of an event, else the id of the artifact.
func eventItem(rec Record) string {
	if k := firstTicket(rec); k != "" {
		return k
	}
	return rec.ID
}

// ShareByToken gives the share of the token of a share link.
func (s *Service) ShareByToken(token string) (Share, bool) { return s.shares.ByToken(token) }
