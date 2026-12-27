package heic

import (
	"bytes"
	"image"
	"io"
	"slices"

	"github.com/gen2brain/h265/hevc"
)

// Strip is some rows of an image that is handed over from the top down.
type Strip struct {
	// Image holds the rows, as Decode would return them, with bounds that
	// place them in the whole. The next strip overwrites its pixels.
	Image image.Image
	// Size is the size of the whole.
	Size image.Point
	// Color describes the color space the image was decoded from.
	Color ColorInfo
}

// DecodeStrips is Decode for an image that need not be held whole. It calls fn
// with every rows rows of it, and what is left of them last, and returns the
// first error of fn. An error found late in the file comes after the strips
// above it.
//
// An opaque grid is decoded a row of tiles at a time, or a column when it is
// turned, one tile after another. What it takes then depends on the size of the
// tiles rather than of the image. Of any other picture the planes are held
// whole.
func DecodeStrips(r io.Reader, rows int, fn func(Strip) error, opts ...Options) error {
	o := options(opts)

	f, err := open(r, o)
	if err != nil {
		return err
	}

	return f.decodeStrips(rows, o, fn)
}

func (f *file) decodeStrips(rows int, o Options, fn func(Strip) error) error {
	if rows <= 0 {
		return ErrUnsupported
	}

	it, err := f.primary()
	if err != nil || o.ToYCbCr {
		return f.cutStrips(rows, o, fn)
	}

	if f.laned(it, o) {
		l, err := f.newLanes(it, rows, o, fn)
		if err != nil {
			return err
		}

		if done, err := l.decode(); done || err != nil {
			return err
		}
	}

	pic, alpha, clapped, err := f.decodePlanes(it)
	if err != nil {
		return err
	}

	if y, _, _ := views(pic); !y.valid() {
		return ErrInvalid
	}

	ci := f.colorInfo(it, pic)

	c, err := f.newCanvas(it, pic, alpha, ci, o, clapped, rows)
	if err != nil {
		return err
	}

	s := &strips{canvas: c, rows: rows, ci: ci, fn: fn}

	return s.fill(pic, alpha, c.layout.h)
}

// cutStrips decodes an image whole, for one that is not converted here.
func (f *file) cutStrips(rows int, o Options, fn func(Strip) error) error {
	img, ci, err := f.decodeStill(o)
	if err != nil {
		return err
	}

	b := img.Bounds()

	for y := b.Min.Y; y < b.Max.Y; y += rows {
		part := img.(interface {
			SubImage(r image.Rectangle) image.Image
		}).SubImage(image.Rect(b.Min.X, y, b.Max.X, min(y+rows, b.Max.Y)))

		if err := fn(Strip{Image: part, Size: b.Size(), Color: ci}); err != nil {
			return err
		}
	}

	return nil
}

// strips hands over a canvas of a few rows whenever those are drawn.
type strips struct {
	canvas *canvas
	rows   int
	// next is the first row not drawn yet.
	next int
	ci   ColorInfo
	fn   func(Strip) error
}

// fill draws the rows of the image up to to.
func (s *strips) fill(pic, alpha *hevc.Picture, to int) error {
	c := s.canvas

	for to = min(to, c.layout.h); s.next < to; {
		full := min(c.top+s.rows, c.layout.h)
		end := min(full, to)

		c.draw(pic, alpha, c.layout.source(s.next, end))
		s.next = end

		if end < full {
			break
		}

		size := image.Pt(c.layout.w, c.layout.h)
		if err := s.fn(Strip{Image: c.image(end), Size: size, Color: s.ci}); err != nil {
			return err
		}

		c.top = end
	}

	return nil
}

// laneLead is the rows or columns around a lane, which on one side are those of
// the lane before it. Two of them waited for the chroma across the edge, and a
// canvas reads fewer than vectorPixels more, on the other side for nothing.
const laneLead = 2 * vectorPixels

// lanes decodes a grid in the order its image is handed over, a lane at a
// time: a row of its tiles, or a column when the image is turned.
type lanes struct {
	f     *file
	it    *item
	o     Options
	g     gridInfo
	tiles []uint32
	*strips

	// clapped reports an aperture that the crop of grid has, which is the
	// stitched picture without planes.
	clapped       bool
	grid          *hevc.Picture
	columns, back bool
	tw, th        int
	// pic holds a lane with laneLead on both sides of it.
	pic *hevc.Picture
}

// laned reports whether lanes take an item. Its tiles have to be described
// alike, as the first to be decoded need not be the first of the grid.
func (f *file) laned(it *item, o Options) bool {
	if !f.banded(it, o) {
		return false
	}

	var first *hevc.Config

	return !slices.ContainsFunc(f.meta.refsTo("dimg", it.id), func(id uint32) bool {
		p := f.meta.prop(f.meta.items[id], "hvcC")
		if p == nil || p.hvcC == nil {
			return true
		}

		if first == nil {
			first = p.hvcC
		}

		return !slices.EqualFunc(first.NALUnits, p.hvcC.NALUnits, bytes.Equal)
	})
}

func (f *file) newLanes(it *item, rows int, o Options, fn func(Strip) error) (*lanes, error) {
	g, tiles, err := f.gridOf(it)
	if err != nil {
		return nil, err
	}

	if n := f.limit(); n > 0 && g.w*g.h > n {
		return nil, ErrUnsupported
	}

	return &lanes{f: f, it: it, o: o, g: g, tiles: tiles, strips: &strips{rows: rows, fn: fn}}, nil
}

