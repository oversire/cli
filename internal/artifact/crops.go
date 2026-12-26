package artifact

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io/fs"
	"log"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	_ "image/gif"
	_ "image/jpeg"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/app"
)

// The sizes of the crops and the limits of their queue and route: the side of the square around
// a pixel of a picture file and around a pixel that the renderer shoots, the margin around an
// element or a region, the side from which the scale is 1, the width at most of a board, the
// most jobs that wait, and the wait of the crop route at most.
const (
	cropPointSide = 256
	cropShootSide = 128
	cropMargin    = 24
	cropBigSide   = 1000
	cropBoardWide = 480
	cropQueueMost = 1024
	MaxCropWait   = 60 * time.Second
)

// The end of the file name of a crop picture and of the copy of the DOM.
const (
	cropExt     = ".png"
	snapshotExt = ".snapshot.html"
)

// errNotLocal says that the version of the comment is not on this machine.
var errNotLocal = errors.New("the version is not on this machine")

// errTurned says that Go does not decode a picture upright: it is not a PNG, a JPEG or a GIF,
// or it is a JPEG with an EXIF orientation. The renderer makes that crop.
var errTurned = errors.New("the picture is not decoded upright")

// crops makes the crop of each comment: a small PNG of the place of the anchor, with the mark
// of the anchor on it. An add puts the comment in the queue. The worker renders one crop at a
// time and waits when an export holds the renderer, so a comment never fails because of a crop.
// The picture is <dir>/<artifact>/<comment>.png. The copy of the DOM is
// the JSON of the DOMSnapshot at <dir>/<artifact>/<comment>.snapshot.html until the render.
type crops struct {
	dir   string
	svc   *Service
	queue chan artifacts.Comment
	// old are the comments whose crop was queued when the daemon stopped. The list is from before the first add:
	// a later read can give a new comment whose copy of the DOM is not on the disk yet.
	old []artifacts.Comment
	mu  sync.Mutex
	// waiters are the open calls of wait, for each comment. waiting is the set of the comments in the queue, so
	// a comment waits there one time.
	waiters map[string][]chan struct{}
	waiting map[string]struct{}
}

func newCrops(dir string, svc *Service) *crops {
	old, _ := svc.comments.Queued(context.Background())
	return &crops{dir: dir, svc: svc, old: old, queue: make(chan artifacts.Comment, cropQueueMost), waiters: map[string][]chan struct{}{},
		waiting: map[string]struct{}{}}
}

// file gives the path of a file of the crop of the comment, with the end ext.
func (c *crops) file(artifact, comment, ext string) string {
	return filepath.Join(c.dir, artifact, comment+ext)
}

// enqueue puts a comment whose crop is queued in the queue. It never blocks: a full queue
// gives the comment no crop. It keeps the copy of the DOM with the comment until the render.
func (c *crops) enqueue(com artifacts.Comment, snap *artifacts.DOMSnapshot) {
	if com.Crop == nil || com.Crop.State != artifacts.CropQueued {
		return
	}
	if snap != nil {
		err := os.MkdirAll(filepath.Join(c.dir, com.ArtifactID), 0o700)
		if err == nil {
			var raw []byte
			if raw, err = json.Marshal(snap); err == nil {
				err = os.WriteFile(c.file(com.ArtifactID, com.ID, snapshotExt), raw, 0o600)
			}
		}
		if err != nil {
			// The crop then shows the saved file.
			log.Printf("artifact: the snapshot of comment %s is not kept: %v", com.ID, err)
		}
	}
	c.push(com)
}

// push puts the comment in the queue one time. A full queue gives the comment no crop.
func (c *crops) push(com artifacts.Comment) {
	c.mu.Lock()
	_, there := c.waiting[com.ID]
	c.waiting[com.ID] = struct{}{}
	c.mu.Unlock()
	if there {
		return
	}
	select {
	case c.queue <- com:
	default:
		c.forget(com.ID)
		c.settle(context.Background(), com.ID, noCrop("The queue of the crops is full."))
	}
}

