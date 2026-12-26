// Package snap keeps the screenshot baskets of the home and sends them (OVERSIRE-1324). The pictures leave its folder
// only by a send. The types are those of contract/schema/snap.json.
package snap

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // an upload can be a JPEG
	"image/png"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// MaxImage is the largest upload in bytes.
const MaxImage = 20 << 20

// The event kinds of a basket. Contract: event-kinds.json.
const (
	KindSnapAdded = "snap.added"
	KindSnapSent  = "snap.sent"
)

const (
	maxPixels   = 40_000_000
	maxStore    = 500 << 20
	maxText     = 200 // the app and the title of a window
	defaultDays = 30
)

var nameRx = regexp.MustCompile(`^[a-z0-9-]{1,80}$`)

// desk is the launch desk of the sessions machine (launch.Desk).
type desk interface {
	Machine() string
	InCheckout(ctx context.Context, p source.ProjectSnapshot, title string) (
		func(ctx context.Context, key, prompt string) (launch.Started, error), error)
	Order(ctx context.Context, machine string, p session.Payload, wait time.Duration) (*session.WorkOrderResult, error)
}

// Options holds what a Book reads and writes.
type Options struct {
	Dir      string // the folder of the baskets
	Machine  string // this machine, the home
	Board    *work.Board
	Settings *settings.Book
	Acts     launch.Invoker // the writes of the tracker
	Desk     desk
	Session  func(id string) (session.DaemonSession, bool)            // a session of this machine
	Rows     func(ctx context.Context, session string, d event.Draft) // the event rows
	Vendor   func(id string) string                                   // the name of a vendor
	Now      func() time.Time
}

// Book is the baskets of the home. Each basket is a folder with basket.json and one PNG for each screenshot.
type Book struct {
	o       Options
	mu      sync.Mutex      // held for each read and write of the folder
	busy    map[string]bool // the baskets that a send holds
	changed func()
}

func NewBook(o Options) *Book { return &Book{o: o, busy: map[string]bool{}, changed: func() {}} }

// OnChange runs fn after each change of a basket. fn must not call the book.
func (b *Book) OnChange(fn func()) { b.changed = fn }

// Waiting counts the screenshots that did not go out.
func (b *Book) Waiting() (n int, err error) {
	list, err := b.List()
	for _, k := range list.Baskets {
		if k.State != SnapSent {
			n += len(k.Shots)
		}
	}
	return n, err
}

// record is basket.json. ItemID and ItemProject name the item of a partial basket for its uploads.
type record struct {
	SnapBasket
	ItemID      string `json:"itemId,omitempty"`
	ItemProject string `json:"itemProject,omitempty"`
}

// touched is the time of the last change that the user made.
func (r record) touched() time.Time {
	at := r.CreatedAt
	for _, s := range r.Shots {
		if s.AddedAt.After(at) {
			at = s.AddedAt
		}
	}
	return at
}

func (r record) shot(id string) (SnapShot, bool) {
	i := slices.IndexFunc(r.Shots, func(s SnapShot) bool { return s.ID == id })
	if i < 0 {
		return SnapShot{}, false
	}
	return r.Shots[i], true
}

// The statuses of the refusals are those of HTTP.
const (
	statusBadRequest  = 400
	statusForbidden   = 403
	statusNotFound    = 404
	statusConflict    = 409
	statusTooLarge    = 413
	statusUnsupported = 415
	statusStoreFull   = 507
)

// Refusal is a request that the caller can fix. Status is the status of HTTP.
type Refusal struct {
	Status int
	Text   string
}

func (r Refusal) Error() string { return r.Text }

func refuse(status int, format string, a ...any) error {
	return Refusal{status, fmt.Sprintf(format, a...)}
}

var errNoBasket = Refusal{statusNotFound, "No such basket."}

func (b *Book) path(parts ...string) string {
	return filepath.Join(append([]string{b.o.Dir}, parts...)...)
}

