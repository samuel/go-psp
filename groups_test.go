package psp

import (
	"bytes"
	"errors"
	"image"
	"testing"
)

// newTestGroup returns a group layer. Its layers must follow it.
func newTestGroup(count uint32) testLayer {
	f := testFile{version: 9}
	b := le.AppendUint32(nil, 9)
	b = le.AppendUint32(b, count)
	b = append(b, 0) // linked
	return testLayer{typ: layerGroup, opacity: 255, extension: f.block(groupExtensionBlock, 0, b)}
}

func newTestMaskLayer(x, y, width, height int32, data ...byte) testLayer {
	f := testFile{version: 9}
	b := le.AppendUint32(nil, 9)
	b = append(b, 255, 0, 0, 0, 50) // overlay color and opacity, only used for display
	return testLayer{
		typ: layerMask, opacity: 255,
		mask: [4]int32{x, y, x + width, y + height}, savedMask: [4]int32{0, 0, width, height},
		extension: f.block(maskExtensionBlock, 0, b),
		channels:  []testChannel{{bitmap: dibUserMask, data: data}},
	}
}

func TestDecodeGroupsAndMasks(t *testing.T) {
	// Layers cover the canvas of 2x1 pixels, or one of them.
	full := func(a, b byte) testLayer { return newTestLayer(0, 0, 2, 1, gray(a, b)) }
	left := func(v byte) testLayer { return newTestLayer(0, 0, 1, 1, gray(v)) }
	right := func(v byte) testLayer { return newTestLayer(1, 0, 1, 1, gray(v)) }
	opacity := func(l testLayer, v byte) testLayer { l.opacity = v; return l }
	blend := func(l testLayer, mode blendMode) testLayer { l.blend = mode; return l }
	hidden := func(l testLayer) testLayer { l.hidden = true; return l }
	disabled := func(l testLayer) testLayer { l.maskDisabled = 1; return l }
	inverted := func(l testLayer) testLayer { l.invertMask = 1; return l }
	group, mask := newTestGroup, newTestMaskLayer

	const unsupported = "unsupported variant"
	tests := []struct {
		name    string
		layers  []testLayer
		want    []byte // gray level and alpha of each pixel
		wantErr string
	}{
		{"group", []testLayer{group(1), full(10, 20)}, []byte{10, 255, 20, 255}, ""},
		{"group order", []testLayer{full(10, 20), group(2), left(30), left(40), right(50)}, []byte{40, 255, 50, 255}, ""},
		{"group opacity", []testLayer{group(2), opacity(left(100), 255), opacity(right(100), 51), full(0, 0)}, []byte{0, 255, 0, 255}, ""},
		{"opacity applies once", []testLayer{opacity(group(2), 51), left(10), left(20)}, []byte{20, 51, 0, 0}, ""},
		{"nested opacity", []testLayer{opacity(group(1), 51), opacity(group(1), 102), left(10)}, []byte{10, 20, 0, 0}, ""},
		{"hidden group", []testLayer{full(10, 20), hidden(group(1)), full(30, 40), right(50)}, []byte{10, 255, 50, 255}, ""},
		{"hidden nested group", []testLayer{full(10, 20), hidden(group(2)), group(1), left(30), right(40)}, []byte{10, 255, 20, 255}, ""},
		{"visible group with hidden layer", []testLayer{full(10, 20), group(2), hidden(left(30)), right(40)}, []byte{10, 255, 40, 255}, ""},
		{"nested group counts as one layer", []testLayer{opacity(group(2), 0), group(2), left(10), left(20), left(30), right(40)}, []byte{0, 0, 40, 255}, ""},
		{"groups that end together", []testLayer{opacity(group(1), 0), group(1), group(1), left(10), right(40)}, []byte{0, 0, 40, 255}, ""},
		{"empty group", []testLayer{opacity(group(0), 0), full(10, 20)}, []byte{10, 255, 20, 255}, ""},
		{"group without pixels", []testLayer{full(10, 20), group(1), {typ: layerRaster}}, []byte{10, 255, 20, 255}, ""},
		{"group outside canvas", []testLayer{full(10, 20), group(1), newTestLayer(9, 9, 1, 1, gray(1))}, []byte{10, 255, 20, 255}, ""},
		{"blend mode of group", []testLayer{full(100, 200), blend(group(2), blendDifference), left(30), left(40)}, []byte{60, 255, 200, 255}, ""},
		{"blend mode in group", []testLayer{full(100, 200), group(2), full(50, 50), blend(left(30), blendDifference)}, []byte{20, 255, 50, 255}, ""},
		{"group grows left", []testLayer{group(2), right(10), left(20)}, []byte{20, 255, 10, 255}, ""},

		{"mask", []testLayer{full(10, 20), mask(0, 0, 2, 1, 7, 200)}, []byte{10, 7, 20, 200}, ""},
		{"mask covers all layers below", []testLayer{left(10), right(20), mask(0, 0, 2, 1, 0, 200)}, []byte{10, 0, 20, 200}, ""},
		{"layer above mask", []testLayer{full(10, 20), mask(0, 0, 2, 1, 0, 0), right(30)}, []byte{10, 0, 30, 255}, ""},
		{"hidden outside mask", []testLayer{full(10, 20), mask(1, 0, 1, 1, 200)}, []byte{10, 0, 20, 200}, ""},
		{"mask larger than canvas", []testLayer{full(10, 20), mask(-1, -1, 3, 2, 1, 2, 3, 4, 5, 6)}, []byte{10, 5, 20, 6}, ""},
		{"empty mask", []testLayer{full(10, 20), {typ: layerMask, opacity: 255}}, []byte{10, 0, 20, 0}, ""},
		{"mask opacity", []testLayer{full(10, 20), opacity(mask(0, 0, 1, 1, 0), 51)}, []byte{10, 204, 20, 204}, ""},
		{"two masks", []testLayer{full(10, 20), mask(0, 0, 2, 1, 51, 255), mask(0, 0, 2, 1, 102, 255)}, []byte{10, 20, 20, 255}, ""},
		{"hidden mask", []testLayer{full(10, 20), hidden(mask(0, 0, 2, 1, 0, 0)), left(30)}, []byte{30, 255, 20, 255}, ""},
		{"disabled mask", []testLayer{full(10, 20), disabled(mask(0, 0, 2, 1, 0, 0)), left(30)}, []byte{30, 255, 20, 255}, ""},
		{"inverted mask", []testLayer{full(10, 20), inverted(mask(0, 0, 2, 1, 0, 200))}, []byte{10, 255, 20, 55}, ""},
		{"inverted smaller mask", []testLayer{full(10, 20), inverted(mask(0, 0, 1, 1, 0))}, nil, unsupported},
		{"mask at the bottom", []testLayer{mask(0, 0, 2, 1, 0, 0), full(10, 20)}, []byte{10, 255, 20, 255}, ""},
		{"mask in group", []testLayer{full(10, 20), group(2), full(30, 40), mask(0, 0, 2, 1, 0, 255)}, []byte{10, 255, 40, 255}, ""},
		{"mask in hidden group", []testLayer{full(10, 20), hidden(group(2)), full(30, 40), mask(0, 0, 2, 1, 0, 0)}, []byte{10, 255, 20, 255}, ""},
		{"mask over group", []testLayer{group(1), full(30, 40), mask(0, 0, 2, 1, 9, 255)}, []byte{30, 9, 40, 255}, ""},

		{"missing layers", []testLayer{group(2), full(10, 20)}, nil, unsupported},
		{"missing layer count", []testLayer{{typ: layerGroup}, full(10, 20)}, nil, "missing layer count of group"},
		{"unknown blend mode of group", []testLayer{blend(group(1), 21), full(10, 20)}, nil, "unsupported blend mode"},
		{"short mask", []testLayer{full(10, 20), mask(0, 0, 2, 1, 7)}, nil, "wrong amount of channel data"},
		{"missing mask", []testLayer{full(10, 20), func() testLayer { l := mask(0, 0, 2, 1); l.channels = nil; return l }()}, nil, "missing mask of mask layer"},
		{"duplicate mask", []testLayer{full(10, 20), func() testLayer {
			l := mask(0, 0, 2, 1, 7, 7)
			l.channels = append(l.channels, l.channels[0])
			return l
		}()}, nil, "duplicate user mask"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(8)
			f.grayscale, f.palette = true, 0
			f.width, f.height = 2, 1
			f.testLayer, f.more = tt.layers[0], tt.layers[1:]
			data := f.bytes()
			if tt.wantErr != "" {
				checkError(t, data, tt.wantErr)
				return
			}
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if want := image.Rect(0, 0, 2, 1); img.Bounds() != want {
				t.Fatalf("bounds = %v, want %v", img.Bounds(), want)
			}
			var got []byte
			for x := range 2 {
				c := toNRGBA(img, nil).(*image.NRGBA).NRGBAAt(x, 0)
				got = append(got, c.R, c.A)
			}
			if !bytes.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDecodeGroup16Bit(t *testing.T) {
	f := newTestFile(16)
	f.grayscale = true
	f.width, f.height = 2, 1
	f.testLayer = newTestGroup(2)
	f.more = []testLayer{
		newTestLayer(0, 0, 2, 1, gray(1, 2, 3, 4)),
		newTestMaskLayer(1, 0, 1, 1, 5, 6),
	}
	data := f.bytes()
	img, err := Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	checkConfig(t, data, img)
	want := []byte{2, 1, 2, 1, 2, 1, 0, 0, 4, 3, 4, 3, 4, 3, 6, 5}
	if typ, pix := pixels(t, img); typ != "NRGBA64" || !bytes.Equal(pix, want) {
		t.Errorf("got %s %v, want %v", typ, pix, want)
	}
}

func TestDecodeNestedGroupLimit(t *testing.T) {
	f := newTestFile(8)
	f.grayscale, f.palette = true, 0
	f.width, f.height = 1<<14, 1<<13 // two levels are within the limit
	decode := func(groups int) error {
		f.testLayer, f.more = newTestGroup(1), nil
		for range groups - 1 {
			f.more = append(f.more, newTestGroup(1))
		}
		f.more = append(f.more, newTestLayer(0, 0, 1, 1, gray(1)))
		_, err := DecodeConfig(bytes.NewReader(f.bytes()))
		return err
	}
	if err := decode(2); err != nil {
		t.Error(err)
	}
	if err := decode(3); !errors.As(err, new(UnsupportedError)) {
		t.Errorf("error = %v, want an UnsupportedError", err)
	}
}
