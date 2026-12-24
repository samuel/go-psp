package psp

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

// withVectorLayer returns a copy of a file of major version 4 or later in which
// the first layer is a visible vector layer.
func withVectorLayer(t testing.TB, data []byte) []byte {
	t.Helper()
	data = bytes.Clone(data)
	d := newDecoder(bytes.NewReader(data))
	var done bool
	for !done {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != layerStartBlock {
				return
			}
			d.readBlock(func(*blockHeader) {
				d.readUint32() // chunk length
				d.skip(int64(d.readUint16()))
				data[d.pos] = byte(layerVector)
				const visibleOffset = 1 + 2*16 + 2
				data[d.pos+visibleOffset] = 1
			})
			done = true
		})
	}
	return data
}

func TestDecodeEmbeddedComposite(t *testing.T) {
	for _, filename := range []string{"left-corners.pspimage", "v13-rgba-lz77.pspimage"} {
		t.Run(filename, func(t *testing.T) {
			data := withVectorLayer(t, readTestFile(t, filename))
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			ref := readComposite(t, data)
			alpha := ref[[2]uint16{uint16(dibCompositeTransMask), 0}]
			var want []byte
			for i := range ref[[2]uint16{uint16(dibComposite), uint16(channelRed)}] {
				for ct := channelRed; ct <= channelBlue; ct++ {
					want = append(want, ref[[2]uint16{uint16(dibComposite), uint16(ct)}][i])
				}
				if alpha != nil {
					want = append(want, alpha[i])
				} else {
					want = append(want, 255)
				}
			}
			if typ, pix := pixels(t, img); typ != "NRGBA" || !bytes.Equal(pix, want) {
				t.Errorf("%s image differs from the composite", typ)
			}
		})
	}

	// These have only a thumbnail in the composite image bank.
	for _, filename := range []string{"v13-paletted-lz77.pspimage", "v13-gray16-lz77.pspimage", "v13-rgb-lz77.pspimage"} {
		t.Run(filename, func(t *testing.T) {
			data := withVectorLayer(t, readTestFile(t, filename))
			if _, err := Decode(bytes.NewReader(data)); !errors.As(err, new(UnsupportedError)) {
				t.Errorf("error = %v, want an UnsupportedError", err)
			}
		})
	}
}

