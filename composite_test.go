package psp

import (
	"bytes"
	"errors"
	"image"
	"io"
	"math"
	"testing"
)

// readComposite returns the channels of the uncropped image that Paint Shop Pro
// saved in the composite image bank, indexed by bitmap and channel type.
func readComposite(t *testing.T, data []byte) map[[2]uint16][]byte {
	t.Helper()
	d := newDecoder(bytes.NewReader(data))
	skipHeader := func() {
		start := d.pos
		d.skipTo(start + int64(d.readUint32()))
	}
	channels := make(map[[2]uint16][]byte)
	for {
		if _, err := d.r.Peek(1); errors.Is(err, io.EOF) {
			break
		}
		d.readBlock(func(bh *blockHeader) {
			if bh.id != compositeImageBankBlock {
				return
			}
			skipHeader()
			for d.pos < d.end {
				d.readBlock(func(bh *blockHeader) {
					if bh.id != thumbnailBlock {
						return
					}
					skipHeader()
					for d.pos < d.end {
						d.readBlock(func(bh *blockHeader) {
							if bh.id == channelBlock {
								ch := d.readChannelInfo(bh)
								channels[[2]uint16{uint16(ch.bitmapType), uint16(ch.channelType)}] =
									d.readChannelData(int64(ch.compressedLen), int64(d.width)*int64(d.height))
							}
						})
					}
				})
			}
		})
	}
	for ct := channelRed; ct <= channelBlue; ct++ {
		if channels[[2]uint16{uint16(dibComposite), uint16(ct)}] == nil {
			t.Fatalf("composite has no %s", ct)
		}
	}
	return channels
}

func TestCompositeReference(t *testing.T) {
	// The areas of the visible soft light layers in left-corners.
	softLight := []image.Rectangle{image.Rect(1, 1, 6, 5), image.Rect(2, 2, 6, 39)}

	for _, filename := range []string{"left-corners.pspimage", "v13-rgba-lz77.pspimage"} {
		t.Run(filename, func(t *testing.T) {
			data := readTestFile(t, filename)
			decoded, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			var tolerance func(image.Point) float64
			if filename == "left-corners.pspimage" {
				tolerance = func(p image.Point) float64 {
					if p.In(softLight[0]) || p.In(softLight[1]) {
						return 13
					}
					return 0
				}
			}
			compareComposite(t, data, decoded.(*image.NRGBA), tolerance)
		})
	}
}

// compareComposite compares an image with the lossless composite in the file it
// was decoded from. Differences are not allowed if tolerance is nil.
func compareComposite(t *testing.T, data []byte, img *image.NRGBA, tolerance func(image.Point) float64) {
	t.Helper()
	ref := readComposite(t, data)
	refAlpha := ref[[2]uint16{uint16(dibCompositeTransMask), 0}]
	for i := range len(img.Pix) / 4 {
		p := image.Pt(i%img.Rect.Dx(), i/img.Rect.Dx())
		got := img.Pix[i*4:][:4]
		if refAlpha != nil && got[3] != refAlpha[i] {
			t.Fatalf("%v: alpha = %d, want %d", p, got[3], refAlpha[i])
		}
		var maxDiff float64
		if tolerance != nil {
			maxDiff = tolerance(p)
		}
		for c := range 3 {
			v := float64(got[c])
			if refAlpha == nil {
				// The reference is flattened onto white.
				a := float64(got[3]) / 255
				v = math.Round(v*a + 255*(1-a))
			}
			want := float64(ref[[2]uint16{uint16(dibComposite), uint16(c + 1)}][i])
			if math.Abs(v-want) > maxDiff {
				t.Fatalf("%v: component %d = %v, want %v", p, c, v, want)
			}
		}
	}
}

