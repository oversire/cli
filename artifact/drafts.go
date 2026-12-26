package artifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/dirstore"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// waiting reports whether the draft still shows its starter: New recorded the sum of the entry
// file, and that file has not changed. A missing entry file also waits. A record with no starter
// (an old record, a design system) never waits.
func (s *Service) waiting(rec Record) bool {
	if rec.Starter == "" {
		return false
	}
	entry, sum, ok := strings.Cut(rec.Starter, ":")
	if !ok || entry == "" || sum == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(s.draftDir(rec.ID), entry))
	if err != nil {
		return true
	}
	got := sha256.Sum256(raw)
	return hex.EncodeToString(got[:]) == sum
}

// draftDir gives the folder of the draft of an artifact: <root>/drafts/<id>.
func (s *Service) draftDir(id string) string {
	return filepath.Join(s.root, "drafts", id)
}

// DraftStore serves the saved versions of the store and the draft of an artifact from its
// folder. An id that ends in DraftSuffix reads the draft folder on each call, so a write shows
// at once. It is also the build cache of the host: a draft has no React build.
type DraftStore struct {
	*dirstore.Store
	drafts   string
	storeDir string
	assets   string
	title    func(id string) string
}

// NewDraftStore makes a store over s with the drafts of the folder drafts. title names the
// title of the draft of an artifact; it may be nil.
func NewDraftStore(s *dirstore.Store, drafts string, title func(id string) string) *DraftStore {
	return &DraftStore{Store: s, drafts: drafts, title: title}
}

// SetTitle gives the function that names the title of the draft of an artifact.
func (d *DraftStore) SetTitle(f func(id string) string) { d.title = f }

// SetStoreDir gives the folder of the saved versions, to copy a new version into a draft.
func (d *DraftStore) SetStoreDir(dir string) { d.storeDir = dir }

// SetAssets gives the folder of the uploads of the pages, <root>/pagedata (OVERSIRE-1007).
// The draft and each saved version of an artifact serve an upload that the bundle does not
// hold.
func (d *DraftStore) SetAssets(dir string) { d.assets = dir }

// bundle gives the read-only store of the draft folder of an id, and the id of the artifact.
func (d *DraftStore) bundle(id string) (*dirstore.Store, string, bool) {
	base, ok := art.DraftID(id)
	if !ok {
		return nil, "", false
	}
	return dirstore.NewBundle(filepath.Join(d.drafts, base), id), base, true
}

// Version reads the draft of an id that ends in DraftSuffix, with the title of the record.
func (d *DraftStore) Version(ctx context.Context, id string, n int) (artifacts.Version, error) {
	b, base, ok := d.bundle(id)
	if !ok {
		return d.Store.Version(ctx, id, n)
	}
	v, err := b.Version(ctx, id, n)
	if err != nil {
		return v, err
	}
	if d.title != nil {
		if title := d.title(base); title != "" {
			v.Title = title
		}
	}
	return v, nil
}

// OpenFile opens one file of the draft of an id that ends in DraftSuffix, and of a saved
// version else. A file under assets/ that the bundle does not hold comes from the uploads of
// the artifact (OVERSIRE-1007): a file of the bundle of the same name wins.
func (d *DraftStore) OpenFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, artifacts.File, error) {
	rc, f, err := d.openBundle(ctx, id, n, p)
	if err == nil || !errors.Is(err, artifacts.ErrNotFound) || d.assets == "" {
		return rc, f, err
	}
	rest, ok := assetPath(p)
	if !ok {
		return rc, f, err
	}
	base, _ := art.DraftID(id)
	raw, err := os.ReadFile(filepath.Join(d.assets, base, "assets", rest))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, artifacts.File{}, artifacts.ErrNotFound
		}
		return nil, artifacts.File{}, err
	}
	sum := sha256.Sum256(raw)
	return io.NopCloser(bytes.NewReader(raw)), artifacts.File{
		Path: p, SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(raw)), MIME: artifacts.FileMIME(rest),
	}, nil
}

