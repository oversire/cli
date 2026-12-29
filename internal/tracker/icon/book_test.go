package icon_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/icon"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var (
	red    = color.RGBA{R: 255, A: 255}
	green  = color.RGBA{G: 255, A: 255}
	blue   = color.RGBA{B: 255, A: 255}
	yellow = color.RGBA{R: 255, G: 255, A: 255}
)

func picture(c color.Color, side int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range side * side {
		img.Set(i%side, i/side, c)
	}
	return img
}

func pngOf(c color.Color, side int) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, picture(c, side))
	return b.Bytes()
}

// web answers the image downloads by URL and keeps the trusted hosts.
type web struct {
	images  map[string][]byte
	trusted []string
}

func (w *web) Fetch(_ context.Context, address string, trusted []string) ([]byte, error) {
	w.trusted = append(w.trusted, trusted...)
	raw, ok := w.images[address]
	if !ok {
		return nil, errors.New("the image answered 404 Not Found")
	}
	return raw, nil
}

// gh answers `gh api PATH`.
type gh map[string]any

func (g gh) Run(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
	v, ok := g[args[1]]
	if !ok {
		return nil, nil, errors.New("HTTP 404")
	}
	raw, err := json.Marshal(v)
	return raw, nil, err
}

func newBook(t *testing.T, o icon.Options, p source.Project, local settings.ProjectSettings) *icon.Book {
	t.Helper()
	p.Identifier = "ACME"
	o.Projects = func() []source.Project { return []source.Project{p} }
	o.Settings = func() settings.Settings {
		return settings.Settings{Projects: settings.ProjectsSettings{Settings: map[string]settings.ProjectSettings{"ACME": local}}}
	}
	if o.Data == "" {
		o.Data = t.TempDir()
	}
	if o.GitHub == nil {
		o.GitHub = gh{}
	}
	if o.Fetcher == nil {
		o.Fetcher = &web{}
	}
	if o.Hosts == nil {
		o.Hosts = func(vendors.ProjectRef) []string { return nil }
	}
	o.Changed, o.Log = func() {}, slog.New(slog.DiscardHandler)
	return icon.NewBook(o)
}