// TestDecodeJPEGComposite decodes files with vector layers that have only a JPEG
// composite.
func TestDecodeJPEGComposite(t *testing.T) {
	type pixel struct {
		p    image.Point
		want [3]int
	}
	// The colors are those that ImageMagick decodes.
	tests := []struct {
		filename      string
		width, height int
		pixels        []pixel
	}{
		{"psp-converter/flag_brazil.psp", 400, 400, []pixel{
			{image.Pt(5, 5), [3]int{255, 255, 255}},
			{image.Pt(200, 125), [3]int{255, 235, 97}},
			{image.Pt(200, 200), [3]int{0, 139, 229}},
			{image.Pt(60, 200), [3]int{64, 185, 32}},
			{image.Pt(200, 290), [3]int{255, 221, 52}},
		}},
		{"psp-converter/message.psp", 320, 320, []pixel{
			{image.Pt(10, 10), [3]int{255, 255, 255}},
			{image.Pt(160, 120), [3]int{216, 216, 254}},
			{image.Pt(160, 160), [3]int{209, 210, 254}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			data := readTestFile(t, tt.filename)
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if want := image.Rect(0, 0, tt.width, tt.height); img.Bounds() != want {
				t.Fatalf("bounds = %v, want %v", img.Bounds(), want)
			}
			for _, p := range tt.pixels {
				c := img.(*image.NRGBA).NRGBAAt(p.p.X, p.p.Y)
				// JPEG decoders round differently.
				const tolerance = 4
				for i, got := range [3]byte{c.R, c.G, c.B} {
					if d := int(got) - p.want[i]; d < -tolerance || d > tolerance {
						t.Errorf("%v: color = %v, want %v", p.p, c, p.want)
						break
					}
				}
				if c.A != 255 {
					t.Errorf("%v: alpha = %d", p.p, c.A)
				}
			}
		})
	}
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testComposite describes an image in the composite image bank.
type testComposite struct {
	typ           compositeImageType
	width, height int32
	depth         uint16
	comp          compression
	palette       []byte // gray levels, no color block if nil
	channels      []testChannel
	jpeg          []byte
}

// compositeBank returns a composite image bank block.
func (f *testFile) compositeBank(images ...testComposite) []byte {
	b := le.AppendUint32(nil, 8)
	b = le.AppendUint32(b, uint32(len(images)))
	for _, c := range images {
		a := le.AppendUint32(nil, 24)
		a = le.AppendUint32(a, uint32(c.width))
		a = le.AppendUint32(a, uint32(c.height))
		a = le.AppendUint16(a, c.depth)
		a = le.AppendUint16(a, uint16(c.comp))
		a = le.AppendUint16(a, 1) // plane count
		a = le.AppendUint32(a, 0) // color count
		a = le.AppendUint16(a, uint16(c.typ))
		b = append(b, f.block(compositeAttributesBlock, 0, a)...)
	}
	for _, c := range images {
		if c.comp == compressionJPEG {
			j := le.AppendUint32(nil, 14)
			j = le.AppendUint32(j, uint32(len(c.jpeg)))
			j = le.AppendUint32(j, 0) // uncompressed length
			j = le.AppendUint16(j, uint16(dibThumbnail))
			b = append(b, f.block(jpegBlock, 0, append(j, c.jpeg...))...)
			continue
		}
		i := le.AppendUint32(nil, 8)
		i = le.AppendUint16(i, 1)
		i = le.AppendUint16(i, uint16(len(c.channels)))
		if c.palette != nil {
			p := le.AppendUint32(nil, 8)
			p = le.AppendUint32(p, uint32(len(c.palette)))
			for _, v := range c.palette {
				p = append(p, v, v, v, 0)
			}
			i = append(i, f.block(colorBlock, 0, p)...)
		}
		for _, ch := range c.channels {
			i = append(i, f.channelBlock(ch)...)
		}
		b = append(b, f.block(thumbnailBlock, 0, i)...)
	}
	return f.block(compositeImageBankBlock, 0, b)
}

func TestDecodeSyntheticComposite(t *testing.T) {
	channel := func(ct channelType, data ...byte) testChannel {
		return testChannel{bitmap: dibComposite, channel: ct, data: data}
	}
	mask := func(data ...byte) testChannel {
		return testChannel{bitmap: dibCompositeTransMask, data: data}
	}
	rgb := []testChannel{channel(channelRed, 1, 2), channel(channelGreen, 3, 4), channel(channelBlue, 5, 6)}
	full := func(depth uint16, channels ...testChannel) testComposite {
		return testComposite{width: 2, height: 1, depth: depth, channels: channels}
	}
	with := func(c testComposite, f func(*testComposite)) testComposite {
		f(&c)
		return c
	}
	setGray := func(f *testFile) { f.grayscale = true }
	pix24 := []byte{1, 3, 5, 255, 2, 4, 6, 255}
	thumbnail := testComposite{typ: compositeImageThumbnail, width: 2, height: 1, depth: 24, channels: []testChannel{
		channel(channelRed, 9, 9), channel(channelGreen, 9, 9), channel(channelBlue, 9, 9),
	}}
	jpegThumbnail := testComposite{typ: compositeImageThumbnail, width: 2, height: 1, depth: 24, comp: compressionJPEG}
	fullJPEG := func(depth uint16, data []byte) testComposite {
		return testComposite{width: 2, height: 1, depth: depth, comp: compressionJPEG, jpeg: data}
	}
	whiteJPEG := encodeJPEG(t, &image.Gray{Pix: []byte{255, 255}, Stride: 2, Rect: image.Rect(0, 0, 2, 1)})
	const unsupported = "unsupported layer type"

	tests := []struct {
		name    string
		depth   uint16
		setup   func(*testFile)
		images  []testComposite
		typ     string
		want    []byte
		wantErr string // substring of the error
	}{
		{"24-bit", 24, nil, []testComposite{full(24, rgb...)}, "NRGBA", pix24, ""},
		{"24-bit mask", 24, nil, []testComposite{full(24, append(rgb[:3:3], mask(0, 9))...)}, "NRGBA", []byte{1, 3, 5, 0, 2, 4, 6, 9}, ""},
		{"after JPEG", 24, nil, []testComposite{jpegThumbnail, full(24, rgb...)}, "NRGBA", pix24, ""},
		{"after thumbnail", 24, nil, []testComposite{thumbnail, full(24, rgb...)}, "NRGBA", pix24, ""},
		{"before thumbnail", 24, nil, []testComposite{full(24, rgb...), thumbnail}, "NRGBA", pix24, ""},
		{"other compression than layers", 24, func(f *testFile) { f.comp = compressionLZ77 }, []testComposite{full(24, rgb...)}, "NRGBA", pix24, ""},
		{"RLE", 8, setGray, []testComposite{with(full(8, channel(0, 130, 7)), func(c *testComposite) { c.comp = compressionRLE })}, "Gray", []byte{7, 7}, ""},
		{"gray8", 8, setGray, []testComposite{full(8, channel(0, 7, 200))}, "Gray", []byte{7, 200}, ""},
		{"gray8 mask", 8, setGray, []testComposite{full(8, channel(0, 7, 200), mask(1, 2))}, "NRGBA", []byte{7, 7, 7, 1, 200, 200, 200, 2}, ""},
		{"gray16", 16, setGray, []testComposite{full(16, channel(0, 1, 2, 3, 4))}, "Gray16", []byte{2, 1, 4, 3}, ""},
		{"48-bit", 48, nil, []testComposite{full(48, channel(channelRed, 1, 2, 3, 4), channel(channelGreen, 5, 6, 7, 8), channel(channelBlue, 9, 10, 11, 12))},
			"NRGBA64", []byte{2, 1, 6, 5, 10, 9, 255, 255, 4, 3, 8, 7, 12, 11, 255, 255}, ""},
		{"paletted", 8, nil, []testComposite{full(8, channel(0, 3, 1))}, "Paletted", []byte{3, 1}, ""},
		{"own palette", 8, nil, []testComposite{with(full(8, channel(0, 0, 5)), func(c *testComposite) { c.palette = []byte{60, 50, 40, 30, 20, 10} })},
			"Paletted", []byte{0, 5}, ""},

		{"JPEG", 24, nil, []testComposite{fullJPEG(24, whiteJPEG)}, "NRGBA", bytes.Repeat([]byte{255}, 8), ""},
		{"gray JPEG", 8, setGray, []testComposite{fullJPEG(8, whiteJPEG)}, "Gray", []byte{255, 255}, ""},
		{"lossless after JPEG", 24, nil, []testComposite{fullJPEG(24, whiteJPEG), full(24, rgb...)}, "NRGBA", pix24, ""},
		{"lossless before JPEG", 24, nil, []testComposite{full(24, rgb...), fullJPEG(24, whiteJPEG)}, "NRGBA", pix24, ""},

		{"no images", 24, nil, []testComposite{}, "", nil, unsupported},
		{"only thumbnails", 24, nil, []testComposite{thumbnail, jpegThumbnail}, "", nil, unsupported},
		{"JPEG without data", 24, nil, []testComposite{fullJPEG(24, nil)}, "", nil, "unexpected EOF"},
		{"JPEG of another size", 24, nil, []testComposite{fullJPEG(24, encodeJPEG(t, image.NewGray(image.Rect(0, 0, 3, 1))))}, "", nil, "wrong size of JPEG composite"},
		{"JPEG in 48-bit", 48, nil, []testComposite{fullJPEG(24, whiteJPEG)}, "", nil, unsupported},
		{"JPEG in paletted", 8, nil, []testComposite{fullJPEG(8, whiteJPEG)}, "", nil, unsupported},
		{"smaller composite", 24, nil, []testComposite{with(full(24, rgb...), func(c *testComposite) { c.width = 1 })}, "", nil, unsupported},
		{"larger composite", 24, nil, []testComposite{with(full(24, rgb...), func(c *testComposite) { c.height = 2 })}, "", nil, unsupported},
		{"lower bit depth", 48, nil, []testComposite{full(24, rgb...)}, "", nil, unsupported},
		{"no channels", 24, nil, []testComposite{full(24)}, "", nil, unsupported},
		{"missing channel", 24, nil, []testComposite{full(24, rgb[:2]...)}, "", nil, "missing channel channelBlue"},
		{"short channel", 8, setGray, []testComposite{full(8, channel(0, 1))}, "", nil, "wrong amount of channel data"},
		{"palette index", 8, nil, []testComposite{full(8, channel(0, 0, 4))}, "", nil, "palette index out of range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(tt.depth)
			f.width, f.height = 2, 1
			if tt.setup != nil {
				tt.setup(&f)
			}
			f.typ = layerVector
			data := append(f.header(), f.compositeBank(tt.images...)...)
			if f.palette != 0 {
				data = append(data, f.colorBlock()...)
			}
			data = append(data, f.layerBank()...)
			if tt.wantErr != "" {
				checkError(t, data, tt.wantErr)
				return
			}
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if typ, pix := pixels(t, img); typ != tt.typ || !bytes.Equal(pix, tt.want) {
				t.Errorf("got %s %v, want %s %v", typ, pix, tt.typ, tt.want)
			}
			if tt.name == "own palette" {
				if r, _, _, _ := img.At(1, 0).RGBA(); r>>8 != 10 {
					t.Errorf("color = %d, want 10", r>>8)
				}
			}
		})
	}
}

func TestDecodeCompositeUse(t *testing.T) {
	raster := newTestLayer(0, 0, 2, 1, gray(1, 2))
	smallMask := newTestLayer(0, 0, 2, 1, gray(1, 2), testChannel{bitmap: dibUserMask, data: []byte{1}})
	smallMask.mask = [4]int32{0, 0, 1, 1}
	smallMask.savedMask = smallMask.mask
	unknownBlend := raster
	unknownBlend.blend = 21
	hiddenGroup := newTestGroup(1)
	hiddenGroup.hidden = true

	fromLayers, fromComposite := []byte{1, 2}, []byte{8, 9}
	tests := []struct {
		name   string
		layers []testLayer
		want   []byte
	}{
		{"raster", []testLayer{raster}, fromLayers},
		{"hidden vector", []testLayer{raster, {typ: layerVector, hidden: true}}, fromLayers},
		{"vector", []testLayer{raster, {typ: layerVector}}, fromComposite},
		{"adjustment after two layers", []testLayer{raster, raster, {typ: layerAdjustment}}, fromComposite},
		{"hidden mask layer", []testLayer{raster, {typ: layerMask, hidden: true}}, fromLayers},
		{"hidden group with vector", []testLayer{raster, hiddenGroup, {typ: layerVector}}, fromLayers},
		{"vector in group", []testLayer{newTestGroup(2), raster, {typ: layerVector}}, fromComposite},
		{"incomplete group", []testLayer{newTestGroup(2), raster}, fromComposite},
		{"hidden unknown layer", []testLayer{raster, {typ: 7, hidden: true}}, fromComposite},
		{"unknown blend mode", []testLayer{raster, unknownBlend}, fromComposite},
		{"small user mask", []testLayer{smallMask}, fromComposite},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(8)
			f.grayscale = true
			f.width, f.height = 2, 1
			f.testLayer, f.more = tt.layers[0], tt.layers[1:]
			bank := f.compositeBank(testComposite{width: 2, height: 1, depth: 8, channels: []testChannel{
				{bitmap: dibComposite, data: fromComposite},
			}})
			data := append(append(f.header(), bank...), f.layerBank()...)
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if typ, pix := pixels(t, img); typ != "Gray" || !bytes.Equal(pix, tt.want) {
				t.Errorf("got %s %v, want %v", typ, pix, tt.want)
			}
			if want := image.Rect(0, 0, 2, 1); img.Bounds() != want {
				t.Errorf("bounds = %v, want %v", img.Bounds(), want)
			}
		})
	}

	t.Run("malformed layer", func(t *testing.T) {
		f := newTestFile(8, gray(1))
		f.grayscale = true
		bank := f.compositeBank(testComposite{width: 2, height: 2, depth: 8, channels: []testChannel{
			{bitmap: dibComposite, data: []byte{1, 2, 3, 4}},
		}})
		checkError(t, append(append(f.header(), bank...), f.layerBank()...), "wrong amount of channel data")
	})
	t.Run("malformed bank that is not needed", func(t *testing.T) {
		f := newTestFile(8, gray(0, 1, 2, 3))
		f.grayscale = true
		bank := f.block(compositeImageBankBlock, 0, []byte(strings.Repeat("x", 100)))
		if _, err := Decode(bytes.NewReader(append(append(f.header(), bank...), f.layerBank()...))); err != nil {
			t.Error(err)
		}
	})
	t.Run("malformed bank", func(t *testing.T) {
		f := newTestFile(8)
		f.typ = layerVector
		bank := f.block(compositeImageBankBlock, 0, []byte(strings.Repeat("x", 100)))
		checkError(t, append(append(f.header(), bank...), f.layerBank()...), "data exceeds the enclosing block")
	})
}
