package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	artifacts "github.com/trebi-ai/trebi-artifacts"
)

// The limits of the page data of an artifact.
const (
	// MaxDocBytes is the size of one document at most.
	MaxDocBytes = 64 << 10
	// MaxDocs is the number of documents that an artifact holds at most.
	MaxDocs = 10_000
	// MaxPageDataBytes is the size of the documents of an artifact at most.
	MaxPageDataBytes = 16 << 20
	// AssetsPerMinute is the number of uploads that an artifact gets each minute.
	AssetsPerMinute = 20
	// MaxAssetName is the length of the name of an upload at most.
	MaxAssetName = 120

	defaultListLimit = 100
	maxListLimit     = 500
)

// PageData is the db capability of the This Mac host: the documents of the pages of each
// artifact in one SQLite file. The draft and the saved versions of an artifact share their
// documents. Assets keeps the uploads of each artifact in a folder next to the file.
type PageData struct {
	db   *sql.DB
	root string
	now  func() time.Time
}

// OpenPageData opens the page data under root: the file <root>/pagedata.db and the folder
// <root>/pagedata/ of the uploads. It makes each one when it is missing. now is the clock;
// nil is time.Now.
func OpenPageData(root string, now func() time.Time) (*PageData, error) {
	if now == nil {
		now = time.Now
	}
	uploads := filepath.Join(root, "pagedata")
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "pagedata.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS docs (artifact TEXT NOT NULL, collection TEXT NOT NULL, viewer TEXT NOT NULL, key TEXT NOT NULL,
			doc BLOB NOT NULL, revision INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (artifact, collection, viewer, key));
		CREATE TABLE IF NOT EXISTS usage (artifact TEXT PRIMARY KEY, docs INTEGER NOT NULL, bytes INTEGER NOT NULL);`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &PageData{db: db, root: uploads, now: now}, nil
}

// Close closes the file of the page data.
func (d *PageData) Close() error { return d.db.Close() }

// artifactOf gives the id of the artifact of a page id: the draft and the versions of one
// artifact have one store.
func artifactOf(id string) string {
	if base, ok := DraftID(id); ok {
		return base
	}
	return id
}

// viewerKey gives the viewer of the documents of a scope: "" for a shared collection, the
// viewer of the content link for a viewer collection (the owner, an export, or a share).
func viewerKey(p artifacts.Page, scope string) (string, error) {
	switch scope {
	case artifacts.ScopeShared:
		return "", nil
	case artifacts.ScopeViewer:
		if p.Cap.Viewer == "" {
			return artifacts.ViewerOwner, nil
		}
		return p.Cap.Viewer, nil
	}
	return "", artifacts.Invalid("scope", "must be %s or %s", artifacts.ScopeShared, artifacts.ScopeViewer)
}

// collectionScopes gives the declared collections of the page with the scope of each one.
func collectionScopes(p artifacts.Page) map[string]string {
	m := p.Version.Manifest
	if m == nil {
		return nil
	}
	raw, ok := m.Capabilities[string(artifacts.CapDB)]
	if !ok {
		return nil
	}
	var spec struct {
		Collections map[string]struct {
			Scope string `json:"scope"`
		} `json:"collections"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil
	}
	out := make(map[string]string, len(spec.Collections))
	for name, c := range spec.Collections {
		out[name] = artifacts.ScopeShared
		if c.Scope == artifacts.ScopeViewer {
			out[name] = artifacts.ScopeViewer
		}
	}
	return out
}

// scopeOf gives the declared scope of a collection, or not_declared for another name.
func scopeOf(p artifacts.Page, collection string) (string, error) {
	if scope, ok := collectionScopes(p)[collection]; ok {
		return scope, nil
	}
	return "", &artifacts.NotDeclaredError{Capability: string(artifacts.CapDB), Name: collection}
}

// guestOf tells whether the reader is a share reader, an export, or the owner.
func guestOf(p artifacts.Page) (share, export bool) {
	_, share = p.Cap.Share()
	return share, p.Cap.Viewer == artifacts.ViewerExport
}

// checkWrite refuses a write that the reader may not do: an export reads only, and a share
// reader writes only the documents of its own viewer scope.
func checkWrite(p artifacts.Page, scope string) error {
	share, export := guestOf(p)
	switch {
	case export:
		return &artifacts.BridgeError{Code: artifacts.CodeDenied, Message: "An export can only read this data."}
	case share && scope != artifacts.ScopeViewer:
		return &artifacts.BridgeError{Code: artifacts.CodeDenied, Message: "A share link can only read this data."}
	}
	return nil
}