// openBundle opens one file of the bundle: the draft folder of a draft id, the store else.
func (d *DraftStore) openBundle(ctx context.Context, id string, n int, p string) (io.ReadCloser, artifacts.File, error) {
	b, _, ok := d.bundle(id)
	if !ok {
		return d.Store.OpenFile(ctx, id, n, p)
	}
	return b.OpenFile(ctx, id, n, p)
}

// assetPath gives the file name of a path under assets/, when it is one plain file name.
func assetPath(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "assets/")
	if !ok || rest == "" {
		return "", false
	}
	clean := filepath.Clean(rest)
	if clean != rest || strings.ContainsAny(clean, "/\\") {
		return "", false
	}
	return rest, true
}

// LoadBuild gives no build for a draft.
func (d *DraftStore) LoadBuild(ctx context.Context, id string, n int) (artifacts.Build, bool, error) {
	if _, ok := art.DraftID(id); ok {
		return artifacts.Build{}, false, nil
	}
	return d.Store.LoadBuild(ctx, id, n)
}

// SaveBuild refuses a draft: a draft has no React build.
func (d *DraftStore) SaveBuild(ctx context.Context, id string, n int, b artifacts.Build) error {
	if _, ok := art.DraftID(id); ok {
		return errors.New("a draft has no React build")
	}
	return d.Store.SaveBuild(ctx, id, n, b)
}

// hasDraft tells if the draft folder of an artifact exists.
func (s *Service) hasDraft(id string) bool {
	info, err := os.Stat(s.draftDir(id))
	return err == nil && info.IsDir()
}

// draftInfo gives the state of the draft folder of an artifact: the count, the size and the
// newest mtime of its files. It gives nil for an empty or absent folder.
func (s *Service) draftInfo(id string) *wire.ArtifactDraft {
	dir := s.draftDir(id)
	var out *wire.ArtifactDraft
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir && (d.Name() == ".build" || artifacts.Skip(strings.TrimPrefix(p, dir+"/"))) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if out == nil {
			out = &wire.ArtifactDraft{At: info.ModTime().UTC()}
		}
		out.Files++
		out.Bytes += info.Size()
		if info.ModTime().After(out.At) {
			out.At = info.ModTime().UTC()
		}
		return nil
	})
	if err != nil || out == nil {
		return nil
	}
	return out
}

// New makes an artifact, its draft folder and its link token. Live is the stable link, which
// shows the newest state. With a kind, Scaffold writes the starter files of that kind into the
// draft. A caller links the artifact to the session of the caller, as Put does. It writes
// artifact.created and sends the frame.
// Errors: Conflict for a taken name; Invalid for a bad or reserved name, a bad ticket or an
// unknown kind; I/O errors.
func (s *Service) New(ctx context.Context, in wire.ArtifactNew) (wire.ArtifactCreated, error) {
	rec, err := s.newRecord(in)
	if err != nil {
		return wire.ArtifactCreated{}, err
	}
	dir := s.draftDir(rec.ID)
	if err := newDraft(&rec, dir, in); err != nil {
		return wire.ArtifactCreated{}, err
	}
	actorType, actor := personOrAgent(in.Agent)
	prev, note := s.autoLink(&rec, in.Caller, actor, "new")
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactCreated{}, err
	}
	if note.Linked() {
		s.linkEvent(ctx, rec, prev, Actor{Type: actorType, Name: actor, Via: "cli"})
	}
	created := map[string]any{"id": rec.ID, "name": rec.Name}
	if in.Kind != "" {
		created["kind"] = in.Kind
	}
	s.event(ctx, rec, wire.ArtifactPut{Session: in.Session, Agent: in.Agent}, "artifact.created", actorType, actor, "cli",
		fmt.Sprintf("Made %s", rec.Name), created)
	// A page or a canvas gets the default design system of the daemon, unless the call says no. A default that
	// no longer fits must not stop the new artifact: the draft stands without the system.
	if takesSystem(in.Kind) && !in.NoSystem {
		if def := s.Settings().DesignSystem; def != "" {
			_, _ = s.Install(ctx, rec.ID, wire.ArtifactInstall{System: def}, in.Agent)
		}
	}
	// The install writes the systems of the book copy; the answer carries that copy.
	if updated, ok := s.book.Get(rec.ID); ok {
		rec = updated
	}
	s.changed(rec)
	return wire.ArtifactCreated{Artifact: s.row(rec), Draft: dir, Live: s.stableLocal(rec), SessionLink: note}, nil
}