func TestProjectIcon(t *testing.T) {
	var jpg bytes.Buffer
	_ = jpeg.Encode(&jpg, picture(red, 8), nil)
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		{"png", pngOf(red, 128), true},
		{"jpeg", jpg.Bytes(), true},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script></svg>`), false},
		{"large file", append(pngOf(red, 8), make([]byte, 1<<20)...), false},
		{"large pixels", pngOf(red, 1025), false},
	} {
		t.Run("upload "+tc.name, func(t *testing.T) {
			b := newBook(t, icon.Options{}, source.Project{}, settings.ProjectSettings{})
			err := b.Upload("ACME", tc.raw)
			raw, has := b.Image("acme", false)
			if (err == nil) != tc.ok || has != tc.ok {
				t.Fatal(err, has)
			}
			if tc.ok {
				if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
					t.Fatal(err)
				}
				if b.Looks()["ACME"].Mark != icon.MarkImage || b.Remove("ACME") != nil || b.Looks()["ACME"].Mark != icon.MarkLetter {
					t.Fatal(b.Looks())
				}
			}
		})
	}

	logo := &source.ProjectLogo{Kind: "image", Value: "https://tracker.example/logo.png"}
	remote := &web{images: map[string][]byte{logo.Value: pngOf(green, 8), "https://avatars.example/acme?s=128": pngOf(yellow, 8)}}
	hub := gh{
		"users/acme": map[string]string{"avatar_url": "https://avatars.example/acme"},
		"repos/acme/app/contents/.github/logo.png": map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(pngOf(blue, 8))},
	}
	for _, tc := range []struct {
		name, icon string
		logo       *source.ProjectLogo
		links      []string
		upload     bool
		mark       string
		want       color.RGBA
	}{
		{name: "upload first", upload: true, logo: logo, links: []string{"acme/app"}, mark: icon.MarkImage, want: red},
		{name: "then the tracker", logo: logo, links: []string{"acme/app"}, mark: icon.MarkImage, want: green},
		{name: "then the repo", links: []string{"acme/app"}, mark: icon.MarkImage, want: blue},
		{name: "then the org", links: []string{"acme/none"}, mark: icon.MarkImage, want: yellow},
		{name: "a bad tracker image", logo: &source.ProjectLogo{Kind: "image", Value: "http://tracker.example/logo.png"}, mark: icon.MarkLetter},
		{name: "tracker emoji", logo: &source.ProjectLogo{Kind: "emoji", Value: "🚀"}, links: []string{"acme"}, mark: icon.MarkEmoji},
		{name: "choice org", icon: "org:acme", logo: logo, upload: true, mark: icon.MarkImage, want: yellow},
		{name: "choice repo", icon: "repo:acme/app", logo: logo, mark: icon.MarkImage, want: blue},
		{name: "choice tracker", icon: "tracker", logo: logo, upload: true, mark: icon.MarkImage, want: green},
		{name: "choice letter", icon: "letter", logo: logo, upload: true, mark: icon.MarkLetter},
		{name: "choice upload with none", icon: "upload", logo: logo, mark: icon.MarkLetter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBook(t, icon.Options{Fetcher: remote, GitHub: hub}, source.Project{Logo: tc.logo},
				settings.ProjectSettings{Icon: tc.icon, GitHub: tc.links, Favorite: true})
			if tc.upload {
				if err := b.Upload("ACME", pngOf(red, 8)); err != nil {
					t.Fatal(err)
				}
			}
			b.Sync(t.Context())
			if got := b.Looks()["ACME"]; got.Mark != tc.mark || !got.Favorite {
				t.Fatalf("%+v", got)
			}
			raw, ok := b.Image("ACME", false)
			if ok != (tc.mark == icon.MarkImage) {
				t.Fatal(ok)
			}
			if ok {
				img, err := png.Decode(bytes.NewReader(raw))
				if err != nil || color.RGBAModel.Convert(img.At(0, 0)) != tc.want {
					t.Fatal(img.At(0, 0), err)
				}
			}
		})
	}

	// The fetcher trusts the hosts of the tracker account.
	tracker := &web{}
	newBook(t, icon.Options{Fetcher: tracker, Hosts: func(vendors.ProjectRef) []string { return []string{"tracker.local"} }},
		source.Project{Logo: logo}, settings.ProjectSettings{}).Sync(t.Context())
	if !slices.Equal(tracker.trusted, []string{"tracker.local"}) {
		t.Fatal(tracker.trusted)
	}

	// The first start on the home copies the uploads of the app one time, and the move of the home takes them.
	app := t.TempDir()
	if err := os.WriteFile(filepath.Join(app, "ACME.png"), pngOf(red, 8), 0o600); err != nil {
		t.Fatal(err)
	}
	old := newBook(t, icon.Options{}, source.Project{}, settings.ProjectSettings{Icon: "letter"})
	if err := old.ImportUploads(app); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, r := range server.NewIconRoutes(old).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	next := newBook(t, icon.Options{}, source.Project{}, settings.ProjectSettings{})
	if n, offline, err := server.NewIconRoutes(next).TakeHome(t.Context(), srv.URL, "t"); n != 1 || offline || err != nil {
		t.Fatal(n, offline, err)
	}
	if _, ok := next.Image("ACME", true); !ok {
		t.Fatal("no upload")
	}
	for path, want := range map[string]int{"/v1/projects/NOPE/icon": http.StatusNotFound, "/v1/projects/ACME/icon": http.StatusNotFound,
		"/v1/projects/ACME/icon?source=upload": http.StatusOK} {
		res, err := http.Get(srv.URL + path)
		if err != nil || res.StatusCode != want {
			t.Fatal(path, res.StatusCode, err)
		}
		_ = res.Body.Close()
	}
	put, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/projects/ACME/icon", strings.NewReader("<svg/>"))
	if res, err := http.DefaultClient.Do(put); err != nil || res.StatusCode != http.StatusBadRequest {
		t.Fatal(res, err)
	}
}