func tooLarge(format string, args ...any) error {
	return &artifacts.BridgeError{Code: artifacts.CodeTooLarge, Message: fmt.Sprintf(format, args...)}
}

// Handle answers the methods of the db capability: get, put, list and delete.
func (d *PageData) Handle(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	if req.Capability != artifacts.CapDB {
		return nil, artifacts.Invalid("capability", "the page data answers %s, not %s", artifacts.CapDB, req.Capability)
	}
	switch req.Method {
	case "get":
		return d.get(ctx, p, req)
	case "put":
		return d.put(ctx, p, req)
	case "list":
		return d.list(ctx, p, req)
	case "delete":
		return d.delete(ctx, p, req)
	}
	return nil, artifacts.Invalid("method", "db has no method %q", req.Method)
}

// record reads one document, or nil when the key does not exist.
func (d *PageData) record(ctx context.Context, artifact, collection, viewer, key string) (*artifacts.DBRecord, error) {
	var doc []byte
	var rec artifacts.DBRecord
	var at int64
	err := d.db.QueryRowContext(ctx, `SELECT doc, revision, updated_at FROM docs WHERE artifact = ? AND collection = ? AND viewer = ? AND key = ?`,
		artifact, collection, viewer, key).Scan(&doc, &rec.Revision, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.Collection, rec.Key, rec.Doc, rec.UpdatedAt = collection, key, json.RawMessage(doc), time.UnixMilli(at).UTC()
	return &rec, nil
}

// get answers db.get: {record}, with a null record when the key does not exist.
func (d *PageData) get(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	args, err := artifacts.DecodeArgs[artifacts.DBGetArgs](req)
	if err != nil {
		return nil, err
	}
	scope, err := scopeOf(p, args.Collection)
	if err != nil {
		return nil, err
	}
	viewer, err := viewerKey(p, scope)
	if err != nil {
		return nil, err
	}
	rec, err := d.record(ctx, artifactOf(p.Version.ArtifactID), args.Collection, viewer, args.Key)
	if err != nil {
		return nil, err
	}
	return artifacts.DBGetResult{Record: rec}, nil
}

// put answers db.put with the new record. A set if_revision must match the stored revision
// (0: the document must not exist), else conflict. The artifact holds at most MaxDocs
// documents and MaxPageDataBytes, else too_large.
func (d *PageData) put(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	args, viewer, err := putArgs(p, req)
	if err != nil {
		return nil, err
	}
	rec, err := d.save(ctx, artifactOf(p.Version.ArtifactID), viewer, args)
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// putArgs gives the args of db.put and the viewer of the document, when the reader can write it.
func putArgs(p artifacts.Page, req artifacts.Request) (args artifacts.DBPutArgs, viewer string, err error) {
	if args, err = artifacts.DecodeArgs[artifacts.DBPutArgs](req); err != nil {
		return args, "", err
	}
	scope, err := scopeOf(p, args.Collection)
	if err != nil {
		return args, "", err
	}
	if err := checkWrite(p, scope); err != nil {
		return args, "", err
	}
	if args.Key == "" {
		return args, "", artifacts.Invalid("key", "is required")
	}
	if len(args.Doc) > MaxDocBytes {
		return args, "", tooLarge("A document is at most %d KiB.", MaxDocBytes>>10)
	}
	viewer, err = viewerKey(p, scope)
	return args, viewer, err
}

// save writes one document and the usage of its artifact in one transaction.
func (d *PageData) save(ctx context.Context, artifact, viewer string, args artifacts.DBPutArgs) (artifacts.DBRecord, error) {
	rec := artifacts.DBRecord{Collection: args.Collection, Key: args.Key, Doc: args.Doc, UpdatedAt: d.now().UTC()}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return rec, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction gives ErrTxDone
	// A document that does not exist has no bytes and the revision 0.
	var oldBytes, oldRevision int64
	err = tx.QueryRowContext(ctx, `SELECT length(doc), revision FROM docs WHERE artifact = ? AND collection = ? AND viewer = ? AND key = ?`,
		artifact, args.Collection, viewer, args.Key).Scan(&oldBytes, &oldRevision)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return rec, err
	}
	if args.IfRevision != nil && *args.IfRevision != oldRevision {
		return rec, &artifacts.BridgeError{Code: artifacts.CodeConflict, Message: fmt.Sprintf("The stored revision is %d.", oldRevision),
			Details: map[string]any{"revision": oldRevision}}
	}
	var docs int
	var bytes int64
	err = tx.QueryRowContext(ctx, `SELECT docs, bytes FROM usage WHERE artifact = ?`, artifact).Scan(&docs, &bytes)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return rec, err
	}
	if !exists {
		docs++
	}
	bytes += int64(len(args.Doc)) - oldBytes
	if docs > MaxDocs || bytes > MaxPageDataBytes {
		return rec, tooLarge("An artifact holds at most %d documents and %d MiB of documents.", MaxDocs, MaxPageDataBytes>>20)
	}
	rec.Revision = oldRevision + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO docs (artifact, collection, viewer, key, doc, revision, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (artifact, collection, viewer, key) DO UPDATE SET doc = excluded.doc, revision = excluded.revision, updated_at = excluded.updated_at`,
		artifact, args.Collection, viewer, args.Key, []byte(args.Doc), rec.Revision, rec.UpdatedAt.UnixMilli())
	if err != nil {
		return rec, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage (artifact, docs, bytes) VALUES (?, ?, ?)
		ON CONFLICT (artifact) DO UPDATE SET docs = excluded.docs, bytes = excluded.bytes`, artifact, docs, bytes)
	if err != nil {
		return rec, err
	}
	return rec, tx.Commit()
}

