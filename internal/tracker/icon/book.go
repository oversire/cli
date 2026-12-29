// Package icon gives how each project shows: its image, emoji or letter (OVERSIRE-1318). The rules of the
// source are those of the project icons of the app.
package icon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // decodes JPEG
	"image/png"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/settings"
	trackersource "github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// Values of ProjectLook.Mark.
const (
	MarkImage  = "image"
	MarkEmoji  = "emoji"
	MarkLetter = "letter"
)

// How one project shows.
//
//contract:project-look
type ProjectLook struct {
	Mark  string `json:"mark" contract:"enum=image|emoji|letter type=string"`
	Emoji string `json:"emoji,omitempty"`
	// #RRGGBB of the letter. Missing: the page picks one.
	Color    string `json:"color,omitempty"` // #RRGGBB of the letter; empty: the page picks one
	Hidden   bool   `json:"hidden,omitempty"`
	Muted    bool   `json:"muted,omitempty"`
	Favorite bool   `json:"favorite,omitempty"`
	// Changes with the image of GET /v1/projects/{key}/icon.
	Rev string `json:"rev,omitempty"`
}

const (
	MaxUpload     = 1 << 20 // the most bytes of a picture of the user
	maxUploadSide = 1024
	maxRemoteSide = 4096
	maxAge        = 24 * time.Hour // the time between two fetches of one source
)

// ErrImage is the answer to a picture that OverSire does not keep.
var ErrImage = errors.New("The image is a PNG or a JPEG of at most 1 MB and 1024 x 1024 pixels.") //nolint:staticcheck // a person reads the text

// keyRE is an upper-case project identifier, safe as a file name.
var keyRE = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{0,63}$`)

// ValidKey tells if key is the upper-case identifier of a project that can have a picture.
func ValidKey(key string) bool { return keyRE.MatchString(key) }

// Runner runs gh (proc.Local).
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Fetcher is the network: it gets one image from an HTTPS address.
type Fetcher interface {
	// Fetch can reach the trusted hosts also at a private address.
	Fetch(ctx context.Context, address string, trusted []string) ([]byte, error)
}

// Options are the parts of the daemon that Book reads.
type Options struct {
	Data     string // uploads are in Data/icons, remote images in Data/cache/icons
	Projects func() []trackersource.Project
	Settings func() settings.Settings
	GitHub   Runner
	// Hosts gives the hosts of the tracker account of a project. An image on one of them can have a private address.
	Hosts   func(vendors.ProjectRef) []string
	Fetcher Fetcher
	Changed func() // an image changed
	Log     *slog.Logger
}

// Book keeps the images of the projects.
type Book struct {
	o    Options
	kick chan struct{}

	mu    sync.Mutex
	tried map[string]time.Time // cache name to the last fetch
}

func NewBook(o Options) *Book {
	b := &Book{o: o, kick: make(chan struct{}, 1), tried: map[string]time.Time{}}
	if raw, err := os.ReadFile(b.index()); err == nil {
		_ = json.Unmarshal(raw, &b.tried) // a bad file: each source is due
	}
	return b
}

func (b *Book) index() string                { return filepath.Join(b.o.Data, "cache", "icons", "index.json") }
func (b *Book) uploadPath(key string) string { return filepath.Join(b.o.Data, "icons", key+".png") }
func (b *Book) cachePath(name string) string {
	return filepath.Join(b.o.Data, "cache", "icons", name+".png")
}

// Project gives the tracked project of an identifier.
func (b *Book) Project(key string) (trackersource.Project, bool) {
	all := b.o.Projects()
	i := slices.IndexFunc(all, func(p trackersource.Project) bool { return strings.EqualFold(p.Identifier, key) })
	if i < 0 || !keyRE.MatchString(strings.ToUpper(key)) {
		return trackersource.Project{}, false
	}
	return all[i], true
}

// Looks gives the look of each tracked project by its upper-case identifier.
func (b *Book) Looks() map[string]ProjectLook {
	s := b.o.Settings()
	out := map[string]ProjectLook{}
	for _, p := range b.o.Projects() {
		key := strings.ToUpper(p.Identifier)
		if !keyRE.MatchString(key) {
			continue
		}
		local := s.Project(key)
		look := ProjectLook{Mark: MarkLetter, Color: local.Color, Hidden: local.Hidden, Muted: local.Muted, Favorite: local.Favorite}
		if p.Logo != nil && p.Logo.Kind == "icon" && p.Logo.Color != "" {
			look.Color = p.Logo.Color
		}
		src := b.current(key, p, local)
		switch src.kind {
		case emojiSource:
			look.Mark, look.Emoji = MarkEmoji, src.value
		case letterSource:
		default:
			if st, err := os.Stat(b.path(src)); err == nil {
				look.Mark, look.Rev = MarkImage, strconv.FormatInt(st.ModTime().UnixNano(), 36)+"-"+strconv.FormatInt(st.Size(), 36)
			}
		}
		out[key] = look
	}
	return out
}

// Image gives the PNG that a project shows now. upload gives only the image that the user sent.
func (b *Book) Image(key string, upload bool) ([]byte, bool) {
	p, ok := b.Project(key)
	if !ok {
		return nil, false
	}
	key = strings.ToUpper(key)
	path := b.uploadPath(key)
	if !upload {
		src := b.current(key, p, b.o.Settings().Project(key))
		if src.kind == emojiSource || src.kind == letterSource {
			return nil, false
		}
		path = b.path(src)
	}
	raw, err := os.ReadFile(path)
	return raw, err == nil
}

// decode checks a picture and gives it as PNG, which drops its metadata. The header is read first, so a small file
// with very large pixels is not decoded.
func decode(raw []byte, side int) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "png" && format != "jpeg" || cfg.Width > side || cfg.Height > side {
		return nil, ErrImage
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrImage
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Upload keeps the picture of the user for a project.
func (b *Book) Upload(key string, raw []byte) error {
	if len(raw) > MaxUpload {
		return ErrImage
	}
	out, err := decode(raw, maxUploadSide)
	if err != nil {
		return err
	}
	if err := config.WriteFile(b.uploadPath(strings.ToUpper(key)), out, 0o600); err != nil {
		return err
	}
	b.o.Changed()
	return nil
}

// Remove deletes the picture of the user.
func (b *Book) Remove(key string) error {
	err := os.Remove(b.uploadPath(strings.ToUpper(key)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	b.o.Changed()
	return nil
}

// ImportUploads copies the pictures that the app of this machine kept in <config>/icons. It runs one time: after the
// copy, Data/icons exists.
func (b *Book) ImportUploads(from string) error {
	to := filepath.Join(b.o.Data, "icons")
	if _, err := os.Stat(to); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	files, err := filepath.Glob(filepath.Join(from, "*.png"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		key := strings.TrimSuffix(filepath.Base(f), ".png")
		raw, err := os.ReadFile(f)
		if err != nil || !keyRE.MatchString(key) {
			continue
		}
		if out, err := decode(raw, maxUploadSide); err == nil {
			if err := config.WriteFile(b.uploadPath(key), out, 0o600); err != nil {
				return fmt.Errorf("import the icon of %s: %w", key, err)
			}
		}
	}
	return nil
}
