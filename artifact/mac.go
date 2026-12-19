package artifact

import (
	"context"
	"os"
	"path/filepath"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/dirstore"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/oversire/cli/wire"
)

// HostParts are the parts that the daemon gives to the page host: the comments, the check of
// a content link (the revoke of a share, OVERSIRE-1005), and the handlers of the capabilities
// of the pages (OVERSIRE-1007).
type HostParts struct {
	Comments artifacts.Comments
	// Allow checks a cap before the host serves its page, its content, or a call of its
	// bridge. Nil allows each cap.
	Allow    func(ctx context.Context, c artifacts.Cap) error
	Handlers map[artifacts.Capability]artifacts.Handler
}

// NewHost makes the store, the drafts and the page host of This Mac under root. The store is
// <root>/store, the drafts are <root>/drafts, the key of the content links is <root>/link.key,
// and the host serves the pages through the committed elements.
func NewHost(root string, p HostParts) (*artifacts.Host, *DraftStore, error) {
	storeDir := filepath.Join(root, "store")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return nil, nil, err
	}
	drafts := filepath.Join(root, "drafts")
	if err := os.MkdirAll(drafts, 0o700); err != nil {
		return nil, nil, err
	}
	store, err := dirstore.New(storeDir)
	if err != nil {
		return nil, nil, err
	}
	key, err := artifacts.LoadLinkKey(filepath.Join(root, "link.key"))
	if err != nil {
		return nil, nil, err
	}
	lib, err := elements.New(elements.FS())
	if err != nil {
		return nil, nil, err
	}
	ds := NewDraftStore(store, drafts, nil)
	ds.SetStoreDir(storeDir)
	ds.SetAssets(filepath.Join(root, "pagedata"))
	host, err := artifacts.NewHost(ds, key, artifacts.HostOptions{Elements: lib, Builds: ds, Comments: p.Comments, Allow: p.Allow, Handlers: p.Handlers})
	if err != nil {
		return nil, nil, err
	}
	return host, ds, nil
}

// publishMac gives the copy of a version on This Mac. The URL is the stable link of the
// artifact, not a cap: a cap dies, and the daemon gives no cap for This Mac.
func (s *Service) publishMac(rec *Record, version int) wire.ArtifactCopy {
	now := s.now().UTC()
	if rec.LinkToken == "" {
		return wire.ArtifactCopy{Target: "mac", State: wire.ArtifactFailed, Version: version, Reason: "The artifact has no link token.", At: now}
	}
	if _, err := s.store.Version(context.Background(), rec.ID, version); err != nil {
		return wire.ArtifactCopy{Target: "mac", State: wire.ArtifactFailed, Version: version, Reason: err.Error(), At: now}
	}
	return wire.ArtifactCopy{Target: "mac", State: wire.ArtifactPublished, Version: version, URL: s.stableLocal(*rec), At: now}
}

// stableLocal gives the stable This Mac link of the latest version of an artifact. The token
// does not change, so the link on the ticket stays good across versions.
func (s *Service) stableLocal(rec Record) string {
	if rec.LinkToken == "" {
		return ""
	}
	return s.web() + "/artifacts/" + rec.LinkToken
}

// local gives the same stable link, for the local field of a row and for "Open local".
func (s *Service) local(rec Record) string {
	return s.stableLocal(rec)
}