func (b *Book) get(id string) (record, error) {
	var r record
	if !nameRx.MatchString(id) {
		return r, errNoBasket
	}
	raw, err := os.ReadFile(b.path(id, "basket.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return r, errNoBasket
	}
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(raw, &r)
}

func (b *Book) save(r *record) error {
	r.Revision++
	defer b.changed()
	return config.WriteJSON(b.path(r.ID, "basket.json"), r)
}

// all gives the baskets, the last changed one first. It removes the sent ones that are older than the setting.
func (b *Book) all() ([]record, error) {
	dirs, err := os.ReadDir(b.o.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	days := b.o.Settings.Now().Snap.KeepDays
	if days <= 0 {
		days = defaultDays
	}
	limit := b.o.Now().AddDate(0, 0, -days)
	var out []record
	for _, d := range dirs {
		r, err := b.get(d.Name())
		switch {
		case err != nil: // not a basket
		case r.State == SnapSent && r.SentAt != nil && r.SentAt.Before(limit):
			if err := os.RemoveAll(b.path(r.ID)); err != nil {
				return nil, err
			}
		default:
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, z record) int { return cmp.Or(z.touched().Compare(a.touched()), cmp.Compare(z.ID, a.ID)) })
	return out, nil
}

// List gives the baskets.
func (b *Book) List() (SnapList, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.all()
	out := SnapList{Baskets: []SnapBasket{}}
	for _, r := range all {
		out.Baskets = append(out.Baskets, r.SnapBasket)
	}
	return out, err
}

// One gives a basket with its ticket text.
func (b *Book) One(id string) (SnapBasket, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.get(id)
	if err == nil && len(r.Shots) > 0 {
		t := ticket(r.SnapBasket)
		r.Title, r.Text = t.title(), t.markdown()
	}
	return r.SnapBasket, err
}

// Upload is one screenshot that comes in. With no Basket, it goes into the open basket of Project, else of the project
// that the window names, else of the last used one.
type Upload struct {
	Basket, Project, App, Title string
	Kind                        SnapKind
	Image                       []byte
}

// decode checks a picture and gives it as PNG, which drops its metadata. The header is read first, so a small file
// with very large pixels is not decoded.
func decode(raw []byte) ([]byte, image.Config, error) {
	tooLarge := refuse(statusTooLarge, "The picture is too large. The limit is %d MB and %d megapixels.",
		MaxImage>>20, maxPixels/1_000_000)
	notPicture := refuse(statusUnsupported, "Send a PNG or a JPEG picture.")
	if len(raw) > MaxImage {
		return nil, image.Config{}, tooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "png" && format != "jpeg" {
		return nil, cfg, notPicture
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, cfg, tooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, cfg, notPicture
	}
	var out bytes.Buffer
	err = png.Encode(&out, img)
	return out.Bytes(), cfg, err
}

// Add keeps one screenshot.
func (b *Book) Add(ctx context.Context, who event.Actor, u Upload) (SnapAdded, error) {
	var none SnapAdded
	data, cfg, err := decode(u.Image)
	if err != nil {
		return none, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.all()
	if err != nil {
		return none, err
	}
	if b.size()+int64(len(data)) > maxStore {
		return none, refuse(statusStoreFull, "The basket store is full. Send or remove a basket.")
	}
	window, title := app.Clip(u.App, maxText), app.Clip(u.Title, maxText)
	guess := b.guess(window, title)
	r, err := b.target(u.Basket, u.Project, guess, all)
	if err != nil {
		return none, err
	}
	kind := u.Kind
	if kind != SnapWindow && kind != SnapArea {
		kind = SnapPaste
	}
	shot := SnapShot{ID: app.RandomHex(4), Kind: kind, App: window, Title: title, Guess: guess, Width: cfg.Width,
		Height: cfg.Height, Marks: []SnapMark{}, AddedAt: b.o.Now().UTC().Truncate(time.Second)}
	if err := config.WriteFile(b.path(r.ID, shot.ID+".png"), data, 0o600); err != nil {
		return none, err
	}
	r.Shots = append(r.Shots, shot)
	if err := b.save(&r); err != nil {
		return none, err
	}
	of := ""
	if r.Project != "" {
		of = " to the " + r.Project + " basket"
	}
	b.row(ctx, who, r, KindSnapAdded, "snap:"+r.ID+":"+shot.ID, "", "Added a screenshot"+of, map[string]any{})
	return SnapAdded{Basket: r.ID, Shot: shot.ID}, nil
}

// size is the bytes of the files of all baskets.
func (b *Book) size() (n int64) {
	_ = filepath.WalkDir(b.o.Dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// target gives the basket of a new screenshot: the basket of the caller, else the open basket of the project.
func (b *Book) target(id, project, guess string, all []record) (record, error) {
	if id != "" {
		r, err := b.claim(id)
		if err == nil && r.State != SnapOpen {
			err = refuse(statusConflict, "This basket was sent.")
		}
		return r, err
	}
	why := SnapPicked
	switch {
	case project != "":
		p, err := b.o.Board.Project(project)
		if err != nil {
			return record{}, err
		}
		project = p.Summary.Identifier
	case guess != "":
		project, why = guess, SnapFromWindow
	case len(all) > 0:
		project, why = all[0].Project, SnapLastUsed
	default:
		why = ""
	}
	open := func(r record) bool { return r.State == SnapOpen && r.Project == project && !b.busy[r.ID] }
	if i := slices.IndexFunc(all, open); i >= 0 {
		return all[i], nil
	}
	now := b.o.Now()
	base := strings.Trim(now.Format("2006-01-02-150405")+"-"+words(project, "-"), "-")
	name := base
	for i := 2; ; i++ {
		if _, err := os.Stat(b.path(name)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return record{SnapBasket: SnapBasket{ID: name, Project: project, Why: why, State: SnapOpen,
		CreatedAt: now.UTC().Truncate(time.Second), Shots: []SnapShot{}}}, nil
}

// words gives the ASCII letters and digits of s in lower case, with sep between the runs.
func words(s, sep string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), sep)
}

// guess gives the project that a window names, else "": the longest name of 3 or more letters in its title and app.
// The names of a project are its identifier, its title, its repos and its workspace folder.
func (b *Book) guess(app, title string) (found string) {
	projects, err := b.o.Board.Projects()
	if err != nil {
		return ""
	}
	text, set, best := " "+words(title+" "+app, " ")+" ", b.o.Settings.Now(), 0
	for _, p := range projects {
		if p.Summary.Closed {
			continue
		}
		of := set.Project(p.Summary.Identifier)
		names := []string{p.Summary.Identifier, p.Summary.Title,
			path.Base(filepath.ToSlash(cmp.Or(set.Projects.Orca.Roots[p.Summary.Ref.StoreKey()], of.OrcaRoot)))}
		for _, repo := range of.GitHub {
			names = append(names, path.Base(repo))
		}
		for _, n := range names {
			if n = words(n, " "); len(n) >= 3 && len(n) > best && strings.Contains(text, " "+n+" ") {
				best, found = len(n), p.Summary.Identifier
			}
		}
	}
	return found
}

// row writes the event row of a basket. A title of a window is in no summary.
func (b *Book) row(ctx context.Context, who event.Actor, r record, kind, id, item, summary string, payload map[string]any) {
	payload["basket"], payload["count"] = r.ID, len(r.Shots)
	raw, _ := json.Marshal(payload) // strings and numbers
	b.o.Rows(ctx, "", event.Draft{ID: id, At: b.o.Now().UTC(), Kind: kind, Item: item, Project: r.Project,
		Machine: b.o.Machine, ActorType: who.Type, Actor: who.Name, Via: who.Via, Summary: summary, Payload: raw})
}

// claim gives a basket that a send or an edit can change. The caller holds mu.
func (b *Book) claim(id string) (record, error) {
	r, err := b.get(id)
	if err == nil && b.busy[id] {
		err = refuse(statusConflict, "This basket is being sent.")
	}
	return r, err
}

// Set replaces the project and the screenshots of an open basket. A screenshot that in does not name is removed, and a
// basket with no screenshot too.
func (b *Book) Set(id string, in SnapSet) (SnapBasket, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var none SnapBasket
	r, err := b.claim(id)
	switch {
	case err != nil:
		return none, err
	case r.State != SnapOpen:
		return none, refuse(statusConflict, "This basket was sent.")
	case in.Revision != r.Revision:
		return none, refuse(statusConflict, "The basket changed. Load it again.")
	}
	if err := b.move(&r, in.Project); err != nil {
		return none, err
	}
	shots := []SnapShot{}
	for _, e := range in.Shots {
		s, ok := r.shot(e.ID)
		if !ok || slices.ContainsFunc(shots, func(o SnapShot) bool { return o.ID == e.ID }) {
			return none, refuse(statusBadRequest, "The basket has no screenshot %s, or it is there two times.", e.ID)
		}
		shots = append(shots, edited(s, e))
	}
	for _, old := range r.Shots {
		if !slices.ContainsFunc(shots, func(s SnapShot) bool { return s.ID == old.ID }) {
			if err := os.Remove(b.path(r.ID, old.ID+".png")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return none, err
			}
		}
	}
	r.Shots = shots
	if len(shots) == 0 {
		defer b.changed()
		return r.SnapBasket, os.RemoveAll(b.path(r.ID))
	}
	err = b.save(&r)
	return r.SnapBasket, err
}

// move changes the project of r. A project has one open basket.
func (b *Book) move(r *record, project string) error {
	if project == r.Project {
		return nil
	}
	p, err := b.o.Board.Project(project)
	if err != nil {
		return err
	}
	all, err := b.all()
	if err != nil {
		return err
	}
	key := p.Summary.Identifier
	if slices.ContainsFunc(all, func(o record) bool { return o.ID != r.ID && o.State == SnapOpen && o.Project == key }) {
		return refuse(statusConflict, "%s has an open basket. Send or remove that basket first.", key)
	}
	r.Project, r.Why = key, SnapPicked
	return nil
}

// within cuts r to the area of. ok is false when nothing stays.
func within(r, of SnapRect) (SnapRect, bool) {
	a := image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H).Intersect(image.Rect(of.X, of.Y, of.X+of.W, of.Y+of.H))
	return SnapRect{X: a.Min.X, Y: a.Min.Y, W: a.Dx(), H: a.Dy()}, !a.Empty()
}

// area is the part of the picture that a screenshot shows.
func area(s SnapShot) SnapRect {
	if s.Crop != nil {
		return *s.Crop
	}
	return SnapRect{W: s.Width, H: s.Height}
}

// edited gives s with the note, the crop and the marks of e. A crop cuts the marks.
func edited(s SnapShot, e SnapShotEdit) SnapShot {
	full := SnapRect{W: s.Width, H: s.Height}
	s.Note, s.Crop = strings.TrimSpace(e.Note), nil
	if e.Crop != nil {
		if c, ok := within(*e.Crop, full); ok && c != full {
			s.Crop = &c
		}
	}
	s.Marks = []SnapMark{}
	for _, m := range e.Marks {
		if rect, ok := within(m.Rect, area(s)); ok {
			s.Marks = append(s.Marks, SnapMark{Rect: rect, Note: strings.TrimSpace(m.Note)})
		}
	}
	return s
}

// Remove removes a basket with its pictures.
func (b *Book) Remove(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.claim(id); err != nil {
		return err
	}
	defer b.changed()
	return os.RemoveAll(b.path(id))
}

// Image gives the PNG of a screenshot: the whole picture, or rendered with its crop and its marks.
func (b *Book) Image(id, shot string, rendered bool) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.get(id)
	if err != nil {
		return nil, err
	}
	s, ok := r.shot(shot)
	if !ok {
		return nil, refuse(statusNotFound, "No such screenshot.")
	}
	raw, err := os.ReadFile(b.path(r.ID, s.ID+".png"))
	if err != nil || !rendered {
		return raw, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return encode(marked(img, s))
}
