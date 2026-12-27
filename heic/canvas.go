package heic

import (
	"image"
	"math"

	"github.com/gen2brain/h265/hevc"
)

// stripRows is how much of a picture is converted at a time, few enough rows
// to stay in the cache until they are copied out.
const stripRows = 64

// vectorPixels is the most pixels a row kernel converts at once.
const vectorPixels = 16

// canvas is the image returned, or some rows of it, which a picture is
// converted into a strip at a time with every pixel going straight to where
// the transforms put it.
type canvas struct {
	rows   *rowConverter
	layout layout
	// w and h are the dimensions of the picture, and size the bytes of a
	// pixel.
	w, h, size int
	// top is the row of the image that pix begins with.
	top int
	pix []uint8
}

// newCanvas takes the format of pic and alpha and leaves their planes. The
// canvas has room for at most rows rows of the image.
func (f *file) newCanvas(it *item, pic, alpha *hevc.Picture, ci ColorInfo,
	o Options, clapped bool, rows int,
) (*canvas, error) {
	conv, err := newRowConverter(pic, alpha, ci)
	if err != nil {
		return nil, err
	}

	l, err := f.layout(it, pic, o, clapped)
	if err != nil {
		return nil, err
	}

	size := conv.outDepth / 2

	return &canvas{
		rows: conv, layout: l, w: pic.CropW, h: pic.CropH, size: size,
		pix: make([]uint8, l.w*min(rows, l.h)*size),
	}, nil
}

// image is the rows from top up to end.
func (c *canvas) image(end int) image.Image {
	stride, rect := c.layout.w*c.size, image.Rect(0, c.top, c.layout.w, end)
	pix := c.pix[:rect.Dy()*stride]

	if c.size == 4 {
		return &image.NRGBA{Pix: pix, Stride: stride, Rect: rect}
	}

	return &image.NRGBA64{Pix: pix, Stride: stride, Rect: rect}
}

// draw converts an area of the picture. It takes in up to two rows above a
// strip and one below, and fewer than laneLead-1 columns on either side, for the
// chroma it interpolates against.
func (c *canvas) draw(pic, alpha *hevc.Picture, area image.Rectangle) {
	l := &c.layout
	area = area.Intersect(l.crop)

	// The rows of an area are cut where vectors end in those of the picture, as
	// the pixels left over at the end of one may round the other way.
	left := max(area.Min.X-1, 0) &^ (vectorPixels - 1)
	right := min((area.Max.X+vectorPixels)&^(vectorPixels-1), c.w)

	stride := (right - left) * c.size
	step := (l.stepX.Y*l.w + l.stepX.X) * c.size

	for from := area.Min.Y; from < area.Max.Y; from += stripRows {
		end := min(from+stripRows, area.Max.Y)
		// A strip begins on an even row, as the picture does.
		first, last := max((from-1)&^1, 0), min(end+1, c.h)

		pix := c.convert(pic, alpha, image.Rect(left, first, right, last))

		for y := from; y < end; y++ {
			at := l.origin.Add(l.stepX.Mul(area.Min.X - l.crop.Min.X)).
				Add(l.stepY.Mul(y - l.crop.Min.Y))
			row := pix[(y-first)*stride:][(area.Min.X-left)*c.size : (area.Max.X-left)*c.size]

			c.put(row, ((at.Y-c.top)*l.w+at.X)*c.size, step)
		}
	}
}

// convert returns the pixels of an area of the picture.
func (c *canvas) convert(pic, alpha *hevc.Picture, area image.Rectangle) []uint8 {
	defer crop(pic, area)()

	if alpha != nil {
		defer crop(alpha, area)()
	}

	return c.rows.convert(pic, alpha)
}

// crop narrows the crop of a picture to an area of it, and returns what undoes
// that.
func crop(pic *hevc.Picture, area image.Rectangle) func() {
	x, y, w, h := pic.CropX, pic.CropY, pic.CropW, pic.CropH

	pic.CropX, pic.CropY = x+area.Min.X, y+area.Min.Y
	pic.CropW, pic.CropH = area.Dx(), area.Dy()

	return func() { pic.CropX, pic.CropY, pic.CropW, pic.CropH = x, y, w, h }
}

// put writes the pixels of a row from offset o on, step bytes apart.
func (c *canvas) put(row []uint8, o, step int) {
	if step == c.size {
		copy(c.pix[o:], row)

		return
	}

	for ; len(row) != 0; row, o = row[c.size:], o+step {
		copy(c.pix[o:o+c.size], row)
	}
}

// toImage converts a picture and its alpha and applies the transforms of the
// item it came from, which may be nil.
func (f *file) toImage(it *item, pic, alpha *hevc.Picture, ci ColorInfo,
	o Options, clapped bool,
) (image.Image, error) {
	if o.ToYCbCr {
		if img, ok := planar(pic, alpha); ok {
			l, err := f.layout(it, pic, o, clapped)
			if l.transforms {
				return nil, ErrUnsupported
			}

			return img, err
		}
	}

	if y, _, _ := views(pic); !y.valid() {
		return nil, ErrInvalid
	}

	c, err := f.newCanvas(it, pic, alpha, ci, o, clapped, math.MaxInt)
	if err != nil {
		return nil, err
	}

	c.draw(pic, alpha, c.layout.crop)

	return c.image(c.layout.h), nil
}