// newRecord checks a new call and gives its record, which the book does not hold yet.
func (s *Service) newRecord(in wire.ArtifactNew) (Record, error) {
	var name string
	var err error
	switch {
	case in.Name != "":
		name, err = NormalName(in.Name, "")
	case in.Title != "":
		name = s.uniqueName(Slug(in.Title))
	default:
		name = s.uniqueName("artifact")
	}
	if err != nil {
		return Record{}, server.Refuse(server.Invalid, "%s", err)
	}
	if holder, ok := s.book.ByName(name); ok {
		return Record{}, server.Refuse(server.Conflict, "The name %q is in use by %s.", name, holder.ID)
	}
	tickets, err := normalTickets(in.Tickets)
	if err != nil {
		return Record{}, server.Refuse(server.Invalid, "%s", err)
	}
	id, err := NewID(Slug(name), s.book.IDs(), rand.Reader)
	if err != nil {
		return Record{}, err
	}
	token, err := NewToken()
	if err != nil {
		return Record{}, err
	}
	rec := Record{
		ID: id, Name: name, Title: in.Title, Tickets: tickets, Tracker: map[string]map[string]string{},
		Target: "mac", UpdatedAt: s.now().UTC(), LinkToken: token, Copies: map[string]wire.ArtifactCopy{},
	}
	if in.Project != "" {
		rec.Project = in.Project
	} else if len(tickets) > 0 {
		rec.Project = ProjectOf(tickets[0])
	}
	return rec, nil
}

// newDraft makes the draft folder dir of a new artifact, with the starter files of the kind of the call.
func newDraft(rec *Record, dir string, in wire.ArtifactNew) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if in.Kind == "" {
		return nil
	}
	title := in.Title
	if title == "" {
		title = rec.Name
	}
	if err := Scaffold(in.Kind, dir, title); err != nil {
		_ = os.RemoveAll(dir)
		return server.Refuse(server.Invalid, "%s", err)
	}
	rec.Kind = rowKind(in.Kind)
	if sum, err := StarterSum(dir, in.Kind); err == nil {
		rec.Starter = sum
	}
	return nil
}

// personOrAgent gives the actor of a call: the agent when the call names one, else the person.
func personOrAgent(agent string) (wire.ActorType, string) {
	if agent != "" {
		return wire.ActorAgent, agent
	}
	return wire.ActorHuman, "you"
}

// putRef gives the reference that a put without a folder names: the id, else the name.
func putRef(in wire.ArtifactPut) string {
	if in.ID != "" {
		return in.ID
	}
	return in.Name
}

// replaceDraft copies version n of an artifact from the store into its draft folder, so the
// next edit starts from that version. One rename cannot replace a folder that is not empty on
// POSIX: the old draft goes aside, the new one comes in, and then the old one goes away.
func (s *Service) replaceDraft(id string, n int) error {
	if s.store.storeDir == "" {
		return nil
	}
	src := filepath.Join(s.store.storeDir, id, strconv.Itoa(n))
	dst := s.draftDir(id)
	if _, err := os.Stat(src); err != nil {
		return err
	}
	if err := os.MkdirAll(s.draftsRoot(), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(s.draftsRoot(), ".draft-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck // the rename removes it
	if err := copyTree(src, tmp); err != nil {
		return err
	}
	old := ""
	if _, err := os.Stat(dst); err == nil {
		old, err = os.MkdirTemp(s.draftsRoot(), ".old-*")
		if err != nil {
			return err
		}
		if err := os.Rename(dst, filepath.Join(old, "draft")); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	if old != "" {
		return os.RemoveAll(old)
	}
	return nil
}

// draftsRoot gives the folder that holds the draft of each artifact.
func (s *Service) draftsRoot() string { return filepath.Join(s.root, "drafts") }

// copyTree copies the files of src into dst. It keeps the mode of each file.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, raw, info.Mode().Perm())
	})
}
