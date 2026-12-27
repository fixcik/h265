package heic

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"testing"
)

// shortened cuts the coded slice of an item to n bytes and closes the gap with
// a filler data unit, so the container still reads as it did.
func shortened(t *testing.T, data []byte, id uint32, n int) []byte {
	t.Helper()

	data = bytes.Clone(data)

	f, err := parse(memSource(data))
	if err != nil {
		t.Fatal(err)
	}

	b, err := f.meta.data(f.meta.items[id], f.src)
	if err != nil {
		t.Fatal(err)
	}

	whole := int(binary.BigEndian.Uint32(b))
	if 4+whole != len(b) || n+6 > whole {
		t.Fatalf("item %d is not one unit longer than %d bytes", id, n+6)
	}

	binary.BigEndian.PutUint32(b, uint32(n))
	binary.BigEndian.PutUint32(b[4+n:], uint32(whole-n-4))
	copy(b[8+n:], []byte{38 << 1, 1})

	return data
}

func opaqueSource(w, h int) *image.NRGBA {
	src := gridSourceImage(w, h)
	for i := range w * h {
		src.Pix[4*i+3] = 0xff
	}

	return src
}

// TestDecodeIncomplete refuses a picture that lost some of its slices when it
// is asked to, wherever in the file that picture is.
func TestDecodeIncomplete(t *testing.T) {
	opaque, seen := opaqueSource(200, 150), gridSourceImage(200, 150)

	for _, tc := range []struct {
		name string
		src  image.Image
		tile int
	}{
		{"picture", opaque, 0},
		{"picture with alpha", seen, 0},
		{"grid", opaque, 64},
		{"grid with alpha", seen, 64},
	} {
		data, err := encodeToBytes(tc.src, EncodeOptions{Tile: tc.tile})
		if err != nil {
			t.Fatal(err)
		}

		f, err := parse(memSource(data))
		if err != nil {
			t.Fatal(err)
		}

		if _, err := Decode(bytes.NewReader(data), Options{RefuseCorrupt: true}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		cut := 0

		for id, it := range f.meta.items {
			if it.typ != "hvc1" {
				continue
			}

			b, err := f.meta.data(it, f.src)
			if err != nil {
				t.Fatal(err)
			}

			for _, n := range []int{len(b) / 4, len(b) / 2, len(b) - 12} {
				broken := shortened(t, data, id, n)

				for _, threads := range []int{1, 4} {
					_, err = Decode(bytes.NewReader(broken), Options{RefuseCorrupt: true, Threads: threads})
					if err == nil {
						t.Errorf("%s: item %d cut to %d bytes of %d is decoded", tc.name, id, n, len(b))
					}
				}
			}

			cut++
		}

		if cut == 0 {
			t.Errorf("%s: no picture to cut", tc.name)
		}
	}
}

// TestDecodeMissingRows takes a picture whose slices end where they should,
// only short of its last rows, which is no error to the decoder itself.
func TestDecodeMissingRows(t *testing.T) {
	small, err := encodeToBytes(opaqueSource(128, 64), EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	tall, err := encodeToBytes(opaqueSource(128, 192), EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// The slice of the small picture under the parameter sets of the tall.
	f, err := parse(memSource(tall))
	if err != nil {
		t.Fatal(err)
	}

	from, err := parse(memSource(small))
	if err != nil {
		t.Fatal(err)
	}

	it := f.meta.items[f.meta.primary]

	slice, err := from.meta.data(from.meta.items[from.meta.primary], from.src)
	if err != nil {
		t.Fatal(err)
	}

	it.method, it.baseOffset, it.extents = 1, 0, []extent{{len: uint64(len(slice))}}
	f.meta.idat = slice

	if _, _, err := f.decodeStill(Options{}); err != nil {
		t.Errorf("without the option: %v", err)
	}

	f.refuseCorrupt = true

	if _, _, err := f.decodeStill(Options{}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v, want ErrCorrupt", err)
	}
}

// TestDecodeSequenceMissingRows is TestDecodeMissingRows for a picture track.
func TestDecodeSequenceMissingRows(t *testing.T) {
	const w, h = 64, 64

	tall, err := encodeToBytes(opaqueSource(w, 2*h), EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	still, err := parse(memSource(tall))
	if err != nil {
		t.Fatal(err)
	}

	f, err := parse(memSource(sequenceFile(t, w, h, 2)))
	if err != nil {
		t.Fatal(err)
	}

	f.refuseCorrupt = true

	if _, err := f.decodeSequence(Options{}, 0); err != nil {
		t.Fatal(err)
	}

	f.movie.tracks[0].hvcC = still.meta.prop(still.meta.items[still.meta.primary], "hvcC").hvcC

	if _, err := f.decodeSequence(Options{}, 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v, want ErrCorrupt", err)
	}
}