// forget says that the comment left the queue.
func (c *crops) forget(id string) {
	c.mu.Lock()
	delete(c.waiting, id)
	c.mu.Unlock()
}

// Run is the worker of the crops. The daemon runs it in its tasks. It first puts each comment
// in the queue again whose crop was queued when the daemon stopped. One crop renders at a time.
// It ends with ctx.
func (c *crops) Run(ctx context.Context) error {
	for _, com := range c.old {
		c.push(com)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case com := <-c.queue:
			c.work(ctx, com)
		}
	}
}

// work makes the crop of one comment and keeps its state. An error of the crop does not go to
// the caller: the comment gets no crop, with the reason. The copy of the DOM goes after the
// render. When the daemon stops, the row stays queued and the next start renders it again. The
// comment stays in the set of the queue until the end: a second push of the same comment during
// the render changes nothing, because that render makes the crop.
func (c *crops) work(ctx context.Context, com artifacts.Comment) {
	defer c.forget(com.ID)
	crop, err := c.make(ctx, com)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		crop = noCrop(c.reason(err))
	}
	err = c.svc.comments.SetCrop(ctx, com.ID, crop)
	if ctx.Err() != nil {
		return
	}
	if app.NotFound.Of(err) {
		// The person deleted the pending comment during the render.
		c.drop(com.ArtifactID, com.ID)
		return
	}
	if err != nil {
		return
	}
	_ = os.Remove(c.file(com.ArtifactID, com.ID, snapshotExt))
	c.wake(com.ID)
}

// noCrop is the state of a comment that gets no crop, with the reason.
func noCrop(reason string) artifacts.CommentCrop {
	return artifacts.CommentCrop{State: artifacts.CropNone, Reason: reason}
}

// settle keeps the state of the crop of the comment id and wakes each call of wait.
func (c *crops) settle(ctx context.Context, id string, crop artifacts.CommentCrop) {
	_ = c.svc.comments.SetCrop(ctx, id, crop)
	c.wake(id)
}

// drop removes the picture and the copy of the DOM of the comment.
func (c *crops) drop(artifact, comment string) {
	for _, ext := range []string{cropExt, snapshotExt} {
		if err := os.Remove(c.file(artifact, comment, ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("artifact: a file of the crop of comment %s is not removed: %v", comment, err)
		}
	}
}

// reason names why a comment got no crop.
func (c *crops) reason(err error) string {
	switch {
	case errors.Is(err, errNotLocal):
		return "The version is not on this machine."
	case errors.Is(err, artifacts.ErrNoRenderer):
		return "No Chrome or Chromium on " + c.svc.machine + "."
	}
	return "The render failed: " + err.Error() + "."
}

// Wait gives the crop of the comment. It waits while the crop is in the queue, at most d.
// Errors: NotFound for an unknown comment; the error of the context.
func (c *crops) Wait(ctx context.Context, com artifacts.Comment, d time.Duration) (artifacts.CommentCrop, error) {
	ch := c.arrive(com.ID)
	defer c.leave(com.ID, ch)
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		got, err := c.svc.comments.Get(ctx, com.ID)
		if err != nil {
			return artifacts.CommentCrop{}, err
		}
		if got.Crop != nil && got.Crop.State != artifacts.CropQueued {
			return *got.Crop, nil
		}
		if got.Crop == nil {
			return artifacts.CommentCrop{}, nil
		}
		select {
		case <-ctx.Done():
			return *got.Crop, ctx.Err()
		case <-t.C:
			return *got.Crop, nil
		case <-ch:
		}
	}
}

// arrive marks a call of wait for the comment id open, and gives its channel.
func (c *crops) arrive(id string) chan struct{} {
	ch := make(chan struct{}, 1)
	c.mu.Lock()
	c.waiters[id] = append(c.waiters[id], ch)
	c.mu.Unlock()
	return ch
}

