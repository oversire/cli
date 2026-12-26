package work

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const imageMost = 20 << 20

// FileHash is the SHA-256 hash that names the bytes of a file.
var FileHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Images reads the bytes of the pictures and the files of the items.
type Images struct {
	b      *Board
	client *http.Client // its limit is that of a file; a picture has a shorter one
}

func NewImages(b *Board) *Images { return &Images{b, &http.Client{Timeout: 10 * time.Minute}} }

// Keeper gives the store of the file bytes of the home. A draft has that of its board.
func (b *Board) Keeper(ctx context.Context) (provider.BytesKeeper, error) {
	for b.base != nil {
		b = b.base
	}
	return Adapter[provider.BytesKeeper](ctx, b, wire.AccountID{Provider: provider.BuiltinID, ID: provider.BuiltinAccount})
}

// Open gives the bytes and the name of a file: from the tracker, or from the signed address that it gives.
func (m *Images) Open(ctx context.Context, key, id string) (io.ReadCloser, string, error) {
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

// OfItem gives a picture of the description, a comment or an attachment. No picture gives no bytes.
func (m *Images) OfItem(ctx context.Context, key, id string) ([]byte, error) {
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

// OfIntake gives a picture of the description of an intake item.
func (m *Images) OfIntake(ctx context.Context, project, intake, id string) ([]byte, error) {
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
