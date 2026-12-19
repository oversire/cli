package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/dirstore"
)

// pngBytes is the head of a PNG file.
var pngBytes = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}

// pngB64 is pngBytes as the page sends it.
var pngB64 = base64.StdEncoding.EncodeToString(pngBytes)

// openPageData makes the page data of a temp folder with a fixed clock.
func openPageData(t *testing.T) *PageData {
	t.Helper()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	d, err := OpenPageData(t.TempDir(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// dataPage gives the page of an artifact that declares two collections: notes, shared, and
// prefs, one set for each viewer.
func dataPage(id, viewer string) artifacts.Page {
	m := &artifacts.Manifest{Type: artifacts.KindApp, Entry: "index.html", Capabilities: map[string]json.RawMessage{
		"db":     json.RawMessage(`{"collections":{"notes":{"scope":"shared"},"prefs":{"scope":"viewer"}}}`),
		"assets": json.RawMessage(`{}`),
		"user":   json.RawMessage(`{}`),
	}}
	return artifacts.Page{Version: artifacts.Version{ArtifactID: id, N: 1, Manifest: m}, Cap: artifacts.Cap{ArtifactID: id, N: 1, Viewer: viewer}}
}

func req(cap artifacts.Capability, method string, args any) artifacts.Request {
	raw, _ := json.Marshal(args)
	return artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "r1", Capability: cap, Method: method, Args: raw}
}

func dbReq(method string, args any) artifacts.Request { return req(artifacts.CapDB, method, args) }
func assetsReq(method string, args any) artifacts.Request {
	return req(artifacts.CapAssets, method, args)
}
func userReq() artifacts.Request { return req(artifacts.CapUser, "get", nil) }
func putDoc(col, key, doc string, rev *int64) artifacts.Request {
	return dbReq("put", artifacts.DBPutArgs{Collection: col, Key: key, Doc: json.RawMessage(doc), IfRevision: rev})
}
func getDoc(col, key string) artifacts.Request {
	return dbReq("get", artifacts.DBGetArgs{Collection: col, Key: key})
}
func delDoc(col, key string) artifacts.Request {
	return dbReq("delete", artifacts.DBDeleteArgs{Collection: col, Key: key})
}
func putAsset(name, mime, b64 string) artifacts.Request {
	return assetsReq("put", artifacts.AssetsPutArgs{Name: name, MIME: mime, ContentBase64: b64})
}

// call runs one request and gives the result as JSON.
func call(t *testing.T, h artifacts.Handler, p artifacts.Page, r artifacts.Request) json.RawMessage {
	t.Helper()
	res, err := h.Handle(context.Background(), p, r)
	if err != nil {
		t.Fatalf("%s %s: %v", r.Capability, r.Method, err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// refuse runs one request and gives its error.
func refuse(t *testing.T, h artifacts.Handler, p artifacts.Page, r artifacts.Request) error {
	t.Helper()
	_, err := h.Handle(context.Background(), p, r)
	if err == nil {
		t.Fatalf("%s %s: want an error", r.Capability, r.Method)
	}
	return err
}

// wantCode checks the code of the error of a call: the code of a BridgeError, or "invalid" for
// an InvalidError (the error envelope of the host gives both the code invalid). It gives the
// BridgeError, or nil.
func wantCode(t *testing.T, err error, code string) *artifacts.BridgeError {
	t.Helper()
	var bridge *artifacts.BridgeError
	if errors.As(err, &bridge) {
		if bridge.Code != code {
			t.Fatalf("want a bridge error %s, got %v", code, err)
		}
		return bridge
	}
	var inv *artifacts.InvalidError
	if code == "invalid" && errors.As(err, &inv) {
		return nil
	}
	t.Fatalf("want a %s error, got %v", code, err)
	return nil
}

// detailInt gives a number of the details of a bridge error: an int64 in a test of the handler,
// a float64 after the JSON of the host.
func detailInt(t *testing.T, details map[string]any, key string) int64 {
	t.Helper()
	switch v := details[key].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	t.Fatalf("the details hold no number %s: %v", key, details)
	return 0
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// assetFile gives the name of the file of an upload: the first 8 hex characters of its
// SHA-256, the name, and the extension of its type.
func assetFile(raw []byte, name, ext string) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:4]) + "-" + name + "." + ext
}

func TestDBPutGet(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	rec := decode[artifacts.DBRecord](t, call(t, d, p, putDoc("notes", "a", `{"text":"Milk"}`, nil)))
	if rec.Collection != "notes" || rec.Key != "a" || rec.Revision != 1 || string(rec.Doc) != `{"text":"Milk"}` || !rec.UpdatedAt.Equal(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("put gave %+v", rec)
	}
	got := decode[artifacts.DBGetResult](t, call(t, d, p, getDoc("notes", "a")))
	if got.Record == nil || got.Record.Revision != 1 || string(got.Record.Doc) != `{"text":"Milk"}` {
		t.Fatalf("get gave %+v", got)
	}
	missing := decode[artifacts.DBGetResult](t, call(t, d, p, getDoc("notes", "zzz")))
	if missing.Record != nil {
		t.Fatalf("a missing key gave %+v", missing.Record)
	}
	rec = decode[artifacts.DBRecord](t, call(t, d, p, putDoc("notes", "a", `{"text":"Bread"}`, nil)))
	if rec.Revision != 2 {
		t.Fatalf("the second put gave revision %d", rec.Revision)
	}
	if raw, err := d.record(context.Background(), "checklist", "notes", "", "a"); err != nil || raw == nil || raw.Revision != 2 {
		t.Fatalf("the stored record is %+v, %v", raw, err)
	}
	// A key is required, and an unknown method is invalid.
	wantCode(t, refuse(t, d, p, dbReq("put", artifacts.DBPutArgs{Collection: "notes", Doc: json.RawMessage(`{}`)})), "invalid")
	wantCode(t, refuse(t, d, p, putDoc("notes", "", `{}`, nil)), "invalid")
	wantCode(t, refuse(t, d, p, dbReq("wipe", nil)), "invalid")
}

func TestDBIfRevision(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	call(t, d, p, putDoc("notes", "a", `{}`, nil))
	one, zero, five := int64(1), int64(0), int64(5)
	call(t, d, p, putDoc("notes", "a", `{"v":2}`, &one))
	// A stale revision conflicts and names the stored one.
	err := refuse(t, d, p, putDoc("notes", "a", `{}`, &one))
	bridge := wantCode(t, err, artifacts.CodeConflict)
	if got := detailInt(t, bridge.Details, "revision"); got != 2 {
		t.Fatalf("the conflict gave details %v", bridge.Details)
	}
	// Zero means that the document must not exist.
	wantCode(t, refuse(t, d, p, putDoc("notes", "a", `{}`, &zero)), artifacts.CodeConflict)
	call(t, d, p, putDoc("notes", "b", `{}`, &zero))
	// A revision on a missing key conflicts with the stored revision 0.
	if bridge := wantCode(t, refuse(t, d, p, putDoc("notes", "zzz", `{}`, &five)), artifacts.CodeConflict); detailInt(t, bridge.Details, "revision") != 0 {
		t.Fatalf("the conflict gave details %v", bridge.Details)
	}
}

func TestDBList(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	for _, key := range []string{"c", "a", "b"} {
		call(t, d, p, putDoc("notes", key, `{"k":"`+key+`"}`, nil))
	}
	all := decode[artifacts.DBListResult](t, call(t, d, p, dbReq("list", artifacts.DBListArgs{Collection: "notes"})))
	if len(all.Items) != 3 || all.Items[0].Key != "a" || all.Items[1].Key != "b" || all.Items[2].Key != "c" || all.NextAfter != "" || all.Items[0].Collection != "notes" {
		t.Fatalf("list gave %+v", all)
	}
	page := decode[artifacts.DBListResult](t, call(t, d, p, dbReq("list", artifacts.DBListArgs{Collection: "notes", Limit: 2})))
	if len(page.Items) != 2 || page.Items[1].Key != "b" || page.NextAfter != "b" {
		t.Fatalf("the first page is %+v", page)
	}
	rest := decode[artifacts.DBListResult](t, call(t, d, p, dbReq("list", artifacts.DBListArgs{Collection: "notes", After: page.NextAfter, Limit: 2})))
	if len(rest.Items) != 1 || rest.Items[0].Key != "c" || rest.NextAfter != "" {
		t.Fatalf("the second page is %+v", rest)
	}
	// A limit over the most is the most.
	big := decode[artifacts.DBListResult](t, call(t, d, p, dbReq("list", artifacts.DBListArgs{Collection: "notes", Limit: maxListLimit + 1})))
	if len(big.Items) != 3 {
		t.Fatalf("a limit over the most gave %+v", big)
	}
	none := decode[artifacts.DBListResult](t, call(t, d, p, dbReq("list", artifacts.DBListArgs{Collection: "prefs"})))
	if none.Items == nil || len(none.Items) != 0 {
		t.Fatalf("an empty list gave %+v; want []", none.Items)
	}
}

func TestDBDelete(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	call(t, d, p, putDoc("notes", "a", `{"text":"Milk"}`, nil))
	if got := decode[artifacts.DBDeleteResult](t, call(t, d, p, delDoc("notes", "a"))); !got.Deleted {
		t.Fatalf("the delete of a key gave %+v", got)
	}
	if got := decode[artifacts.DBDeleteResult](t, call(t, d, p, delDoc("notes", "a"))); got.Deleted {
		t.Fatalf("the second delete gave %+v", got)
	}
	if got := decode[artifacts.DBGetResult](t, call(t, d, p, getDoc("notes", "a"))); got.Record != nil {
		t.Fatalf("the key is still there: %+v", got.Record)
	}
	// The usage follows the delete.
	var docs int
	var bytes int64
	if err := d.db.QueryRow(`SELECT docs, bytes FROM usage WHERE artifact = 'checklist'`).Scan(&docs, &bytes); err != nil || docs != 0 || bytes != 0 {
		t.Fatalf("the usage is %d docs and %d bytes, %v", docs, bytes, err)
	}
}

func TestDBLimits(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	// A document of 64 KiB passes; one more byte is too large.
	pad := func(n int) json.RawMessage { return json.RawMessage(`{"pad":"` + strings.Repeat("x", n) + `"}`) }
	call(t, d, p, putDoc("notes", "full", string(pad(MaxDocBytes-10)), nil))
	wantCode(t, refuse(t, d, p, putDoc("notes", "big", string(pad(MaxDocBytes-9)), nil)), artifacts.CodeTooLarge)
	// The 10,001st document is too large.
	tx, err := d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range MaxDocs - 1 {
		if _, err := tx.Exec(`INSERT INTO docs (artifact, collection, viewer, key, doc, revision, updated_at) VALUES ('checklist', 'notes', '', ?, ?, 1, 0)`,
			"k"+strconv.Itoa(i), []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`UPDATE usage SET docs = ? WHERE artifact = 'checklist'`, MaxDocs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wantCode(t, refuse(t, d, p, putDoc("notes", "more", `{}`, nil)), artifacts.CodeTooLarge)
	// A replace of an existing document does not count a new document.
	if rec := decode[artifacts.DBRecord](t, call(t, d, p, putDoc("notes", "k1", `{"a":1}`, nil))); rec.Revision != 2 {
		t.Fatalf("the replace gave %+v", rec)
	}
	// The documents of the artifact are at most 16 MiB.
	if _, err := d.db.Exec(`UPDATE usage SET bytes = ? WHERE artifact = 'checklist'`, MaxPageDataBytes); err != nil {
		t.Fatal(err)
	}
	wantCode(t, refuse(t, d, p, putDoc("notes", "k1", `{"a":12}`, nil)), artifacts.CodeTooLarge)
	call(t, d, p, putDoc("notes", "k1", `{}`, nil))
}

func TestDBNotDeclared(t *testing.T) {
	d := openPageData(t)
	p := dataPage("checklist", artifacts.ViewerOwner)
	err := refuse(t, d, p, putDoc("other", "a", `{}`, nil))
	var undeclared *artifacts.NotDeclaredError
	if !errors.As(err, &undeclared) || undeclared.Capability != "db" || undeclared.Name != "other" {
		t.Fatalf("want not_declared for db other, got %v", err)
	}
	if err := refuse(t, d, p, getDoc("other", "a")); !errors.As(err, &undeclared) {
		t.Fatalf("want not_declared, got %v", err)
	}
	// A page with no manifest declares no collection.
	bare := artifacts.Page{Version: artifacts.Version{ArtifactID: "checklist", N: 1}, Cap: artifacts.Cap{Viewer: artifacts.ViewerOwner}}
	if err := refuse(t, d, bare, getDoc("notes", "a")); !errors.As(err, &undeclared) {
		t.Fatalf("want not_declared, got %v", err)
	}
}

func TestDBViewerScope(t *testing.T) {
	d := openPageData(t)
	owner := dataPage("checklist", artifacts.ViewerOwner)
	guest := dataPage("checklist", artifacts.ShareViewer("s1"))
	other := dataPage("checklist", artifacts.ShareViewer("s2"))
	call(t, d, owner, putDoc("prefs", "me", `{"who":"owner"}`, nil))
	call(t, d, guest, putDoc("prefs", "me", `{"who":"s1"}`, nil))
	call(t, d, other, putDoc("prefs", "me", `{"who":"s2"}`, nil))
	for _, c := range []struct {
		page artifacts.Page
		want string
	}{{owner, "owner"}, {guest, "s1"}, {other, "s2"}} {
		got := decode[artifacts.DBGetResult](t, call(t, d, c.page, getDoc("prefs", "me")))
		if got.Record == nil || string(got.Record.Doc) != `{"who":"`+c.want+`"}` {
			t.Fatalf("%s reads %+v", c.want, got.Record)
		}
		list := decode[artifacts.DBListResult](t, call(t, d, c.page, dbReq("list", artifacts.DBListArgs{Collection: "prefs"})))
		if len(list.Items) != 1 {
			t.Fatalf("%s lists %d documents", c.want, len(list.Items))
		}
	}
	// A shared collection is the same for each reader.
	call(t, d, owner, putDoc("notes", "a", `{"all":true}`, nil))
	got := decode[artifacts.DBGetResult](t, call(t, d, guest, getDoc("notes", "a")))
	if got.Record == nil || string(got.Record.Doc) != `{"all":true}` {
		t.Fatalf("the share reader reads %+v", got.Record)
	}
	// A share reader deletes its own documents only.
	call(t, d, guest, delDoc("prefs", "me"))
	wantCode(t, refuse(t, d, guest, delDoc("notes", "a")), artifacts.CodeDenied)
	if got := decode[artifacts.DBGetResult](t, call(t, d, owner, getDoc("prefs", "me"))); got.Record == nil {
		t.Fatal("the share reader deleted the document of the owner")
	}
}

func TestDBShareReadOnly(t *testing.T) {
	d := openPageData(t)
	owner := dataPage("checklist", artifacts.ViewerOwner)
	guest := dataPage("checklist", artifacts.ShareViewer("s1"))
	export := dataPage("checklist", artifacts.ViewerExport)
	call(t, d, owner, putDoc("notes", "a", `{"text":"Milk"}`, nil))
	got := decode[artifacts.DBGetResult](t, call(t, d, guest, getDoc("notes", "a")))
	if got.Record == nil {
		t.Fatal("the share reader cannot read a shared document")
	}
	err := refuse(t, d, guest, putDoc("notes", "b", `{}`, nil))
	if bridge := wantCode(t, err, artifacts.CodeDenied); bridge.Message != "A share link can only read this data." {
		t.Fatalf("the message is %q", bridge.Message)
	}
	// An export reads only, in each scope.
	call(t, d, export, getDoc("notes", "a"))
	wantCode(t, refuse(t, d, export, putDoc("prefs", "b", `{}`, nil)), artifacts.CodeDenied)
}

func TestDBDraftAndVersionShare(t *testing.T) {
	d := openPageData(t)
	call(t, d, dataPage("checklist@draft", artifacts.ViewerOwner), putDoc("notes", "a", `{"v":1}`, nil))
	for _, id := range []string{"checklist", "checklist@draft"} {
		got := decode[artifacts.DBGetResult](t, call(t, d, dataPage(id, artifacts.ViewerOwner), getDoc("notes", "a")))
		if got.Record == nil || got.Record.Revision != 1 {
			t.Fatalf("%s reads %+v", id, got.Record)
		}
	}
	if got := decode[artifacts.DBRecord](t, call(t, d, dataPage("checklist", artifacts.ViewerOwner), putDoc("notes", "a", `{"v":2}`, nil))); got.Revision != 2 {
		t.Fatalf("the version put gave %+v", got)
	}
	got := decode[artifacts.DBGetResult](t, call(t, d, dataPage("checklist@draft", artifacts.ViewerOwner), getDoc("notes", "a")))
	if got.Record == nil || got.Record.Revision != 2 {
		t.Fatalf("the draft reads %+v", got.Record)
	}
	// Another artifact has its own store.
	call(t, d, dataPage("other", artifacts.ViewerOwner), putDoc("notes", "a", `{"other":true}`, nil))
	got = decode[artifacts.DBGetResult](t, call(t, d, dataPage("checklist", artifacts.ViewerOwner), getDoc("notes", "a")))
	if string(got.Record.Doc) != `{"v":2}` {
		t.Fatalf("the other artifact changed the document: %s", got.Record.Doc)
	}
}

func TestAssetsPut(t *testing.T) {
	d := openPageData(t)
	a := d.Assets()
	owner := dataPage("checklist", artifacts.ViewerOwner)
	want := "assets/" + assetFile(pngBytes, "logo", "png")
	got := decode[artifacts.AssetsPutResult](t, call(t, a, owner, putAsset("logo.png", "image/png", pngB64)))
	if got.Path != want {
		t.Fatalf("the path is %q, want %q", got.Path, want)
	}
	raw, err := os.ReadFile(filepath.Join(d.root, "checklist", "assets", filepath.Base(want)))
	if err != nil || !slices.Equal(raw, pngBytes) {
		t.Fatalf("the file is %v, %v", raw, err)
	}
	// The same bytes and name give the same path.
	if again := decode[artifacts.AssetsPutResult](t, call(t, a, owner, putAsset("logo.png", "image/png", pngB64))); again.Path != want {
		t.Fatalf("the second upload gave %q", again.Path)
	}
	// The list gives the name of the page, the type and the size of the file.
	list := decode[artifacts.AssetsListResult](t, call(t, a, owner, assetsReq("list", nil)))
	if len(list.Assets) != 1 || list.Assets[0] != (artifacts.Asset{Path: want, Name: "logo.png", MIME: "image/png", Bytes: int64(len(pngBytes))}) {
		t.Fatalf("the list gave %+v", list.Assets)
	}
	// A text file with the MIME type of a PNG is invalid, and so is a type out of the list.
	wantCode(t, refuse(t, a, owner, putAsset("logo.png", "image/png", base64.StdEncoding.EncodeToString([]byte("not a picture")))), "invalid")
	wantCode(t, refuse(t, a, owner, putAsset("page.html", "text/html", "PGh0bWw+")), "invalid")
	wantCode(t, refuse(t, a, owner, putAsset("logo.png", "image/png", "not base64!")), "invalid")
	// A file over MaxDownloadBytes is too large.
	wantCode(t, refuse(t, a, owner, putAsset("big.pdf", "application/pdf", base64.StdEncoding.EncodeToString(make([]byte, artifacts.MaxDownloadBytes+1)))), artifacts.CodeTooLarge)
	// Each type of the list passes, with the extension of its type.
	svg := []byte("<?xml version=\"1.0\"?>\n<!-- a mark -->\n<svg xmlns=\"http://www.w3.org/2000/svg\"><rect/></svg>")
	pdf := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\n%%EOF")
	for _, c := range []struct {
		name, mime, ext string
		raw             []byte
	}{
		{"mark", "image/svg+xml", "svg", svg},
		{"paper", "application/pdf", "pdf", pdf},
		{"photo", "image/jpeg", "jpg", jpegBytes},
		{"dot", "image/gif", "gif", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")},
		{"pic", "image/webp", "webp", []byte("RIFF\x04\x00\x00\x00WEBPVP8 ")},
	} {
		got := decode[artifacts.AssetsPutResult](t, call(t, a, owner, putAsset(c.name+"."+c.ext, c.mime, base64.StdEncoding.EncodeToString(c.raw))))
		if want := "assets/" + assetFile(c.raw, c.name, c.ext); got.Path != want {
			t.Fatalf("%s gave %q, want %q", c.mime, got.Path, want)
		}
	}
	// An SVG whose root is another tag is invalid, and a GIF needs GIF bytes.
	wantCode(t, refuse(t, a, owner, putAsset("fake.svg", "image/svg+xml", base64.StdEncoding.EncodeToString([]byte(`<html><svg/></html>`)))), "invalid")
	wantCode(t, refuse(t, a, owner, putAsset("fake.gif", "image/gif", pngB64)), "invalid")
	// The name keeps its base and loses its path; a bad name is invalid.
	got = decode[artifacts.AssetsPutResult](t, call(t, a, owner, putAsset("../My Logo.PNG", "image/png", pngB64)))
	if got.Path != "assets/"+assetFile(pngBytes, "My-Logo", "png") {
		t.Fatalf("the name gave %q", got.Path)
	}
	wantCode(t, refuse(t, a, owner, putAsset(".png", "image/png", pngB64)), "invalid")
	// The limit is 20 uploads each minute for an artifact: the 21st waits.
	for range AssetsPerMinute - 8 {
		call(t, a, owner, putAsset("more.png", "image/png", pngB64))
	}
	err = refuse(t, a, owner, putAsset("more.png", "image/png", pngB64))
	var rate *artifacts.RateLimitError
	if !errors.As(err, &rate) || rate.RetryAfter <= 0 || rate.RetryAfter > time.Minute {
		t.Fatalf("want a rate limit, got %v", err)
	}
	// Another artifact has its own limit, and the draft shares the one of its artifact.
	call(t, a, dataPage("other", artifacts.ViewerOwner), putAsset("logo.png", "image/png", pngB64))
	// The draft shares the limit of its artifact.
	if err := refuse(t, a, dataPage("checklist@draft", artifacts.ViewerOwner), putAsset("more.png", "image/png", pngB64)); !errors.As(err, &rate) {
		t.Fatalf("the draft gave %v; want the limit of the artifact", err)
	}
	// A share reader and an export cannot upload; a share reader cannot list.
	guest := dataPage("checklist", artifacts.ShareViewer("s1"))
	wantCode(t, refuse(t, a, guest, putAsset("x.png", "image/png", pngB64)), artifacts.CodeDenied)
	wantCode(t, refuse(t, a, guest, assetsReq("list", nil)), artifacts.CodeDenied)
	wantCode(t, refuse(t, a, dataPage("checklist", artifacts.ViewerExport), putAsset("x.png", "image/png", pngB64)), artifacts.CodeDenied)
	call(t, a, dataPage("checklist", artifacts.ViewerExport), assetsReq("list", nil))
	// An artifact with no upload lists nothing.
	if none := decode[artifacts.AssetsListResult](t, call(t, a, dataPage("empty", artifacts.ViewerOwner), assetsReq("list", nil))); none.Assets == nil || len(none.Assets) != 0 {
		t.Fatalf("an empty list gave %+v", none.Assets)
	}
	// An unknown method is invalid.
	wantCode(t, refuse(t, a, owner, assetsReq("get", nil)), "invalid")
}

// jpegBytes is the head of a JPEG file.
var jpegBytes = []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0}

func TestDraftStoreAssetFallback(t *testing.T) {
	root := t.TempDir()
	d := openPageDataAt(t, root)
	got := decode[artifacts.AssetsPutResult](t, call(t, d.Assets(), dataPage("checklist", artifacts.ViewerOwner), putAsset("logo.png", "image/png", pngB64)))
	if err := os.MkdirAll(filepath.Join(root, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := dirstore.New(filepath.Join(root, "store"))
	if err != nil {
		t.Fatal(err)
	}
	// Version 1 holds a file of the same name: it wins.
	vdir := bundle(t, map[string]string{"index.html": plainHTML, got.Path: "the file of the version"})
	if _, err := store.Put(context.Background(), "checklist", os.DirFS(vdir)); err != nil {
		t.Fatal(err)
	}
	ds := NewDraftStore(store, filepath.Join(root, "drafts"), nil)
	ds.SetAssets(filepath.Join(root, "pagedata"))
	ctx := context.Background()
	for _, c := range []struct{ id, want string }{{"checklist", "the file of the version"}, {"checklist@draft", string(pngBytes)}} {
		rc, f, err := ds.OpenFile(ctx, c.id, 1, got.Path)
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		// The store of the library gives the path with the separator of the platform (a backslash on Windows).
		if err != nil || string(raw) != c.want || f.MIME != "image/png" || f.SizeBytes != int64(len(c.want)) || filepath.ToSlash(f.Path) != got.Path {
			t.Fatalf("%s: %q, %+v, %v", c.id, raw, f, err)
		}
	}
	// Another upload shows through the version and the draft.
	svg := "<svg/>"
	got = decode[artifacts.AssetsPutResult](t, call(t, d.Assets(), dataPage("checklist", artifacts.ViewerOwner), putAsset("mark.svg", "image/svg+xml", base64.StdEncoding.EncodeToString([]byte(svg)))))
	for _, id := range []string{"checklist", "checklist@draft"} {
		rc, f, err := ds.OpenFile(ctx, id, 1, got.Path)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(raw) != svg || f.MIME != "image/svg+xml" || f.SHA256 == "" {
			t.Fatalf("%s: the upload through the page is %q, %+v", id, raw, f)
		}
	}
	// A missing file stays missing, and a path out of assets does not reach the folder.
	for _, p := range []string{"assets/nope.png", "assets/../nope.png", "assets/./nope.png", "nope.png", "assets/nested/nope.png"} {
		if _, _, err := ds.OpenFile(ctx, "checklist", 1, p); !errors.Is(err, artifacts.ErrNotFound) {
			t.Fatalf("%s gave %v; want not found", p, err)
		}
	}
}

// openPageDataAt makes the page data of a folder that the test made.
func openPageDataAt(t *testing.T, root string) *PageData {
	t.Helper()
	d, err := OpenPageData(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestUserGet(t *testing.T) {
	u := User{Name: "Fritz"}
	owner := decode[artifacts.UserGetResult](t, call(t, u, dataPage("checklist", artifacts.ViewerOwner), userReq()))
	if owner != (artifacts.UserGetResult{Name: "Fritz", Role: "owner"}) {
		t.Fatalf("the owner is %+v", owner)
	}
	guest := decode[artifacts.UserGetResult](t, call(t, u, dataPage("checklist", artifacts.ShareViewer("s1")), userReq()))
	if guest != (artifacts.UserGetResult{Name: "Guest", Role: "viewer"}) {
		t.Fatalf("the share reader is %+v", guest)
	}
	if got := decode[artifacts.UserGetResult](t, call(t, User{}, dataPage("checklist", artifacts.ViewerOwner), userReq())); got.Name != "Owner" {
		t.Fatalf("the default owner is %+v", got)
	}
	wantCode(t, refuse(t, u, dataPage("checklist", artifacts.ViewerOwner), req(artifacts.CapUser, "set", nil)), "invalid")
}
