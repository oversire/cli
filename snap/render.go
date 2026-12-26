package snap

// The pictures of a send, with the standard library: the marked one, the clean one and a zoom of each small mark.

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strconv"

	"github.com/oversire/cli/wire"
)

const (
	zoomBelow  = 0.05 // a mark below this part of the picture gets a zoom
	zoomMargin = 30
)

// A color cannot be a constant.
func vermillion() color.NRGBA { return color.NRGBA{0xD5, 0x5E, 0x00, 0xFF} }

func white() color.NRGBA { return color.NRGBA{0xFF, 0xFF, 0xFF, 0xFF} }

// picture is one file of a send.
type picture struct {
	name string
	data []byte
}

// zooms gives the indexes of the marks of s that get a zoom.
func zooms(s wire.SnapShot) (out []int) {
	whole := area(s)
	for i, m := range s.Marks {
		if float64(m.Rect.W*m.Rect.H) < zoomBelow*float64(whole.W*whole.H) {
			out = append(out, i)
		}
	}
	return out
}

// pictures gives the files of the screenshot number n: the marked one first.
func pictures(n int, img image.Image, s wire.SnapShot) ([]picture, error) {
	var out []picture
	add := func(name string, of image.Image) error {
		data, err := encode(of)
		out = append(out, picture{name, data})
		return err
	}
	if err := add(fmt.Sprintf("snap-%d.png", n), marked(img, s)); err != nil {
		return nil, err
	}
	if err := add(fmt.Sprintf("snap-%d-clean.png", n), cut(img, area(s))); err != nil {
		return nil, err
	}
	for _, i := range zooms(s) {
		m := s.Marks[i].Rect
		around, _ := within(wire.SnapRect{X: m.X - zoomMargin, Y: m.Y - zoomMargin, W: m.W + 2*zoomMargin, H: m.H + 2*zoomMargin}, area(s))
		z := double(cut(img, around))
		frame(z, image.Rect((m.X-around.X)*2, (m.Y-around.Y)*2, (m.X-around.X+m.W)*2, (m.Y-around.Y+m.H)*2), 1, vermillion())
		if err := add(fmt.Sprintf("snap-%d-mark-%d.png", n, i+1), z); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func encode(img image.Image) ([]byte, error) {
	var out bytes.Buffer
	err := png.Encode(&out, img)
	return out.Bytes(), err
}

// cut copies the area r of img to a picture that starts at 0,0.
func cut(img image.Image, r wire.SnapRect) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, r.W, r.H))
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min.Add(image.Pt(r.X, r.Y)), draw.Src)
	return out
}

// marked gives the crop of img with a numbered box for each mark.
func marked(img image.Image, s wire.SnapShot) *image.NRGBA {
	whole := area(s)
	out := cut(img, whole)
	k := math.Max(1, float64(max(whole.W, whole.H))/800)
	halo := color.NRGBA{0xFF, 0xFF, 0xFF, 0xE6}
	for i, m := range s.Marks {
		r := image.Rect(m.Rect.X, m.Rect.Y, m.Rect.X+m.Rect.W, m.Rect.Y+m.Rect.H).Sub(image.Pt(whole.X, whole.Y))
		frame(out, r, int(math.Round(4*k)), halo)
		frame(out, r, int(math.Round(2*k)), vermillion())
		x, y := float64(r.Min.X)+9*k, float64(r.Min.Y)-11*k
		if float64(r.Min.Y)-20*k < 0 {
			y = float64(r.Min.Y) + 11*k
		}
		disc(out, x, y, 9.75*k, white())
		disc(out, x, y, 8.25*k, vermillion())
		number(out, i+1, x, y, k)
	}
	return out
}

