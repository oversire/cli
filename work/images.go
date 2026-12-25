package work

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
)

const imageMost = 20 << 20

// Images serves the bytes of the pictures of the items, so a page holds no address of the tracker.
type Images struct {
	b      *Board
	client *http.Client
}

func NewImages(b *Board) *Images { return &Images{b, &http.Client{Timeout: time.Minute}} }

// Routes gives the picture route. home sends a call to the machine that reads the trackers.
func (m *Images) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{{Pattern: "GET /v1/item-images/{id}", Access: server.Member, Handle: home(m.get)}}
}

func (m *Images) get(w http.ResponseWriter, r *http.Request) {
	q, id := r.URL.Query(), r.PathValue("id")
	var address string
	var err error
	switch {
	case q.Get("key") != "":
		address, err = m.ofItem(r.Context(), q.Get("key"), id)
	case q.Get("project") != "" && q.Get("intake") != "":
		address, err = m.ofIntake(r.Context(), q.Get("project"), q.Get("intake"), id)
	default:
		server.WriteError(w, http.StatusBadRequest, "Give key, or project and intake.")
		return
	}
	var data []byte
	if err == nil && address != "" {
		data, err = m.fetch(r.Context(), address)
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

// ofItem gives the address of a picture of the description, a comment or an attachment. No picture gives no address.
func (m *Images) ofItem(ctx context.Context, key, id string) (string, error) {
	it, err := m.b.Item(key)
	if err != nil {
		return "", nil
	}
	t, err := m.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return "", err
	}
	ctx = provider.WithUser(ctx)
	if assets, ok := t.(provider.AssetResolver); ok {
		if slices.Contains(assets.AssetIDs(it.Item.Body), id) {
			return assets.AssetURL(ctx, id)
		}
		comments, err := t.Comments(ctx, it.Ref())
		if err != nil {
			return "", err
		}
		if slices.Contains(pictureIDs(t, "", comments), id) {
			return assets.AssetURL(ctx, id)
		}
	}
	reader, ok := t.(provider.AttachmentReader)
	if !ok {
		return "", nil
	}
	files, err := reader.Attachments(ctx, it.Ref())
	if err != nil {
		return "", err
	}
	n := slices.IndexFunc(files, func(a provider.Attachment) bool { return a.ID == id && strings.HasPrefix(a.MimeType, "image/") })
	if n < 0 {
		return "", nil
	}
	return reader.AttachmentURL(ctx, it.Ref(), files[n])
}

// ofIntake gives the address of a picture of the description of an intake item.
func (m *Images) ofIntake(ctx context.Context, project, intake, id string) (string, error) {
	s, err := m.b.Project(project)
	if err != nil {
		return "", nil
	}
	hit, err := m.b.FindIntake(ctx, s, intake)
	if errors.Is(err, provider.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	d, _, err := m.b.IntakeText(ctx, s, hit.Item)
	if err != nil {
		return "", err
	}
	t, err := m.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return "", err
	}
	assets, ok := t.(provider.AssetResolver)
	if !ok || !slices.Contains(assets.AssetIDs(d.Body), id) {
		return "", nil
	}
	return assets.AssetURL(provider.WithUser(ctx), id)
}

// fetch reads a signed address. It sends no token.
func (m *Images) fetch(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("The address of the picture is not correct.")
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, errors.New("The picture did not load.") // the address is signed, so it is not in the text
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("The picture did not load: " + res.Status)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, imageMost+1))
	if err != nil || len(data) > imageMost {
		return nil, errors.New("The picture is larger than 20 MB, or did not load.")
	}
	return data, nil
}
