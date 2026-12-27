package heic

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"testing"

	"github.com/gen2brain/h265/hevc"
)

// collect puts the strips of a decode back together, checking what is promised
// of each.
func collect(t *testing.T, name string, f *file, rows int, o Options) image.Image {
	t.Helper()

	var (
		out  *image.NRGBA
		deep *image.NRGBA64
		next int
		size image.Point
	)

	err := f.decodeStrips(rows, o, func(s Strip) error {
		b := s.Image.Bounds()

		if size == (image.Point{}) {
			size = s.Size
		}

		if s.Size != size || b.Min != image.Pt(0, next) || b.Dx() != size.X ||
			b.Dy() != min(rows, size.Y-next) {
			t.Fatalf("%s: strip %v at row %d of %v", name, b, next, s.Size)
		}

		next = b.Max.Y

		switch m := s.Image.(type) {
		case *image.NRGBA:
			if out == nil {
				out = image.NewNRGBA(image.Rectangle{Max: size})
			}

			for y := b.Min.Y; y < b.Max.Y; y++ {
				copy(out.Pix[out.PixOffset(0, y):], m.Pix[m.PixOffset(0, y):][:4*size.X])
			}
		case *image.NRGBA64:
			if deep == nil {
				deep = image.NewNRGBA64(image.Rectangle{Max: size})
			}

			for y := b.Min.Y; y < b.Max.Y; y++ {
				copy(deep.Pix[deep.PixOffset(0, y):], m.Pix[m.PixOffset(0, y):][:8*size.X])
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	if next != size.Y || next == 0 {
		t.Fatalf("%s: %d rows of %v", name, next, size)
	}

	if deep != nil {
		return deep
	}

	return out
}

// TestDecodeStrips holds the strips to the image Decode returns, over the
// samplings, depths, tiles and transforms it tells apart.
func TestDecodeStrips(t *testing.T) {
	for _, size := range [][2]int{{200, 150}, {131, 129}, {130, 66}} {
		even, odd := aperture(200, 150, 20, 34), aperture(200, 150, 21, 35)

		transforms := [][]property{nil}
		if size[0] == 200 {
			transforms = append(transforms, []property{even}, []property{odd})

			for angle := range uint8(4) {
				transforms = append(transforms, []property{even, {typ: "irot", angle: angle}},
					[]property{odd, {typ: "irot", angle: angle}, {typ: "imir", axis: angle & 1}})
			}
		}

		for angle := range uint8(4) {
			for axis := range uint8(2) {
				transforms = append(transforms, []property{{typ: "irot", angle: angle}, {typ: "imir", axis: axis}})
			}

			transforms = append(transforms, []property{{typ: "irot", angle: angle}})
		}

		for _, src := range []*image.NRGBA{opaqueSource(size[0], size[1]), gridSourceImage(size[0], size[1])} {
			for _, chroma := range []ChromaFormat{Chroma420, Chroma422, Chroma444, ChromaGray} {
				for _, depth := range []int{8, 10} {
					for _, tile := range []int{0, 64, 128} {
						if tile == 0 && size[0]%2 != 0 {
							continue
						}

						data, err := encodeToBytes(src, EncodeOptions{Chroma: chroma, BitDepth: depth, Tile: tile})
						if err != nil {
							t.Fatal(err)
						}

						for i, props := range transforms {
							o := Options{AutoRotate: true}

							want, _, err := transformed(t, data, props...).decodeStill(o)
							if errors.Is(err, ErrUnsupported) {
								// The planes of alpha have no such aperture.
								err = transformed(t, data, props...).decodeStrips(16, o, nil)
								if !errors.Is(err, ErrUnsupported) {
									t.Errorf("err = %v, want ErrUnsupported", err)
								}

								continue
							}

							if err != nil {
								t.Fatalf("%v/chroma%d/%dbit/tile%d/%d: %v", size, chroma, depth, tile, i, err)
							}

							for _, rows := range []int{1, 16, 48, 1000} {
								if rows == 1 && i%5 != 0 {
									continue
								}

								name := fmt.Sprintf("%v/opaque %v/chroma%d/%dbit/tile%d/%d/%d rows", size,
									src.Opaque(), chroma, depth, tile, i, rows)

								got := collect(t, name, transformed(t, data, props...), rows, o)

								if got.Bounds() != want.Bounds() || !bytes.Equal(pixOf(t, got), pixOf(t, want)) {
									t.Errorf("%s: differs", name)
								}
							}
						}
					}
				}
			}
		}
	}
}

// TestDecodeStripsOfFiles takes the files of testdata, and what has no primary
// item or is asked for as planes, through the exported function.
func TestDecodeStripsOfFiles(t *testing.T) {
	files := map[string][]byte{"sequence": sequenceFile(t, 64, 64, 2)}
	for _, name := range []string{"alpha", "basic", "chroma422", "chroma444", "grid_alpha", "lossless", "main10", "thumb"} {
		files[name] = mustRead(t, "testdata/"+name+".heic")
	}

	for name, data := range files {
		for _, o := range []Options{{}, {AutoRotate: true}, {ToYCbCr: true}} {
			want, ci, err := DecodeColor(bytes.NewReader(data), o)
			if err != nil {
				t.Fatal(err)
			}

			next := 0

			err = DecodeStrips(bytes.NewReader(data), 50, func(s Strip) error {
				b := s.Image.Bounds()

				if s.Size != want.Bounds().Size() || b.Min.Y != next || fmt.Sprint(s.Color) != fmt.Sprint(ci) {
					t.Errorf("%s: strip %v of %v, color %v", name, b, s.Size, s.Color)
				}

				for y := b.Min.Y; y < b.Max.Y; y++ {
					for x := b.Min.X; x < b.Max.X; x++ {
						if s.Image.At(x, y) != want.At(x, y) {
							t.Fatalf("%s: pixel %d,%d differs", name, x, y)
						}
					}
				}

				next = b.Max.Y

				return nil
			}, o)
			if err != nil || next != want.Bounds().Dy() {
				t.Errorf("%s: %v after %d rows", name, err, next)
			}
		}
	}
}

// TestDecodeStripsStops returns the error of the callback, and of a tile that
// lies in the last strip or outside the part of the grid that is kept.
func TestDecodeStripsStops(t *testing.T) {
	data, err := encodeToBytes(opaqueSource(256, 256), EncodeOptions{Tile: 64})
	if err != nil {
		t.Fatal(err)
	}

	stop, calls := errors.New("stop"), 0

	err = DecodeStrips(bytes.NewReader(data), 16, func(Strip) error {
		calls++

		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("err = %v after %d calls", err, calls)
	}

	if err := DecodeStrips(bytes.NewReader(data), 0, func(Strip) error { return nil }); err == nil {
		t.Error("strips of no rows")
	}

	f, err := parse(memSource(data))
	if err != nil {
		t.Fatal(err)
	}

	tiles := f.meta.refsTo("dimg", f.meta.primary)

	for _, clap := range []bool{false, true} {
		for angle := range uint8(4) {
			for _, id := range tiles {
				b, err := f.meta.data(f.meta.items[id], f.src)
				if err != nil {
					t.Fatal(err)
				}

				props := []property{{typ: "irot", angle: angle}}
				if clap {
					props = append(props, aperture(256, 256, 70, 70))
				}

				broken := transformed(t, shortened(t, data, id, len(b)/2), props...)

				if err := broken.decodeStrips(16, Options{AutoRotate: true}, func(Strip) error { return nil }); err == nil {
					t.Errorf("irot %d, aperture %v: tile %d is broken and decoded", angle, clap, id)
				}
			}
		}
	}
}

// TestDecodeStripsHoldsOneRowOfTiles bounds what is kept of a grid.
func TestDecodeStripsHoldsOneRowOfTiles(t *testing.T) {
	data, err := encodeToBytes(opaqueSource(256, 512), EncodeOptions{Tile: 64})
	if err != nil {
		t.Fatal(err)
	}

	for angle, want := range []image.Point{{256, 64 + 2*laneLead}, {64 + 2*laneLead, 512}} {
		f := transformed(t, data, property{typ: "irot", angle: uint8(angle)})

		l, err := f.newLanes(f.meta.items[f.meta.primary], 16, Options{AutoRotate: true}, nil)
		if err != nil {
			t.Fatal(err)
		}

		if err := l.start(&hevc.Picture{CropW: 64, CropH: 64, ChromaFormat: 1, BitDepth: 8}); err != nil {
			t.Fatal(err)
		}

		if got := image.Pt(l.pic.Width, l.pic.Height); got != want {
			t.Errorf("irot %d: %v held of the grid, want %v", angle, got, want)
		}
	}
}

// TestDecodeStripsRefusesGrids takes grids that are refused before any of them
// is handed over.
func TestDecodeStripsRefusesGrids(t *testing.T) {
	data, err := encodeToBytes(opaqueSource(256, 256), EncodeOptions{Tile: 64})
	if err != nil {
		t.Fatal(err)
	}

	never := func(Strip) error {
		t.Error("a strip of a refused grid")

		return nil
	}

	err = DecodeStrips(bytes.NewReader(data), 16, never, Options{FrameSizeLimit: 256*256 - 1})
	if !errors.Is(err, ErrUnsupported) {
		t.Errorf("over the limit: err = %v, want ErrUnsupported", err)
	}

	for _, w := range []uint16{257, 192} {
		f := transformed(t, data)
		it := f.meta.items[f.meta.primary]

		// Four rows of four tiles, and the size in sixteen bits.
		grid := append([]byte{0, 0, 3, 3}, byte(w>>8), byte(w), 1, 0)

		it.method, it.baseOffset, it.extents = 1, 0, []extent{{len: uint64(len(grid))}}
		f.meta.idat = grid

		if err := f.decodeStrips(16, Options{}, never); !errors.Is(err, ErrInvalid) {
			t.Errorf("4 tiles of 64 for a width of %d: err = %v, want ErrInvalid", w, err)
		}
	}
}

// TestLanedTiles leaves tiles that are described apart from one another to be
// decoded in their own order.
func TestLanedTiles(t *testing.T) {
	data, err := encodeToBytes(opaqueSource(128, 64), EncodeOptions{Tile: 64})
	if err != nil {
		t.Fatal(err)
	}

	f := transformed(t, data)
	it := f.meta.items[f.meta.primary]

	if !f.laned(it, Options{}) {
		t.Error("a plain grid is not decoded in lanes")
	}

	last := f.meta.items[f.meta.refsTo("dimg", it.id)[1]]
	other := *f.meta.prop(last, "hvcC")
	cfg := *other.hvcC
	other.hvcC = &cfg

	for i, ip := range last.props {
		if f.meta.props[ip.idx].typ == "hvcC" {
			last.props = append([]itemProp{}, last.props...)
			last.props[i].idx = len(f.meta.props)
		}
	}

	f.meta.props = append(f.meta.props, other)

	if !f.laned(it, Options{}) {
		t.Error("an equal configuration is told apart")
	}

	cfg.NALUnits = append([][]byte{{0x4e, 1}}, cfg.NALUnits...)

	if f.laned(it, Options{}) {
		t.Error("a different configuration is not told apart")
	}
}

// TestDecodeStripsRefusesOtherTiles replaces a tile by one of another size,
// which its own data describe and its item does not.
func TestDecodeStripsRefusesOtherTiles(t *testing.T) {
	data, err := encodeToBytes(opaqueSource(128, 128), EncodeOptions{Tile: 64})
	if err != nil {
		t.Fatal(err)
	}

	small, err := encodeToBytes(opaqueSource(64, 32), EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	from := transformed(t, small)
	it := from.meta.items[from.meta.primary]

	slice, err := from.meta.data(it, from.src)
	if err != nil {
		t.Fatal(err)
	}

	var own []byte

	for _, u := range from.meta.prop(it, "hvcC").hvcC.NALUnits {
		own = append(own, byte(len(u)>>24), byte(len(u)>>16), byte(len(u)>>8), byte(len(u)))
		own = append(own, u...)
	}

	f := transformed(t, data)
	f.meta.idat = append(own, slice...)

	last := f.meta.items[f.meta.refsTo("dimg", f.meta.primary)[3]]
	last.method, last.baseOffset, last.extents = 1, 0, []extent{{len: uint64(len(f.meta.idat))}}

	if err := f.decodeStrips(16, Options{}, func(Strip) error { return nil }); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}