// list answers db.list: at most limit items after the key after, in key order, and the key of
// the last item as next_after when more items follow.
func (d *PageData) list(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	args, err := artifacts.DecodeArgs[artifacts.DBListArgs](req)
	if err != nil {
		return nil, err
	}
	scope, err := scopeOf(p, args.Collection)
	if err != nil {
		return nil, err
	}
	viewer, err := viewerKey(p, scope)
	if err != nil {
		return nil, err
	}
	limit := args.Limit
	switch {
	case limit <= 0:
		limit = defaultListLimit
	case limit > maxListLimit:
		limit = maxListLimit
	}
	rows, err := d.db.QueryContext(ctx, `SELECT key, doc, revision, updated_at FROM docs
		WHERE artifact = ? AND collection = ? AND viewer = ? AND key > ? ORDER BY key LIMIT ?`,
		artifactOf(p.Version.ArtifactID), args.Collection, viewer, args.After, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := artifacts.DBListResult{Items: []artifacts.DBRecord{}}
	for rows.Next() {
		var doc []byte
		var rec artifacts.DBRecord
		var at int64
		if err := rows.Scan(&rec.Key, &doc, &rec.Revision, &at); err != nil {
			return nil, err
		}
		rec.Collection, rec.Doc, rec.UpdatedAt = args.Collection, json.RawMessage(doc), time.UnixMilli(at).UTC()
		out.Items = append(out.Items, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Items) > limit {
		out.NextAfter = out.Items[limit-1].Key
		out.Items = out.Items[:limit]
	}
	return out, nil
}

// delete answers db.delete with {deleted}.
func (d *PageData) delete(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	args, err := artifacts.DecodeArgs[artifacts.DBDeleteArgs](req)
	if err != nil {
		return nil, err
	}
	scope, err := scopeOf(p, args.Collection)
	if err != nil {
		return nil, err
	}
	if err := checkWrite(p, scope); err != nil {
		return nil, err
	}
	viewer, err := viewerKey(p, scope)
	if err != nil {
		return nil, err
	}
	artifact := artifactOf(p.Version.ArtifactID)
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction gives ErrTxDone
	var size int64
	err = tx.QueryRowContext(ctx, `SELECT length(doc) FROM docs WHERE artifact = ? AND collection = ? AND viewer = ? AND key = ?`,
		artifact, args.Collection, viewer, args.Key).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return artifacts.DBDeleteResult{}, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE artifact = ? AND collection = ? AND viewer = ? AND key = ?`,
		artifact, args.Collection, viewer, args.Key); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE usage SET docs = docs - 1, bytes = bytes - ? WHERE artifact = ?`, size, artifact); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return artifacts.DBDeleteResult{Deleted: true}, nil
}

// Assets is the assets capability of the This Mac host: the uploads of the pages of each
// artifact in <root>/pagedata/<artifact>/assets/. A page shows an upload by its path, which
// the draft and each saved version of the artifact serve (DraftStore.OpenFile).
type Assets struct {
	root string
	now  func() time.Time

	mu   sync.Mutex
	last map[string][]time.Time
}

// Assets gives the assets capability over the uploads folder of the page data.
func (d *PageData) Assets() *Assets {
	return &Assets{root: d.root, now: d.now, last: map[string][]time.Time{}}
}

// Handle answers the methods of the assets capability: put and list. A share reader gets
// denied: the files of an artifact are the ones of its owner.
func (a *Assets) Handle(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	if req.Capability != artifacts.CapAssets {
		return nil, artifacts.Invalid("capability", "the uploads answer %s, not %s", artifacts.CapAssets, req.Capability)
	}
	if share, _ := guestOf(p); share {
		return nil, &artifacts.BridgeError{Code: artifacts.CodeDenied, Message: "A share link cannot upload or list the files of the artifact."}
	}
	switch req.Method {
	case "put":
		return a.put(ctx, p, req)
	case "list":
		return a.list(ctx, p)
	}
	return nil, artifacts.Invalid("method", "assets has no method %q", req.Method)
}

// dir gives the folder of the uploads of an artifact.
func (a *Assets) dir(artifact string) string { return filepath.Join(a.root, artifact, "assets") }

// put answers assets.put with the path of the upload: assets/<sha8>-<name>.<ext>. The same
// bytes and name give the same path. The MIME type of the args must be one of the list and
// must match the bytes. The limit is AssetsPerMinute uploads each minute and
// MaxDownloadBytes for each file.
func (a *Assets) put(ctx context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	if _, export := guestOf(p); export {
		return nil, &artifacts.BridgeError{Code: artifacts.CodeDenied, Message: "An export cannot upload a file."}
	}
	args, err := artifacts.DecodeArgs[artifacts.AssetsPutArgs](req)
	if err != nil {
		return nil, err
	}
	mime, ext, ok := assetMIME(args.MIME)
	if !ok {
		return nil, artifacts.Invalid("mime", "must be the MIME type of a png, jpeg, gif, webp, svg or pdf file")
	}
	name, err := assetName(args.Name)
	if err != nil {
		return nil, err
	}
	if len(args.ContentBase64) > base64.StdEncoding.EncodedLen(artifacts.MaxDownloadBytes)+4 {
		return nil, tooLarge("A file is at most %d MiB.", artifacts.MaxDownloadBytes>>20)
	}
	raw, err := base64.StdEncoding.DecodeString(args.ContentBase64)
	if err != nil {
		return nil, artifacts.Invalid("content_base64", "is not base64")
	}
	if len(raw) > artifacts.MaxDownloadBytes {
		return nil, tooLarge("A file is at most %d MiB.", artifacts.MaxDownloadBytes>>20)
	}
	if sniffMIME(raw) != mime {
		return nil, artifacts.Invalid("mime", "the file is not %s", mime)
	}
	artifact := artifactOf(p.Version.ArtifactID)
	if retry, ok := a.allow(artifact); !ok {
		return nil, &artifacts.RateLimitError{RetryAfter: retry}
	}
	sum := sha256.Sum256(raw)
	file := hex.EncodeToString(sum[:4]) + "-" + name + "." + ext
	if err := os.MkdirAll(a.dir(artifact), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(a.dir(artifact), file), raw, 0o600); err != nil {
		return nil, err
	}
	return artifacts.AssetsPutResult{Path: "assets/" + file}, nil
}

// list answers assets.list with the uploads of the artifact, by path.
func (a *Assets) list(_ context.Context, p artifacts.Page) (any, error) {
	entries, err := os.ReadDir(a.dir(artifactOf(p.Version.ArtifactID)))
	if errors.Is(err, fs.ErrNotExist) {
		return artifacts.AssetsListResult{Assets: []artifacts.Asset{}}, nil
	}
	if err != nil {
		return nil, err
	}
	out := artifacts.AssetsListResult{Assets: []artifacts.Asset{}}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.Type().IsRegular() {
			continue
		}
		file := e.Name()
		// The file name is <sha8>-<name>.<ext>: the name of the page follows the first hyphen.
		_, name, _ := strings.Cut(file, "-")
		out.Assets = append(out.Assets, artifacts.Asset{Path: "assets/" + file, Name: name, MIME: artifacts.FileMIME(file), Bytes: info.Size()})
	}
	sort.Slice(out.Assets, func(i, j int) bool { return out.Assets[i].Path < out.Assets[j].Path })
	return out, nil
}

