package work

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const imageMost = 20 << 20

var fileHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Images serves the bytes of the pictures and the files of the items, so a page holds no address of the tracker. It
// also takes the bytes of a new file.
type Images struct {
	b      *Board
	client *http.Client // its limit is that of a file; a picture has a shorter one
}

func NewImages(b *Board) *Images { return &Images{b, &http.Client{Timeout: 10 * time.Minute}} }

// Routes gives the picture route and the file routes. home sends a call to the machine that reads the trackers.
func (m *Images) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/item-images/{id}", Access: server.Member, Handle: home(m.get)},
		{Pattern: "GET /v1/item-files/{id}", Access: server.Member, Handle: home(m.download)},
		{Pattern: "PUT /v1/item-files/{sha256}", Access: server.Member, Handle: home(m.put), Bytes: true},
	}
}

// keeper gives the store of the file bytes of the home. A draft has that of its board.
func (b *Board) keeper(ctx context.Context) (provider.BytesKeeper, error) {
	for b.base != nil {
		b = b.base
	}
	return Adapter[provider.BytesKeeper](ctx, b, wire.AccountID{Provider: provider.BuiltinID, ID: provider.BuiltinAccount})
}

// put keeps the bytes of a file under their hash in the ticket store, for an item.attach that comes next.
func (m *Images) put(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha256")
	if !fileHash.MatchString(sha) {
		server.WriteError(w, http.StatusBadRequest, "Give the SHA-256 hash of the file: 64 characters, 0 to 9 and a to f.")
		return
	}
	keeper, err := m.b.keeper(r.Context())
	if err != nil {
		server.Fail(w, err)
		return
	}
	has, err := keeper.HasBytes(r.Context(), sha)
	if err != nil {
		server.Fail(w, err)
		return
	}
	if has {
		_, _ = io.Copy(io.Discard, r.Body) // the caller sends the whole file before it reads the answer
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch err := keeper.PutBytes(r.Context(), sha, r.Body); {
	case errors.Is(err, provider.ErrTooLarge):
		server.WriteError(w, http.StatusRequestEntityTooLarge, "The file is larger than 100 MB.")
	case errors.Is(err, provider.ErrHash):
		server.WriteError(w, http.StatusUnprocessableEntity, "The bytes have a different hash.")
	case err != nil:
		server.Fail(w, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// download sends a file as an attachment, so a browser does not show it as a page.
func (m *Images) download(w http.ResponseWriter, r *http.Request) {
	key, id := r.URL.Query().Get("key"), r.PathValue("id")
	if key == "" {
		server.WriteError(w, http.StatusBadRequest, "Give key.")
		return
	}
	body, name, err := m.open(provider.WithUser(r.Context()), key, id)
	switch {
	case errors.Is(err, provider.ErrNotFound) || action.Refused(err):
		server.WriteError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, body) // a cut answer is an error at the caller
}

// open gives the bytes and the name of a file: from the tracker, or from the signed address that it gives.
func (m *Images) open(ctx context.Context, key, id string) (io.ReadCloser, string, error) {
	it, ok, err := m.b.find(ctx, key)
	if err == nil && !ok {
		it, ok = m.b.deleted(ctx, key)
	}
	switch {
	case err != nil:
		return nil, "", err
	case !ok:
		return nil, "", action.NotAllowed("OverSire has no item %s.", key)
	}
	t, err := m.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, "", err
	}
	if opener, ok := t.(provider.FileOpener); ok {
		body, a, err := opener.OpenFile(ctx, it.Ref(), id)
		return body, a.Name, err
	}
	reader, err := Need[provider.AttachmentReader](m.b, t, "attachments")
	if err != nil {
		return nil, "", err
	}
	files, err := reader.Attachments(ctx, it.Ref())
	if err != nil {
		return nil, "", err
	}
	n := slices.IndexFunc(files, func(a provider.Attachment) bool { return a.ID == id })
	if n < 0 {
		return nil, "", action.NotAllowed("%s has no file with that id.", key)
	}
	address, err := reader.AttachmentURL(ctx, it.Ref(), files[n])
	if err != nil {
		return nil, "", err
	}
	body, err := m.signed(ctx, "file", address)
	return body, files[n].Name, err
}

func (m *Images) get(w http.ResponseWriter, r *http.Request) {
	q, id := r.URL.Query(), r.PathValue("id")
	var data []byte
	var err error
	switch {
	case q.Get("key") != "":
		data, err = m.ofItem(r.Context(), q.Get("key"), id)
	case q.Get("project") != "" && q.Get("intake") != "":
		data, err = m.ofIntake(r.Context(), q.Get("project"), q.Get("intake"), id)
	default:
		server.WriteError(w, http.StatusBadRequest, "Give key, or project and intake.")
		return
	}
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if data == nil {
		server.WriteError(w, http.StatusNotFound, "This item has no picture with that id.")
		return
	}
	// Only the content gives the type. SVG can hold script, so it is not a picture here.
	kind := http.DetectContentType(data)
	if !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, kind) {
		server.WriteError(w, http.StatusUnsupportedMediaType, "The file is not a PNG, JPEG, GIF or WebP picture.")
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=600")
	w.Write(data)
}

// ofItem gives a picture of the description, a comment or an attachment. No picture gives no bytes.
func (m *Images) ofItem(ctx context.Context, key, id string) ([]byte, error) {
	it, err := m.b.Item(key)
	if err != nil {
		return nil, nil
	}
	t, err := m.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	ctx = provider.WithUser(ctx)
	if assets, ok := t.(provider.AssetResolver); ok {
		if slices.Contains(assets.AssetIDs(it.Item.Body), id) {
			return m.asset(ctx, assets, id)
		}
		comments, err := t.Comments(ctx, it.Ref())
		if err != nil {
			return nil, err
		}
		if slices.Contains(pictureIDs(t, "", comments), id) {
			return m.asset(ctx, assets, id)
		}
	}
	reader, ok := t.(provider.AttachmentReader)
	if !ok {
		return nil, nil
	}
	files, err := reader.Attachments(ctx, it.Ref())
	if err != nil {
		return nil, err
	}
	n := slices.IndexFunc(files, func(a provider.Attachment) bool { return a.ID == id && strings.HasPrefix(a.MimeType, "image/") })
	if n < 0 {
		return nil, nil
	}
	if opener, ok := t.(provider.FileOpener); ok {
		return picture(opener.OpenFile(ctx, it.Ref(), id))
	}
	address, err := reader.AttachmentURL(ctx, it.Ref(), files[n])
	if err != nil {
		return nil, err
	}
	return m.fetch(ctx, address)
}

// ofIntake gives a picture of the description of an intake item.
func (m *Images) ofIntake(ctx context.Context, project, intake, id string) ([]byte, error) {
	s, err := m.b.Project(project)
	if err != nil {
		return nil, nil
	}
	hit, err := m.b.FindIntake(ctx, s, intake)
	if errors.Is(err, provider.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d, _, err := m.b.IntakeText(ctx, s, hit.Item)
	if err != nil {
		return nil, err
	}
	t, err := m.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	assets, ok := t.(provider.AssetResolver)
	if !ok || !slices.Contains(assets.AssetIDs(d.Body), id) {
		return nil, nil
	}
	return m.asset(provider.WithUser(ctx), assets, id)
}

// asset gives a picture of a text. A text can hold a picture of a different item, thus the file is of no one item.
func (m *Images) asset(ctx context.Context, assets provider.AssetResolver, id string) ([]byte, error) {
	if opener, ok := assets.(provider.FileOpener); ok {
		return picture(opener.OpenFile(ctx, wire.ItemRef{}, id))
	}
	address, err := assets.AssetURL(ctx, id)
	if err != nil {
		return nil, err
	}
	return m.fetch(ctx, address)
}

// fetch reads a picture from a signed address. No address gives no bytes.
func (m *Images) fetch(ctx context.Context, address string) ([]byte, error) {
	if address == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	body, err := m.signed(ctx, "picture", address)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return limited(body)
}

// signed reads a signed address. It sends no token, and the address is not in an error.
func (m *Images) signed(ctx context.Context, what, address string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("The address of the %s is not correct.", what)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("The %s did not load.", what)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("The %s did not load: %s", what, res.Status)
	}
	return res.Body, nil
}

// picture reads a file that the tracker opened.
func picture(r io.ReadCloser, _ provider.Attachment, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return limited(r)
}

func limited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, imageMost+1))
	if err != nil || len(data) > imageMost {
		return nil, errors.New("The picture is larger than 20 MB, or did not load.")
	}
	return data, nil
}