// frame draws a line of width w, centered on the edge of r.
func frame(img draw.Image, r image.Rectangle, w int, c color.Color) {
	outer, inner := r.Inset(-(w+1)/2), r.Inset(w/2)
	if inner.Empty() || r.Dx() <= w || r.Dy() <= w {
		inner = image.Rectangle{}
	}
	sides := []image.Rectangle{outer}
	if !inner.Empty() {
		sides = []image.Rectangle{
			image.Rect(outer.Min.X, outer.Min.Y, outer.Max.X, inner.Min.Y),
			image.Rect(outer.Min.X, inner.Max.Y, outer.Max.X, outer.Max.Y),
			image.Rect(outer.Min.X, inner.Min.Y, inner.Min.X, inner.Max.Y),
			image.Rect(inner.Max.X, inner.Min.Y, outer.Max.X, inner.Max.Y),
		}
	}
	for _, s := range sides {
		draw.Draw(img, s, image.NewUniform(c), image.Point{}, draw.Over)
	}
}

// disc fills a circle with a smooth edge.
func disc(img draw.Image, cx, cy, radius float64, c color.NRGBA) {
	for y := int(cy - radius - 1); y <= int(cy+radius+1); y++ {
		for x := int(cx - radius - 1); x <= int(cx+radius+1); x++ {
			cover := radius + 0.5 - math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			if cover <= 0 {
				continue
			}
			a := uint8(math.Min(cover, 1) * float64(c.A))
			draw.Draw(img, image.Rect(x, y, x+1, y+1), image.NewUniform(color.NRGBA{c.R, c.G, c.B, a}), image.Point{}, draw.Over)
		}
	}
}

// number draws n in white with its center at cx,cy, as large as the disc of the scale k permits.
func number(img draw.Image, n int, cx, cy, k float64) {
	// The digits 0 to 9, 5 by 7: one row for each byte, the left pixel is bit 4.
	glyphs := [10][7]byte{
		{14, 17, 19, 21, 25, 17, 14}, {4, 12, 4, 4, 4, 4, 14}, {14, 17, 1, 2, 4, 8, 31}, {31, 2, 4, 2, 1, 17, 14},
		{2, 6, 10, 18, 31, 2, 2}, {31, 16, 30, 1, 1, 17, 14}, {6, 8, 16, 30, 17, 17, 14}, {31, 1, 2, 4, 8, 8, 8},
		{14, 17, 17, 14, 17, 17, 14}, {14, 17, 17, 15, 1, 2, 12},
	}
	text := strconv.Itoa(n)
	cols := 6*len(text) - 1
	px := max(1, min(int(math.Round(8*k/7)), int(14*k)/cols))
	left, top := int(math.Round(cx-float64(cols*px)/2)), int(math.Round(cy-float64(7*px)/2))
	for i, d := range text {
		for row, bits := range glyphs[d-'0'] {
			for col := range 5 {
				if bits&(16>>col) != 0 {
					x, y := left+(i*6+col)*px, top+row*px
					draw.Draw(img, image.Rect(x, y, x+px, y+px), image.NewUniform(white()), image.Point{}, draw.Src)
				}
			}
		}
	}
}

// double scales img to two times its size, with a linear blend.
func double(img *image.NRGBA) *image.NRGBA {
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx()*2, b.Dy()*2))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			// The center of the pixel in the source, and its two neighbors on each axis.
			sx, sy := (float64(x)+0.5)/2-0.5, (float64(y)+0.5)/2-0.5
			x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
			fx, fy := sx-float64(x0), sy-float64(y0)
			var sum [4]float64
			for _, p := range [4]struct {
				x, y int
				w    float64
			}{{x0, y0, (1 - fx) * (1 - fy)}, {x0 + 1, y0, fx * (1 - fy)}, {x0, y0 + 1, (1 - fx) * fy}, {x0 + 1, y0 + 1, fx * fy}} {
				c := img.NRGBAAt(min(max(p.x, 0), b.Dx()-1), min(max(p.y, 0), b.Dy()-1))
				for i, v := range [4]uint8{c.R, c.G, c.B, c.A} {
					sum[i] += p.w * float64(v)
				}
			}
			out.SetNRGBA(x, y, color.NRGBA{uint8(sum[0] + 0.5), uint8(sum[1] + 0.5), uint8(sum[2] + 0.5), uint8(sum[3] + 0.5)})
		}
	}
	return out
}