func TestDecodeLayers(t *testing.T) {
	// Colors of the palette are gray levels equal to the index.
	pixel := func(x, y int32, value, alpha byte) testLayer {
		return newTestLayer(x, y, 1, 1, gray(value), testChannel{bitmap: dibTransMask, data: []byte{alpha}})
	}
	masked := func(mask [4]int32, data ...byte) testLayer {
		l := newTestLayer(0, 0, 2, 1, gray(3, 3), testChannel{bitmap: dibUserMask, data: data})
		l.mask = mask
		l.savedMask = [4]int32{0, 0, mask[2] - mask[0], mask[3] - mask[1]}
		return l
	}
	with := func(l testLayer, f func(*testLayer)) testLayer {
		f(&l)
		return l
	}

	tests := []struct {
		name   string
		layers []testLayer
		want   []byte // gray level and alpha of each pixel, nil if unsupported
	}{
		{"opaque over opaque", []testLayer{newTestLayer(0, 0, 2, 1, gray(1, 2)), newTestLayer(1, 0, 1, 1, gray(3))}, []byte{1, 255, 3, 255}},
		{"whole image over whole image", []testLayer{newTestLayer(0, 0, 2, 1, gray(1, 2)), newTestLayer(0, 0, 2, 1, gray(3, 0))}, []byte{3, 255, 0, 255}},
		{"position", []testLayer{pixel(1, 0, 3, 255)}, []byte{0, 0, 3, 255}},
		{"saved offset", []testLayer{with(pixel(-4, 0, 3, 255), func(l *testLayer) {
			l.rect = [4]int32{-4, 0, 2, 1}
			l.saved = [4]int32{5, 0, 6, 1}
		})}, []byte{0, 0, 3, 255}},
		{"clipped left", []testLayer{newTestLayer(-1, 0, 2, 1, gray(1, 2))}, []byte{2, 255, 0, 0}},
		{"clipped right", []testLayer{newTestLayer(1, 0, 2, 1, gray(1, 2))}, []byte{0, 0, 1, 255}},
		{"clipped top", []testLayer{newTestLayer(0, -1, 2, 2, gray(0, 1, 2, 3))}, []byte{2, 255, 3, 255}},
		{"clipped bottom", []testLayer{newTestLayer(0, 0, 2, 2, gray(0, 1, 2, 3))}, []byte{0, 255, 1, 255}},
		{"outside canvas", []testLayer{pixel(50, -50, 1, 255)}, []byte{0, 0, 0, 0}},
		{"opacity", []testLayer{with(newTestLayer(0, 0, 2, 1, gray(1, 2)), func(l *testLayer) { l.opacity = 51 })}, []byte{1, 51, 2, 51}},
		{"opacity and alpha", []testLayer{with(pixel(0, 0, 3, 100), func(l *testLayer) { l.opacity = 51 })}, []byte{3, 20, 0, 0}},
		{"zero alpha keeps backdrop", []testLayer{pixel(0, 0, 3, 7), pixel(0, 0, 1, 0)}, []byte{3, 7, 0, 0}},
		{"hidden", []testLayer{pixel(0, 0, 3, 255), with(pixel(1, 0, 3, 255), func(l *testLayer) { l.hidden = true })}, []byte{3, 255, 0, 0}},
		{"all hidden", []testLayer{with(pixel(1, 0, 3, 255), func(l *testLayer) { l.hidden = true })}, []byte{0, 0, 0, 0}},
		{"empty layer", []testLayer{newTestLayer(0, 0, 0, 0), pixel(0, 0, 3, 255)}, []byte{3, 255, 0, 0}},
		{"floating selection", []testLayer{with(pixel(0, 0, 3, 255), func(l *testLayer) { l.typ = layerFloatingRasterSelection })}, []byte{3, 255, 0, 0}},
		{"user mask", []testLayer{masked([4]int32{0, 0, 2, 1}, 10, 200)}, []byte{3, 10, 3, 200}},
		{"larger user mask", []testLayer{masked([4]int32{-1, 0, 3, 1}, 1, 10, 200, 2)}, []byte{3, 10, 3, 200}},
		{"inverted user mask", []testLayer{with(masked([4]int32{0, 0, 2, 1}, 10, 200), func(l *testLayer) { l.invertMask = 1 })}, []byte{3, 245, 3, 55}},
		{"smaller user mask", []testLayer{masked([4]int32{0, 0, 1, 1}, 10)}, nil},
		{"hidden vector", []testLayer{pixel(0, 0, 3, 255), {typ: layerVector, hidden: true}}, []byte{3, 255, 0, 0}},
		{"visible vector", []testLayer{pixel(0, 0, 3, 255), {typ: layerVector}}, nil},
		{"visible adjustment", []testLayer{pixel(0, 0, 3, 255), {typ: layerAdjustment}}, nil},
		{"visible mask layer", []testLayer{pixel(0, 0, 3, 255), {typ: layerMask}}, nil},
		{"hidden mask layer", []testLayer{pixel(0, 0, 3, 255), {typ: layerMask, hidden: true}}, []byte{3, 255, 0, 0}},
		{"visible group", []testLayer{pixel(0, 0, 3, 255), {typ: layerGroup}}, nil},
		{"hidden group", []testLayer{pixel(0, 0, 3, 255), {typ: layerGroup, hidden: true}}, nil},
		{"hidden unknown layer", []testLayer{pixel(0, 0, 3, 255), {typ: 7, hidden: true}}, nil},
		{"unknown blend mode", []testLayer{with(pixel(0, 0, 3, 255), func(l *testLayer) { l.blend = 21 })}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(8)
			f.height = 1
			f.testLayer, f.more = tt.layers[0], tt.layers[1:]
			data := f.bytes()
			img, err := Decode(bytes.NewReader(data))
			if tt.want == nil {
				if !errors.As(err, new(UnsupportedError)) {
					t.Fatalf("error = %v, want an UnsupportedError", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if want := image.Rect(0, 0, 2, 1); img.Bounds() != want {
				t.Errorf("bounds = %v, want %v", img.Bounds(), want)
			}
			var got []byte
			for p := range len(tt.want) / 2 {
				pix := img.(*image.NRGBA).Pix[p*4:]
				if pix[0] != pix[1] || pix[0] != pix[2] {
					t.Errorf("pixel %d is not gray: %v", p, pix[:4])
				}
				got = append(got, pix[0], pix[3])
			}
			if !bytes.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDecodeDisabledMask(t *testing.T) {
	f := newTestFile(8, gray(0, 1, 2, 3), testChannel{bitmap: dibUserMask, data: []byte{1}})
	f.maskDisabled = 1
	data := f.bytes()
	img, err := Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	checkConfig(t, data, img)
	if typ, pix := pixels(t, img); typ != "Paletted" || !bytes.Equal(pix, []byte{0, 1, 2, 3}) {
		t.Errorf("got %s %v", typ, pix)
	}
}

func TestDecodeBlendedLayers(t *testing.T) {
	// Multiply a level of 0.6 by 0.4 at 50% alpha over a backdrop with 80% alpha:
	//
	//	alpha = 0.5 + 0.8 - 0.4 = 0.9
	//	color = (0.5*0.2*0.4 + 0.5*0.8*0.24 + 0.5*0.8*0.6) / 0.9 = 0.41778
	mask := func(data ...byte) testChannel { return testChannel{bitmap: dibTransMask, data: data} }

	t.Run("8-bit", func(t *testing.T) {
		f := newTestFile(8)
		f.grayscale = true
		f.width, f.height = 1, 1
		f.testLayer = newTestLayer(0, 0, 1, 1, gray(153), mask(204))
		top := newTestLayer(0, 0, 1, 1, gray(102), mask(255))
		top.blend = blendMultiply
		top.opacity = 128
		f.more = []testLayer{top}
		data := f.bytes()
		img, err := Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		checkConfig(t, data, img)
		// 128/255 is slightly more than 50%.
		if _, pix := pixels(t, img); !bytes.Equal(pix, []byte{106, 106, 106, 230}) {
			t.Errorf("got %v", pix)
		}
	})
	t.Run("16-bit", func(t *testing.T) {
		f := newTestFile(16)
		f.grayscale = true
		f.width, f.height = 1, 1
		f.testLayer = newTestLayer(0, 0, 1, 1, gray(0x99, 0x99), mask(204))
		top := newTestLayer(0, 0, 1, 1, gray(0x66, 0x66), mask(0x00, 0x80))
		top.blend = blendMultiply
		f.more = []testLayer{top}
		data := f.bytes()
		img, err := Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		checkConfig(t, data, img)
		got, ok := img.(*image.NRGBA64)
		if !ok {
			t.Fatalf("type = %T", img)
		}
		c := got.NRGBA64At(0, 0)
		if c.R != c.G || c.R != c.B || math.Abs(float64(c.R)-0.41778*65535) > 1.5 || math.Abs(float64(c.A)-0.9*65535) > 1.5 {
			t.Errorf("got %v", c)
		}
	})
}
