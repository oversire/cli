package artifact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
)

// The anchors of the crop tests: a button at (100, 200), a picture at (10, 20) of 600 by 400, a box on a board,
// and a canvas position.
var (
	buttonBox = artifacts.Box{X: 100, Y: 200, W: 50, H: 20}
	picture   = artifacts.ElementAnchor{Tag: "img", Box: &artifacts.Box{X: 10, Y: 20, W: 600, H: 400}}
	region    = artifacts.Box{X: 18, Y: 332, W: 524, H: 54}
)

// elementOf gives an element anchor with a box.
func elementOf(b artifacts.Box) artifacts.Anchor {
	return artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Box: &b}}
}

// pixelOf gives the anchor of a pixel of a picture at the path. The file is w by h, and the browser shows it at its
// natural size.
func pixelOf(path string, x, y, w, h int) artifacts.Anchor {
	return artifacts.Anchor{Element: &picture, Point: &artifacts.ImagePoint{Path: path, Natural: artifacts.Size{W: w, H: h},
		X: x, Y: y, FX: float64(x) / float64(w), FY: float64(y) / float64(h)}}
}

// runCrops runs the worker of the crops of e until the test ends.
func (e *env) runCrops(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = e.svc.Crops().Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// crop waits until the crop of the comment is not in the queue, and gives it.
func crop(t *testing.T, e *env, id string) artifacts.CommentCrop {
	t.Helper()
	got := artifacts.CommentCrop{State: artifacts.CropQueued}
	await(t, func() bool {
		if com, err := e.comments.Get(context.Background(), id); err == nil && com.Crop != nil {
			got = *com.Crop
		}
		return got.State != artifacts.CropQueued
	})
	return got
}

// awaitNoSnapshot waits until the copy of the DOM of the comment is gone. It goes just after the crop is ready.
func awaitNoSnapshot(t *testing.T, e *env, com artifacts.Comment) {
	t.Helper()
	await(t, func() bool {
		_, err := os.Stat(e.svc.Crops().File(com.ArtifactID, com.ID, artifact.SnapshotExt))
		return os.IsNotExist(err)
	})
}

// addComment adds a comment with the anchor a on v1 of the artifact name, from the owner page.
func addComment(t *testing.T, e *env, name string, in artifacts.CommentNewArgs) artifacts.Comment {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := e.svc.Book().ByName(name)
	w := post(t, e, "/artifacts/"+rec.LinkToken+"/comments", string(raw))
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return commentOf(t, w)
}

// cropPNG reads the picture of the crop of the comment.
func cropPNG(t *testing.T, e *env, com artifacts.Comment) image.Image {
	t.Helper()
	raw, err := os.ReadFile(e.svc.Crops().File(com.ArtifactID, com.ID, artifact.CropExt))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// px gives the color of a pixel of an image.
func px(img image.Image, x, y int) color.NRGBA {
	r, g, b, a := img.At(x, y).RGBA()
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: uint8(a >> 8)}
}

// pic makes a PNG of w by h. Each dot paints a pixel.
func pic(t *testing.T, w, h int, dots map[image.Point]color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(artifact.MarkEdge()), image.Point{}, draw.Src)
	for p, c := range dots {
		img.Set(p.X, p.Y, c)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// turnedJPEG makes a JPEG of w by h with the EXIF orientation.
func turnedJPEG(t *testing.T, w, h, orientation int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(artifact.MarkEdge()), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	// The APP1 segment holds a TIFF header and one entry: the orientation.
	exif := []byte{'I', 'I', 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, byte(orientation), 0, 0, 0, 0, 0, 0, 0}
	seg := append([]byte{0xff, 0xe1, 0, byte(len(exif) + 6), 'E', 'x', 'i', 'f', 0, 0}, exif...)
	return append(append(append([]byte{}, buf.Bytes()[:2]...), seg...), buf.Bytes()[2:]...)
}

// TestCropQueuedAtAdd: an add on an element queues the crop from the start. The worker makes it ready: the picture
// is the clip of the box with its margin, at scale 2, with the outline of the box. The file is for the daemon only.
func TestCropQueuedAtAdd(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	putPage(t, e, "ui-preview")
	e.runCrops(t)
	com := addComment(t, e, "ui-preview", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	if com.Crop == nil || com.Crop.State != artifacts.CropQueued {
		t.Fatalf("the add did not queue the crop: %+v", com.Crop)
	}
	if got := crop(t, e, com.ID); got.State != artifacts.CropReady || got.W != 196 || got.H != 136 {
		t.Fatalf("crop %+v, want ready 196 by 136", got)
	}
	img := cropPNG(t, e, com)
	if img.Bounds() != image.Rect(0, 0, 196, 136) || px(img, 48, 48) != artifact.MarkColor() || px(img, 147, 87) != artifact.MarkColor() ||
		px(img, 47, 47) != artifact.MarkEdge() || px(img, 96, 60) != (color.NRGBA{}) {
		t.Fatalf("picture %v: the outline is not at the box", img.Bounds())
	}
	if info, err := os.Stat(e.svc.Crops().File(com.ArtifactID, com.ID, artifact.CropExt)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", info, err)
	}
	shot := r.shot(0)
	if *shot.Clip != (artifacts.Box{X: 76, Y: 176, W: 98, H: 68}) || shot.Scale != 2 || shot.Width != 0 ||
		len(r.loaded()) != 1 || !strings.HasSuffix(r.loaded()[0], "/index.html") {
		t.Fatalf("shot %+v urls %q", shot, r.loaded())
	}
}

// TestCropPoint: a pixel of a picture of the bundle is cut from the file with no renderer. The cross sits on the
// pixel. The square moves inside the picture at an edge, and a small picture is whole. A JPEG with an EXIF
// orientation, an SVG, a WebP and a picture that is not in the bundle go to the renderer, with a square of 128 CSS
// px around the pixel.
func TestCropPoint(t *testing.T) {
	red := color.NRGBA{R: 0xff, A: 0xff}
	whole := artifacts.Size{W: 1200, H: 800}
	square := &artifacts.Box{X: 152, Y: 4, W: 128, H: 128}
	for _, tc := range []struct {
		name    string
		path    string
		file    []byte
		src     string      // the picture is not in the bundle
		point   image.Point // the pixel, in the natural size
		natural artifacts.Size
		size    image.Point // the size of the crop
		at      image.Point // the cross
		dot     image.Point // a red pixel of the file, next to the cross
		clip    *artifacts.Box
	}{
		{"a PNG of 1200 by 800", "hero.png", pic(t, 1200, 800, map[image.Point]color.Color{{414, 98}: red}), "", image.Pt(412, 96), whole,
			image.Pt(256, 256), image.Pt(128, 96), image.Pt(130, 98), nil},
		{"a 2x density: the fraction gives the pixel of the file", "hero.png", pic(t, 2400, 1600, map[image.Point]color.Color{{826, 194}: red}), "",
			image.Pt(412, 96), whole, image.Pt(256, 256), image.Pt(128, 128), image.Pt(130, 130), nil},
		{"a pixel near the edge", "hero.png", pic(t, 1200, 800, map[image.Point]color.Color{{8, 8}: red}), "", image.Pt(5, 5), whole,
			image.Pt(256, 256), image.Pt(5, 5), image.Pt(8, 8), nil},
		{"a small picture", "hero.png", pic(t, 100, 80, map[image.Point]color.Color{{53, 43}: red}), "", image.Pt(50, 40),
			artifacts.Size{W: 100, H: 80}, image.Pt(100, 80), image.Pt(50, 40), image.Pt(53, 43), nil},
		{"a JPEG with an EXIF orientation", "hero.jpg", turnedJPEG(t, 1200, 800, 6), "", image.Pt(412, 96), whole,
			image.Pt(256, 256), image.Pt(128, 128), image.Point{}, square},
		{"an SVG", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`), "", image.Pt(412, 96), whole,
			image.Pt(256, 256), image.Pt(128, 128), image.Point{}, square},
		{"a WebP", "hero.webp", []byte("RIFF\x08\x00\x00\x00WEBPVP8 "), "", image.Pt(412, 96), whole,
			image.Pt(256, 256), image.Pt(128, 128), image.Point{}, square},
		{"a picture that is not in the bundle", "", nil, "https://example.test/hero.png", image.Pt(412, 96), whole,
			image.Pt(256, 256), image.Pt(128, 128), image.Point{}, square},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			r := e.renderer()
			files := map[string]string{"index.html": plainHTML}
			if tc.path != "" {
				files[tc.path] = string(tc.file)
			}
			e.put(artifact.ArtifactPut{Dir: bundle(t, files), Name: "pic"})
			e.runCrops(t)
			a := pixelOf(tc.path, tc.point.X, tc.point.Y, tc.natural.W, tc.natural.H)
			a.Point.Src = tc.src
			com := addComment(t, e, "pic", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: a})
			if got := crop(t, e, com.ID); got.State != artifacts.CropReady || got.W != tc.size.X || got.H != tc.size.Y {
				t.Fatalf("crop %+v, want ready %v", got, tc.size)
			}
			img := cropPNG(t, e, com)
			if px(img, tc.at.X, tc.at.Y) != artifact.MarkColor() || (tc.dot != image.Point{} && px(img, tc.dot.X, tc.dot.Y) != red) {
				t.Fatalf("the cross is not at %v with the pixel at %v", tc.at, tc.dot)
			}
			if urls := r.loaded(); (tc.clip == nil) != (len(urls) == 0) {
				t.Fatalf("urls %q", urls)
			}
			if tc.clip != nil {
				shot, urls := r.shot(0), r.loaded()
				if len(urls) != 1 || shot.Clip == nil || *shot.Clip != *tc.clip || shot.Scale != 2 {
					t.Fatalf("shot %+v urls %q", shot, urls)
				}
			}
		})
	}
}

// TestCropClip: an element and a region take the margin of 24 px. The clip starts at 0, 0 and stays in the board.
// A board is whole, at the scale that makes it 480 px wide at most. The scale is 1 when a side is over 1000 px.
func TestCropClip(t *testing.T) {
	wide := map[string]string{"trebi.json": `{"type":"canvas"}`,
		"canvas.json": `{"v":3,"title":"Flow","boards":{"b.html":{"x":0,"y":0,"w":1440,"h":900}},"order":["b.html"],"notes":{}}`, "b.html": plainHTML}
	onBoard := func(a artifacts.Anchor) artifacts.Anchor {
		a.Board = "b.html"
		return a
	}
	for _, tc := range []struct {
		name   string
		files  map[string]string
		anchor artifacts.Anchor
		clip   *artifacts.Box
		scale  float64
		size   image.Point
		url    string
	}{
		{"an element at the top left of a board", canvasFiles, onBoard(elementOf(artifacts.Box{X: 2, Y: 3, W: 50, H: 20})),
			&artifacts.Box{W: 76, H: 47}, 2, image.Pt(152, 94), "/b.html"},
		{"a region", pageFiles, artifacts.Anchor{Region: &region}, &artifacts.Box{Y: 308, W: 566, H: 102}, 2, image.Pt(1132, 204), "/index.html"},
		{"a region at the right edge of a board", canvasFiles, onBoard(artifacts.Anchor{Region: &artifacts.Box{X: 380, Y: 10, W: 50, H: 20}}),
			&artifacts.Box{X: 356, W: 44, H: 54}, 2, image.Pt(88, 108), "/b.html"},
		{"a board 1440 px wide", wide, artifacts.Anchor{Board: "b.html"}, nil, 480.0 / 1440, image.Pt(480, 300), "/b.html"},
		{"a wide element at the origin", pageFiles, elementOf(artifacts.Box{W: 1200, H: 100}), &artifacts.Box{W: 1224, H: 124}, 1, image.Pt(1224, 124), "/index.html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			r := e.renderer()
			e.put(artifact.ArtifactPut{Dir: bundle(t, tc.files), Name: "a"})
			e.runCrops(t)
			com := addComment(t, e, "a", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: tc.anchor})
			if got := crop(t, e, com.ID); got.State != artifacts.CropReady || got.W != tc.size.X || got.H != tc.size.Y {
				t.Fatalf("crop %+v, want ready %v", got, tc.size)
			}
			shot, urls := r.shot(0), r.loaded()
			if len(urls) != 1 || !strings.HasSuffix(urls[0], tc.url) || (shot.Clip == nil) != (tc.clip == nil) ||
				(tc.clip != nil && *shot.Clip != *tc.clip) || shot.Scale != tc.scale {
				t.Fatalf("shot %+v urls %q", shot, urls)
			}
		})
	}
	// A region fills its box.
	e := newEnv(t, 0)
	e.renderer()
	e.put(artifact.ArtifactPut{Dir: bundle(t, pageFiles), Name: "a"})
	com := addComment(t, e, "a", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: artifacts.Anchor{Region: &region}})
	e.runCrops(t)
	crop(t, e, com.ID)
	if img := cropPNG(t, e, com); px(img, 48, 48) != artifact.MarkColor() || px(img, 100, 60) == (color.NRGBA{}) || px(img, 20, 20) != (color.NRGBA{}) {
		t.Fatalf("the outline is not at the box with its fill inside")
	}
}

// TestCropNone: a canvas position and a doc comment get no crop at the add. An anchor with no box gets none when
// the worker comes to it. With no Chrome or Chromium, the reason names the machine, and the add still works. None
// of them renders.
func TestCropNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		anchor artifacts.Anchor
		chrome bool
		atAdd  bool
		reason string
	}{
		{"a canvas position", pageFiles, artifacts.Anchor{Canvas: &artifacts.Point{X: 1840, Y: 220}, Near: "welcome"}, true, true, "A canvas position has no crop."},
		{"a doc comment", docFiles, artifacts.Anchor{Block: "intro"}, true, true, "A doc comment has no crop yet."},
		{"an element with no box", pageFiles, cta, true, false, "The anchor has no box."},
		{"a text with no box", pageFiles, artifacts.Anchor{Quote: "x"}, true, false, "The anchor has no box."},
		{"no Chrome", pageFiles, elementOf(buttonBox), false, false, "No Chrome or Chromium on mbp."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			var r *fakeRenderer
			if tc.chrome {
				r = e.renderer()
			}
			e.put(artifact.ArtifactPut{Dir: bundle(t, tc.files), Name: "a"})
			com := addComment(t, e, "a", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: tc.anchor})
			if tc.atAdd && (com.Crop == nil || com.Crop.State != artifacts.CropNone || com.Crop.Reason != tc.reason) {
				t.Fatalf("the add gave %+v", com.Crop)
			}
			e.runCrops(t)
			if got := crop(t, e, com.ID); got.State != artifacts.CropNone || got.Reason != tc.reason {
				t.Fatalf("crop %+v", got)
			}
			if r != nil && len(r.loaded()) > 0 {
				t.Fatalf("the crop rendered %q", r.loaded())
			}
		})
	}
}

// TestCropWaitsForExport: an export holds the renderer for two RenderWait. The crop waits, then is ready. The
// export is not refused.
func TestCropWaitsForExport(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	started, block := make(chan struct{}), make(chan struct{})
	r.started, r.block = started, block
	e.svc.SetRenderWait(20 * time.Millisecond)
	putPage(t, e, "one")
	ctx := context.Background()
	exported := make(chan error, 1)
	go func() {
		_, err := e.svc.Export(ctx, "one", artifact.ArtifactExport{Format: artifact.ArtifactExportPDF}, human)
		exported <- err
	}()
	<-started
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	e.runCrops(t)
	time.Sleep(3 * e.svc.RenderWait())
	if got, _ := e.comments.Get(ctx, com.ID); got.Crop == nil || got.Crop.State != artifacts.CropQueued {
		t.Fatalf("the crop did not wait for the export: %+v", got.Crop)
	}
	close(block)
	r.unblock()
	if err := <-exported; err != nil {
		t.Fatalf("the export was refused: %v", err)
	}
	if got := crop(t, e, com.ID); got.State != artifacts.CropReady {
		t.Fatalf("crop %+v", got)
	}
}

// TestCropRendererRace: an export and a crop look for the browser at the same time (run with -race). The browser
// is not on this machine, so each render fails and no Chrome starts.
func TestCropRendererRace(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetFindBrowser(func() (string, error) { return "/no/chrome/here", nil })
	putPage(t, e, "one")
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	e.runCrops(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.svc.Export(context.Background(), "one", artifact.ArtifactExport{Format: artifact.ArtifactExportPDF}, human)
		}()
	}
	wg.Wait()
	if got := crop(t, e, com.ID); got.State != artifacts.CropNone || !strings.HasPrefix(got.Reason, "The render failed: ") {
		t.Fatalf("crop %+v", got)
	}
}

// TestCropResumeAfterRestart: a crop that was queued when the daemon stopped is made when the worker starts.
func TestCropResumeAfterRestart(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	putPage(t, e, "one")
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	if len(r.loaded()) > 0 {
		t.Fatal("a crop rendered with no worker")
	}
	e.svc.RestartCrops()
	e.runCrops(t)
	if got := crop(t, e, com.ID); got.State != artifacts.CropReady || len(r.loaded()) != 1 {
		t.Fatalf("crop %+v urls %q", got, r.loaded())
	}
}

// TestCropDroppedWithComment: the copy of the DOM goes after the render. The delete of a pending comment removes
// its copy and its picture.
func TestCropDroppedWithComment(t *testing.T) {
	e := newEnv(t, 0)
	e.renderer()
	rec := putPage(t, e, "one")
	in := artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox), Snapshot: &artifacts.DOMSnapshot{HTML: plainHTML}}
	one := addComment(t, e, "one", in)
	if _, err := os.Stat(e.svc.Crops().File(rec.ID, one.ID, artifact.SnapshotExt)); err != nil {
		t.Fatalf("the copy of the DOM is not kept: %v", err)
	}
	two := addComment(t, e, "one", in)
	e.runCrops(t)
	crop(t, e, two.ID)
	cropPNG(t, e, two)
	awaitNoSnapshot(t, e, two)
	for _, id := range []string{one.ID, two.ID} {
		if w := post(t, e, "/artifacts/"+rec.LinkToken+"/comments/"+id+"/delete", ""); w.Code != http.StatusNoContent {
			t.Fatalf("the delete of %s: %d %s", id, w.Code, w.Body)
		}
	}
	for _, com := range []artifacts.Comment{one, two} {
		for _, ext := range []string{artifact.CropExt, artifact.SnapshotExt} {
			if _, err := os.Stat(e.svc.Crops().File(rec.ID, com.ID, ext)); !os.IsNotExist(err) {
				t.Errorf("%s%s stays: %v", com.ID, ext, err)
			}
		}
	}
}

// TestMarkDraw: an element draws its outline, a region its fill and its outline, and a pixel its cross. A pixel
// outside the mark does not change. A board draws nothing.
func TestMarkDraw(t *testing.T) {
	fresh := func() *image.NRGBA {
		img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
		draw.Draw(img, img.Bounds(), image.NewUniform(artifact.MarkEdge()), image.Point{}, draw.Src)
		return img
	}
	clip := artifacts.Box{W: 40, H: 40}
	box := artifacts.Box{X: 10, Y: 10, W: 20, H: 20}
	img := fresh()
	artifact.DrawMark(img, clip, artifacts.AnchorElement, box, artifacts.Point{})
	if px(img, 10, 10) != artifact.MarkColor() || px(img, 29, 29) != artifact.MarkColor() || px(img, 9, 9) != artifact.MarkEdge() || px(img, 20, 20) != artifact.MarkEdge() || px(img, 35, 35) != artifact.MarkEdge() {
		t.Fatal("the outline of an element")
	}
	img = fresh()
	artifact.DrawMark(img, clip, artifacts.AnchorRegion, box, artifacts.Point{})
	if inside := px(img, 20, 20); inside.B == 0xff || inside.R < 0xf0 || inside == artifact.MarkColor() {
		t.Fatalf("the fill of a region: %+v", inside)
	}
	img = fresh()
	artifact.DrawMark(img, clip, artifacts.AnchorPoint, artifacts.Box{}, artifacts.Point{X: 20, Y: 20})
	if px(img, 20, 20) != artifact.MarkColor() || px(img, 31, 20) != artifact.MarkColor() || px(img, 20, 31) != artifact.MarkColor() || px(img, 21, 21) != artifact.MarkEdge() || px(img, 23, 23) != artifact.MarkEdge() {
		t.Fatal("the cross of a pixel")
	}
	artifact.DrawMark(img, clip, artifacts.AnchorBoard, artifacts.Box{}, artifacts.Point{})
	if px(img, 20, 20) != artifact.MarkColor() {
		t.Fatal("a board changed the picture")
	}
}

// TestCropRoute: GET /v1/artifact-comments/{comment}/crop gives the PNG of a crop that is ready. While the crop is
// in the queue, the route answers 503, also after wait. A wait sees the crop that the worker makes. A comment with
// no crop gives 404 with the reason, and a bad wait is 400.
func TestCropRoute(t *testing.T) {
	e := newEnv(t, 0)
	e.renderer()
	putPage(t, e, "one")
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	base := "/v1/artifact-comments/" + com.ID + "/crop"
	for _, q := range []string{"", "?wait=20ms"} {
		if w := api(t, e, http.MethodGet, base+q, "", ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), com.ID+" is still in the queue") {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	for _, q := range []string{"?wait=61s", "?wait=0", "?wait=soon"} {
		if w := api(t, e, http.MethodGet, base+q, "", ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	e.runCrops(t)
	w := api(t, e, http.MethodGet, base+"?wait=5s", "", "")
	img, err := png.Decode(w.Body)
	if err != nil || w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cache-Control") != "no-store" ||
		img.Bounds() != image.Rect(0, 0, 196, 136) {
		t.Fatalf("%d %v %v %v", w.Code, err, w.Header(), img.Bounds())
	}
	canvas := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: artifacts.Anchor{Canvas: &artifacts.Point{X: 1, Y: 2}}})
	if w := api(t, e, http.MethodGet, "/v1/artifact-comments/"+canvas.ID+"/crop", "", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), canvas.ID+" has no crop: A canvas position has no crop.") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := api(t, e, http.MethodGet, "/v1/artifact-comments/c9/crop", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown comment: %d %s", w.Code, w.Body)
	}
}

// TestWebCropRoute: the owner link gives the PNG of a crop that is ready. A comment of another artifact, an unknown
// token and a comment with no crop give 404.
func TestWebCropRoute(t *testing.T) {
	e := newEnv(t, 0)
	e.renderer()
	one, two := putPage(t, e, "one"), putPage(t, e, "two")
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Move this.", Anchor: elementOf(buttonBox)})
	e.runCrops(t)
	crop(t, e, com.ID)
	w := get(t, e, "/artifacts/"+one.LinkToken+"/comments/"+com.ID+"/crop.png")
	if _, err := png.Decode(w.Body); err != nil || w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v %v", w.Code, err, w.Header())
	}
	none := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: artifacts.Anchor{Canvas: &artifacts.Point{X: 1, Y: 2}}})
	for _, path := range []string{"/artifacts/" + two.LinkToken + "/comments/" + com.ID + "/crop.png", "/artifacts/nope/comments/" + com.ID + "/crop.png",
		"/artifacts/" + one.LinkToken + "/comments/" + none.ID + "/crop.png"} {
		if w := get(t, e, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