// allow counts one upload of the artifact while it had fewer than AssetsPerMinute in the last
// minute. Else it gives the time to wait.
func (a *Assets) allow(artifact string) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	var kept []time.Time
	for _, t := range a.last[artifact] {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	if len(kept) >= AssetsPerMinute {
		return time.Minute - now.Sub(kept[0]), false
	}
	delete(a.last, artifact)
	a.last[artifact] = append(kept, now)
	return 0, true
}

// assetMIME gives the MIME type and the extension of an upload from the MIME type that the
// page declares.
func assetMIME(declared string) (mime, ext string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(declared)) {
	case "image/png":
		return "image/png", "png", true
	case "image/jpeg", "image/jpg":
		return "image/jpeg", "jpg", true
	case "image/gif":
		return "image/gif", "gif", true
	case "image/webp":
		return "image/webp", "webp", true
	case "image/svg+xml":
		return "image/svg+xml", "svg", true
	case "application/pdf":
		return "application/pdf", "pdf", true
	}
	return "", "", false
}

// sniffMIME gives the MIME type of a file by its bytes: a PNG, a JPEG, a GIF, a WebP, a PDF,
// or an SVG by its root tag. "" when the bytes are none of these.
func sniffMIME(raw []byte) string {
	if bytes.HasPrefix(raw, []byte("%PDF-")) {
		return "application/pdf"
	}
	if svgRoot(raw) {
		return "image/svg+xml"
	}
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(raw, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(raw, []byte("GIF87a")), bytes.HasPrefix(raw, []byte("GIF89a")):
		return "image/gif"
	// A WebP is a RIFF file: the four bytes after RIFF are its size.
	case len(raw) >= 14 && string(raw[:4]) == "RIFF" && string(raw[8:14]) == "WEBPVP":
		return "image/webp"
	}
	return ""
}