// leave ends a call of wait for the comment id.
func (c *crops) leave(id string, ch chan struct{}) {
	c.mu.Lock()
	if i := slices.Index(c.waiters[id], ch); i >= 0 {
		c.waiters[id] = slices.Delete(c.waiters[id], i, i+1)
	}
	if len(c.waiters[id]) == 0 {
		delete(c.waiters, id)
	}
	c.mu.Unlock()
}

// wake tells each open wait of the comment id that its crop changed.
func (c *crops) wake(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range c.waiters[id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// viewportWidth gives the width of a size, or 0 when it is absent.
func viewportWidth(s *artifacts.Size) int {
	if s == nil {
		return 0
	}
	return s.W
}

// shot is one render of a crop: the page that the renderer loads, the options of the shot, and
// the mark of the anchor.
type shot struct {
	url  string
	opts artifacts.ShotOptions
	mark mark
}

// errNoBox says that the anchor has no box on the page or the board.
var errNoBox = errors.New("the anchor has no box")

// make gives the crop of the comment. A pixel of a picture of the bundle is cut from the file
// with no renderer. The other crops load the board file, the entry of the page, or the copy of
// the DOM when the browser sent one. Errors: errNotLocal, artifacts.ErrNoRenderer, and the
// errors of the decode and of the render.
func (c *crops) make(ctx context.Context, com artifacts.Comment) (artifacts.CommentCrop, error) {
	a, id, n := com.Anchor, com.ArtifactID, com.Version
	if a.Kind() == artifacts.AnchorPoint && a.Point.Src == "" && a.Point.Path != "" {
		if fsys := c.svc.Bundle(id, n); fsys != nil {
			if raw, err := fs.ReadFile(fsys, a.Point.Path); err == nil {
				if img, err := cutPicture(raw, *a.Point); !errors.Is(err, errTurned) {
					if err != nil {
						return artifacts.CommentCrop{}, err
					}
					return c.save(com, img)
				}
			}
		}
	}
	v, err := c.svc.store.Version(ctx, id, n)
	if err != nil {
		return artifacts.CommentCrop{}, errNotLocal
	}
	s, err := c.shot(ctx, com, v.Entry)
	if errors.Is(err, errNoBox) {
		return noCrop("The anchor has no box."), nil
	}
	if err != nil {
		return artifacts.CommentCrop{}, err
	}
	return c.render(ctx, com, s)
}

// shot gives the render of a comment that the renderer makes: the clip of the place of the
// anchor, or the whole board. The page is the board file of the canvas, or the entry of the
// page. When the browser sent a copy of the DOM, the page is that copy, on the route of the
// snapshots, at the width of its frame. Errors: errNoBox, errNotLocal, and the errors of the
// host.
func (c *crops) shot(ctx context.Context, com artifacts.Comment, entry string) (shot, error) {
	a, id, n := com.Anchor, com.ArtifactID, com.Version
	kind, page := a.Kind(), cmp.Or(a.Board, entry)
	board, ok := c.svc.Board(id, n, a.Board)
	var limit *artifacts.Board
	if ok {
		limit = &board
	}
	s := shot{mark: mark{kind: kind}}
	if kind == artifacts.AnchorBoard {
		if !ok {
			return s, errNotLocal
		}
		s.opts = artifacts.ShotOptions{Width: int(board.W), Height: int(board.H), Scale: math.Min(1, cropBoardWide/board.W)}
	} else {
		clip, m, err := clipOf(a, limit)
		if err != nil {
			return s, err
		}
		s.opts = artifacts.ShotOptions{Clip: &clip, Scale: 2, Width: cmp.Or(viewportWidth(a.Viewport), 0)}
		if clip.W > cropBigSide || clip.H > cropBigSide {
			s.opts.Scale = 1
		}
		if s.opts.Width == 0 && ok {
			s.opts.Width, s.opts.Height = int(board.W), int(board.H)
		}
		s.mark = m
		s.mark.clip, s.mark.scale = clip, s.opts.Scale
	}
	pageURL, err := c.svc.PageURL(ctx, id, n)
	if err != nil {
		return s, errNotLocal
	}
	s.url = pageURL(page, nil)
	snap, has := c.snapshotOf(com)
	if has {
		// The copy loads the files of its page from the folder of that page, and lays out at the width of its frame.
		base := strings.TrimSuffix(pageURL(strings.TrimSuffix(path.Dir(page), "."), nil), "/") + "/"
		s.url = c.svc.loopback + "/artifact-snapshots/" + c.svc.snapshots.mint(snap.path, base)
		if kind != artifacts.AnchorBoard && snap.Viewport.W > 0 {
			s.opts.Width = snap.Viewport.W
		}
	}
	return s, nil
}

// snapshotOf gives the copy of the DOM of the comment: its file and its data. has is false when the browser sent
// none.
func (c *crops) snapshotOf(com artifacts.Comment) (snapshotEntry, bool) {
	path := c.file(com.ArtifactID, com.ID, snapshotExt)
	raw, err := os.ReadFile(path)
	var snap artifacts.DOMSnapshot
	if err != nil || json.Unmarshal(raw, &snap) != nil {
		return snapshotEntry{}, false
	}
	return snapshotEntry{path: path, HTML: snap.HTML, Viewport: snap.Viewport}, true
}

// clipOf gives the clip and the mark of the crop of an anchor that is not a whole board. An
// element or a region takes the margin; a pixel takes a square around it. The clip starts at 0,
// 0 and stays in the board. board is the board of the anchor, or nil for a page. Errors: errNoBox
// when the anchor has no box.
func clipOf(a artifacts.Anchor, board *artifacts.Board) (artifacts.Box, mark, error) {
	kind, m := a.Kind(), mark{kind: a.Kind()}
	var box *artifacts.Box
	if kind == artifacts.AnchorRegion {
		box = a.Region
	} else if a.Element != nil {
		box = a.Element.Box
	}
	if box == nil {
		return artifacts.Box{}, m, errNoBox
	}
	clip := artifacts.Box{X: box.X - cropMargin, Y: box.Y - cropMargin, W: box.W + 2*cropMargin, H: box.H + 2*cropMargin}
	if kind == artifacts.AnchorPoint {
		m.at = artifacts.Point{X: box.X + a.Point.FX*box.W, Y: box.Y + a.Point.FY*box.H}
		clip = artifacts.Box{X: m.at.X - cropShootSide/2, Y: m.at.Y - cropShootSide/2, W: cropShootSide, H: cropShootSide}
	} else {
		m.box = *box
	}
	if clip.X < 0 {
		clip.W, clip.X = clip.W+clip.X, 0
	}
	if clip.Y < 0 {
		clip.H, clip.Y = clip.H+clip.Y, 0
	}
	if board != nil {
		clip.W, clip.H = max(1, min(clip.W, board.W-clip.X)), max(1, min(clip.H, board.H-clip.Y))
	}
	return clip, m, nil
}

// render shoots the page, puts the mark on the shot, and keeps the picture. The renderer is
// taken for the time of the shot only. Errors: artifacts.ErrNoRenderer; the errors of the
// render, of the decode and of the file.
func (c *crops) render(ctx context.Context, com artifacts.Comment, s shot) (artifacts.CommentCrop, error) {
	r, err := c.svc.Renderer()
	if err != nil {
		return artifacts.CommentCrop{}, err
	}
	if err := c.svc.Take(ctx); err != nil {
		return artifacts.CommentCrop{}, err
	}
	raw, err := r.PNG(ctx, s.url, s.opts)
	c.svc.Release()
	if err != nil {
		return artifacts.CommentCrop{}, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return artifacts.CommentCrop{}, err
	}
	out := image.NewNRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	s.mark.draw(out)
	return c.save(com, out)
}

// save keeps the picture as the crop of the comment, and gives its state.
func (c *crops) save(com artifacts.Comment, img image.Image) (artifacts.CommentCrop, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return artifacts.CommentCrop{}, err
	}
	if err := os.MkdirAll(filepath.Join(c.dir, com.ArtifactID), 0o700); err != nil {
		return artifacts.CommentCrop{}, err
	}
	if err := os.WriteFile(c.file(com.ArtifactID, com.ID, cropExt), buf.Bytes(), 0o600); err != nil {
		return artifacts.CommentCrop{}, err
	}
	return artifacts.CommentCrop{State: artifacts.CropReady, W: img.Bounds().Dx(), H: img.Bounds().Dy()}, nil
}

// cutPicture cuts the square around the pixel of a PNG, a JPEG or a GIF, and puts the cross on
// it. The pixel is the fraction of the point on the decoded bounds, so the density of a srcset
// changes nothing. The square moves inside the picture at an edge. A small picture is whole.
// Errors: errTurned; the errors of the decode.
func cutPicture(raw []byte, pt artifacts.ImagePoint) (image.Image, error) {
	// A bad file of a known format gets its format too: Decode then gives the error.
	_, format, _ := image.DecodeConfig(bytes.NewReader(raw))
	// The magics that image has for GIF and JPEG also match bytes that are not such a file.
	switch {
	case format == "png":
	case format == "gif" && (bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a"))):
	case format == "jpeg" && bytes.HasPrefix(raw, []byte("\xff\xd8\xff")) && exifOrientation(raw) == 1:
	default:
		return nil, errTurned
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	x := max(0, min(int(math.Round(pt.FX*float64(b.Dx()))), b.Dx()-1))
	y := max(0, min(int(math.Round(pt.FY*float64(b.Dy()))), b.Dy()-1))
	w, h := min(cropPointSide, b.Dx()), min(cropPointSide, b.Dy())
	x0, y0 := max(0, min(x-w/2, b.Dx()-w)), max(0, min(y-h/2, b.Dy()-h))
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), img, image.Pt(b.Min.X+x0, b.Min.Y+y0), draw.Src)
	mark{kind: artifacts.AnchorPoint, at: artifacts.Point{X: float64(x), Y: float64(y)},
		clip: artifacts.Box{X: float64(x0), Y: float64(y0), W: float64(w), H: float64(h)}, scale: 1}.draw(out)
	return out, nil
}

// exifOrientation gives the EXIF orientation of a JPEG, 1 to 8. A JPEG with no orientation gives 1.
func exifOrientation(jpeg []byte) int {
	for i := 2; i+4 <= len(jpeg) && jpeg[i] == 0xff; {
		switch m := jpeg[i+1]; m {
		case 0xff:
			i++
			continue
		case 0xda: // the image data starts
			return 1
		}
		n := int(binary.BigEndian.Uint16(jpeg[i+2:]))
		if n < 2 || i+2+n > len(jpeg) {
			return 1
		}
		if jpeg[i+1] == 0xe1 && bytes.HasPrefix(jpeg[i+4:], []byte("Exif\x00\x00")) {
			return tiffOrientation(jpeg[i+10 : i+2+n])
		}
		i += 2 + n
	}
	return 1
}

// tiffOrientation reads the orientation tag (0x0112) of the first IFD of a TIFF header.
func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var ord binary.ByteOrder = binary.BigEndian
	if string(t[:2]) == "II" {
		ord = binary.LittleEndian
	}
	off := int(ord.Uint32(t[4:]))
	if off+2 > len(t) {
		return 1
	}
	for i, n := 0, int(ord.Uint16(t[off:])); i < n; i++ {
		e := off + 2 + 12*i
		if e+12 > len(t) {
			return 1
		}
		if ord.Uint16(t[e:]) == 0x112 {
			return int(ord.Uint16(t[e+8:]))
		}
	}
	return 1
}