// decode reports false for a grid it leaves alone, having handed over nothing.
func (l *lanes) decode() (bool, error) {
	// The tiles go one after another, each with all of the goroutines.
	var dec itemDecoder

	dec.use(l.f.workers(0))

	// The transforms say which tile comes first, so they are read before the
	// format of the tiles is known, and again once it is.
	turn, err := l.f.layout(l.it, &hevc.Picture{CropW: l.g.w, CropH: l.g.h}, l.o, true)
	if err != nil {
		return false, err
	}

	l.columns, l.back = turn.sweep()

	count, across := l.g.rows, l.g.cols
	if l.columns {
		count, across = across, count
	}

	for n := range count {
		lane := n
		if l.back {
			lane = count - 1 - n
		}

		for i := range across {
			at := image.Pt(i, lane)
			if l.columns {
				at = image.Pt(lane, i)
			}

			p, err := l.f.decodeTile(&dec, l.tiles[at.Y*l.g.cols+at.X])
			if err != nil {
				return false, err
			}

			if l.pic == nil {
				// A tile this narrow, or with chroma it shares, is no lane.
				sw, sh := subsampling(p.ChromaFormat)
				if min(p.CropW, p.CropH) < laneLead || p.CropW%sw != 0 || p.CropH%sh != 0 {
					return false, nil
				}

				if err := l.start(p); err != nil {
					return false, err
				}
			}

			if p.CropW != l.tw || p.CropH != l.th ||
				p.ChromaFormat != l.pic.ChromaFormat || p.BitDepth != l.pic.BitDepth {
				return false, ErrInvalid
			}

			if i == 0 && n != 0 {
				l.keepLead()
			}

			from := l.begin(lane)
			blitAt(l.pic, p, at.X*l.tw-from.X, at.Y*l.th-from.Y, l.tw, l.th)
			p.Release()
		}

		if err := l.draw(lane, n == count-1); err != nil {
			return false, err
		}
	}

	return true, nil
}

// start takes the format of the first tile.
func (l *lanes) start(p *hevc.Picture) error {
	l.tw, l.th = p.CropW, p.CropH
	if !l.g.coveredBy(l.tw, l.th) {
		return ErrInvalid
	}

	l.grid = &hevc.Picture{
		CropW: l.g.w, CropH: l.g.h, ChromaFormat: p.ChromaFormat, BitDepth: p.BitDepth,
	}
	l.clapped = l.f.clip(l.it, l.grid)
	l.ci = l.f.colorInfo(l.it, p)

	var err error

	l.canvas, err = l.f.newCanvas(l.it, l.grid, nil, l.ci, l.o, l.clapped, l.rows)
	if err != nil {
		return err
	}

	l.columns, l.back = l.canvas.layout.sweep()

	// The only tiles of a lane may be much larger than the picture.
	size := gridInfo{w: l.g.w, h: min(l.th, l.g.h) + 2*laneLead}
	if l.columns {
		size = gridInfo{w: min(l.tw, l.g.w) + 2*laneLead, h: l.g.h}
	}

	l.pic = newGrid(p, size)

	return nil
}

// begin is where in the grid the picture of a lane begins.
func (l *lanes) begin(lane int) image.Point {
	if l.columns {
		return image.Pt(lane*l.tw-laneLead, 0)
	}

	return image.Pt(0, lane*l.th-laneLead)
}

// keepLead moves the side of the lane drawn before that the next one begins
// with to where that has it.
func (l *lanes) keepLead() {
	along, size := image.Pt(0, 1), image.Pt(l.pic.Width, laneLead)
	step := l.th

	if l.columns {
		along, size = image.Pt(1, 0), image.Pt(laneLead, l.pic.Height)
		step = l.tw
	}

	from, to := along.Mul(step), image.Point{}
	if l.back {
		from, to = along.Mul(laneLead), along.Mul(laneLead+step)
	}

	// The size is rounded up for the chroma of an odd one.
	l.pic.CropX, l.pic.CropY = from.X, from.Y
	blitAt(l.pic, l.pic, to.X, to.Y, size.X+size.X&1, size.Y+size.Y&1)
}

// draw hands over what the lane completes. The two rows or columns beside the
// next one wait for its chroma, unless there is none.
func (l *lanes) draw(lane int, last bool) error {
	c := l.canvas
	from := l.begin(lane)

	// Where the lane begins in the picture, along the way it is swept.
	begin, step, crop := lane*l.th-l.grid.CropY, l.th, [2]int{c.layout.crop.Min.Y, c.layout.crop.Max.Y}
	if l.columns {
		begin, step, crop = lane*l.tw-l.grid.CropX, l.tw, [2]int{c.layout.crop.Min.X, c.layout.crop.Max.X}
	}

	to := begin + step - 2 - crop[0]
	if l.back {
		to = crop[1] - (begin + 2)
	}

	if last {
		to = c.layout.h
	}

	l.pic.CropX, l.pic.CropY = l.grid.CropX-from.X, l.grid.CropY-from.Y
	l.pic.CropW, l.pic.CropH = l.grid.CropW, l.grid.CropH

	return l.fill(l.pic, nil, to)
}