// svgRoot reports whether the root tag of the document is svg, past a byte order mark, an XML
// declaration, a comment or a doctype.
func svgRoot(raw []byte) bool {
	s := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		var mark, end string
		switch {
		case strings.HasPrefix(s, "<?"):
			mark, end = "<?", "?>"
		case strings.HasPrefix(s, "<!--"):
			mark, end = "<!--", "-->"
		case strings.HasPrefix(s, "<!"):
			mark, end = "<!", ">"
		default:
			rest, ok := strings.CutPrefix(s, "<svg")
			return ok && (rest == "" || strings.ContainsRune(">/ \t\r\n", rune(rest[0])))
		}
		_, s, _ = strings.Cut(strings.TrimPrefix(s, mark), end)
	}
}

// assetName gives the part of the file name of an upload: the base of the name without its
// extension. Each character that is not a letter, a digit, a hyphen, an underscore or a dot
// becomes a hyphen.
func assetName(raw string) (string, error) {
	base := filepath.Base(strings.ReplaceAll(raw, "\\", "/"))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	var b strings.Builder
	for _, c := range base {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteRune(c)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-.")
	if name == "" || len(name) > MaxAssetName {
		return "", artifacts.Invalid("name", "must name a file of 1 to %d letters, digits, hyphens or underscores", MaxAssetName)
	}
	return name, nil
}

// User is the user capability of the This Mac host: the owner of this Mac on the pages of the
// owner, a guest on the pages of a share link.
type User struct {
	// Name is the name of the owner of this Mac. Empty gives "Owner".
	Name string
}

// Handle answers user.get with {name, role}.
func (u User) Handle(_ context.Context, p artifacts.Page, req artifacts.Request) (any, error) {
	if req.Capability != artifacts.CapUser {
		return nil, artifacts.Invalid("capability", "the user answers %s, not %s", artifacts.CapUser, req.Capability)
	}
	if req.Method != "get" {
		return nil, artifacts.Invalid("method", "user has no method %q", req.Method)
	}
	if share, _ := guestOf(p); share {
		return artifacts.UserGetResult{Name: "Guest", Role: "viewer"}, nil
	}
	name := u.Name
	if name == "" {
		name = "Owner"
	}
	return artifacts.UserGetResult{Name: name, Role: "owner"}, nil
}

// OwnerName gives the full name of the account that runs the daemon, or "" when the system
// does not tell it.
func OwnerName() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	name, _, _ := strings.Cut(u.Name, ",")
	return strings.TrimSpace(name)
}