// The colors of the mark: the orange of Okabe-Ito, the same at 12% for the fill of a region,
// and a white edge. The mark shows on dark and on light, and its shape tells the kind.
func markColor() color.NRGBA { return color.NRGBA{R: 0xe6, G: 0x9f, B: 0x00, A: 0xff} }

func markFill() color.NRGBA { return color.NRGBA{R: 0xe6, G: 0x9f, B: 0x00, A: 0x1f} }

func markEdge() color.NRGBA { return color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff} }

// markArm is the half length of the cross of a pixel, in pixels of the crop.
const markArm = 12

// mark is what a crop draws at the place of its anchor, in the pixels of the page: the outline
// of the box of an element or a text, the box with a fill for a region, or a cross at the pixel
// of a point. clip and scale say the part of the page that the crop shows.
type mark struct {
	kind  artifacts.AnchorKind
	box   artifacts.Box
	at    artifacts.Point
	clip  artifacts.Box
	scale float64
}

// draw puts the mark on the crop.
func (m mark) draw(dst draw.Image) {
	if m.kind == artifacts.AnchorBoard {
		return
	}
	px := func(v float64) int { return int(math.Round((v - m.clip.X) * m.scale)) }
	py := func(v float64) int { return int(math.Round((v - m.clip.Y) * m.scale)) }
	orange, white := image.NewUniform(markColor()), image.NewUniform(markEdge())
	if m.kind == artifacts.AnchorPoint {
		x, y, r := px(m.at.X), py(m.at.Y), int(markArm*m.scale)
		draw.Draw(dst, image.Rect(x-r, y-1, x+r+1, y+2), white, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(x-1, y-r, x+2, y+r+1), white, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(x-r, y, x+r+1, y+1), orange, image.Point{}, draw.Src)
		draw.Draw(dst, image.Rect(x, y-r, x+1, y+r+1), orange, image.Point{}, draw.Src)
		return
	}
	box := image.Rect(px(m.box.X), py(m.box.Y), px(m.box.X+m.box.W), py(m.box.Y+m.box.H))
	if m.kind == artifacts.AnchorRegion {
		draw.Draw(dst, box, image.NewUniform(markFill()), image.Point{}, draw.Over)
	}
	// The outline is the box filled, with its inside put back.
	inside := image.NewNRGBA(image.Rect(0, 0, box.Dx()-2, box.Dy()-2))
	draw.Draw(inside, inside.Bounds(), dst, box.Min.Add(image.Pt(1, 1)), draw.Src)
	draw.Draw(dst, box.Inset(-1), white, image.Point{}, draw.Src)
	draw.Draw(dst, box, orange, image.Point{}, draw.Src)
	draw.Draw(dst, box.Inset(1), inside, image.Point{}, draw.Src)
}

// CropPNG reads the picture of a crop that is ready. Errors: Refuse NotFound when the comment
// has no crop, with the reason, or when its picture is not on this machine; Refuse Unavailable
// when the crop is still in the queue.
func (s *Service) CropPNG(com artifacts.Comment) ([]byte, error) {
	crop := noCrop("The daemon made no crop for it.")
	if com.ParentID != "" {
		crop = noCrop("A reply has no crop.")
	}
	if com.Crop != nil {
		crop = *com.Crop
	}
	switch crop.State {
	case artifacts.CropQueued:
		return nil, app.Refuse(app.Unavailable, "The crop of %s is still in the queue.", com.ID)
	case artifacts.CropReady:
	default:
		return nil, app.Refuse(app.NotFound, "%s has no crop: %s", com.ID, crop.Reason)
	}
	raw, err := os.ReadFile(s.crops.file(com.ArtifactID, com.ID, cropExt))
	if err != nil {
		return nil, app.Refuse(app.NotFound, "The crop of %s is not on this machine.", com.ID)
	}
	return raw, nil
}
