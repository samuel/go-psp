package psp

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var le = binary.LittleEndian

// testFile describes a PSP file. The embedded layer is the bottom one.
type testFile struct {
	version       uint16
	width, height int32
	comp          compression
	depth         uint16
	planes        uint16
	grayscale     bool
	palette       int // number of colors, no color block if 0
	testLayer
	more []testLayer
}

type testLayer struct {
	name            string // since version 4
	typ             layerType
	hidden          bool
	opacity         byte
	blend           blendMode
	rect, saved     [4]int32
	mask, savedMask [4]int32
	maskDisabled    byte
	invertMask      byte
	extension       []byte // blocks after the attributes, since version 4
	channels        []testChannel
}

type testChannel struct {
	bitmap  bitmapType
	channel channelType
	data    []byte // as stored in the file
	lenDiff int32  // added to the compressed length
	slack   int    // number of bytes following the data
}

// newTestFile returns a 2x2 file without compression.
func newTestFile(depth uint16, channels ...testChannel) testFile {
	f := testFile{
		version: 9, width: 2, height: 2, depth: depth, planes: 1,
		testLayer: newTestLayer(0, 0, 2, 2, channels...),
	}
	switch depth {
	case 1:
		f.palette = 2
	case 8:
		f.palette = 4
	}
	return f
}

func newTestLayer(x, y, width, height int32, channels ...testChannel) testLayer {
	return testLayer{
		typ: layerRaster, opacity: 255,
		rect: [4]int32{x, y, x + width, y + height}, saved: [4]int32{0, 0, width, height},
		channels: channels,
	}
}

func (f *testFile) block(id blockID, initLen int, body []byte) []byte {
	b := le.AppendUint16(bytes.Clone(blockMagic), uint16(id))
	if f.version < 4 {
		b = le.AppendUint32(b, uint32(initLen))
	}
	b = le.AppendUint32(b, uint32(len(body)))
	return append(b, body...)
}

func (f *testFile) header() []byte {
	b := le.AppendUint16(bytes.Clone(fileMagic), f.version)
	b = le.AppendUint16(b, 0)
	var h []byte
	if f.version >= 4 {
		h = le.AppendUint32(h, 42)
	}
	h = le.AppendUint32(h, uint32(f.width))
	h = le.AppendUint32(h, uint32(f.height))
	h = append(h, make([]byte, 9)...) // resolution
	h = le.AppendUint16(h, uint16(f.comp))
	h = le.AppendUint16(h, f.depth)
	h = le.AppendUint16(h, f.planes)
	h = le.AppendUint32(h, 0) // color count
	if f.grayscale {
		h = append(h, 1)
	} else {
		h = append(h, 0)
	}
	h = append(h, make([]byte, 8)...)
	h = le.AppendUint16(h, 1) // layer count
	return append(b, f.block(imageBlock, len(h), h)...)
}

func (f *testFile) colorBlock() []byte {
	var c []byte
	if f.version >= 4 {
		c = le.AppendUint32(c, 8)
	}
	c = le.AppendUint32(c, uint32(f.palette))
	for i := range min(f.palette, 300) {
		c = append(c, byte(i), byte(i), byte(i), 0)
	}
	return f.block(colorBlock, 4, c)
}

func (f *testFile) layerBank() []byte {
	body := f.layerBlock(&f.testLayer)
	for i := range f.more {
		body = append(body, f.layerBlock(&f.more[i])...)
	}
	return f.block(layerStartBlock, 0, body)
}

func (f *testFile) layerBlock(tl *testLayer) []byte {
	typ := tl.typ
	if f.version < 4 {
		typ-- // from raster to normal
	}
	appendRect := func(b []byte, r [4]int32) []byte {
		for _, v := range r {
			b = le.AppendUint32(b, uint32(v))
		}
		return b
	}
	attrs := appendRect(appendRect([]byte{byte(typ)}, tl.rect), tl.saved)
	visible := byte(1)
	if tl.hidden {
		visible = 0
	}
	attrs = append(attrs, tl.opacity, byte(tl.blend), visible, 0, 0) // protected, link group
	attrs = appendRect(appendRect(attrs, tl.mask), tl.savedMask)
	attrs = append(attrs, 0, tl.maskDisabled, tl.invertMask)
	attrs = append(attrs, make([]byte, 2+40)...)

	var l []byte
	if f.version >= 4 {
		l = le.AppendUint32(l, uint32(4+2+len(tl.name)+len(attrs)))
		l = le.AppendUint16(l, uint16(len(tl.name)))
		l = append(l, tl.name...)
		l = append(l, attrs...)
		l = append(l, tl.extension...)
		l = le.AppendUint32(l, 8)
	} else {
		l = append(make([]byte, 256), attrs...)
	}
	l = le.AppendUint16(l, 1)
	l = le.AppendUint16(l, uint16(len(tl.channels)))
	initLen := len(l)
	for _, ch := range tl.channels {
		l = append(l, f.channelBlock(ch)...)
	}
	return f.block(layerBlock, initLen, l)
}

func (f *testFile) channelBlock(ch testChannel) []byte {
	var c []byte
	if f.version >= 4 {
		c = le.AppendUint32(c, 16)
	}
	c = le.AppendUint32(c, uint32(int32(len(ch.data))+ch.lenDiff))
	c = le.AppendUint32(c, 0)
	c = le.AppendUint16(c, uint16(ch.bitmap))
	c = le.AppendUint16(c, uint16(ch.channel))
	c = append(c, ch.data...)
	c = append(c, make([]byte, ch.slack)...)
	return f.block(channelBlock, 12, c)
}

func (f *testFile) bytes() []byte {
	b := f.header()
	if f.palette != 0 {
		b = append(b, f.colorBlock()...)
	}
	return append(b, f.layerBank()...)
}

func deflate(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gray(data ...byte) testChannel {
	return testChannel{data: data}
}

func TestDecodeSynthetic(t *testing.T) {
	other := testChannel{bitmap: dibSelection, data: []byte{9, 9, 9, 9, 9}}
	rgb := func(slack int) []testChannel {
		return []testChannel{
			{channel: channelRed, data: deflate(t, []byte{1, 2, 3, 4}), slack: slack},
			{channel: channelGreen, data: deflate(t, []byte{5, 6, 7, 8})},
			{channel: channelBlue, data: deflate(t, []byte{9, 10, 11, 12})},
		}
	}
	rgbPix := []byte{1, 5, 9, 255, 2, 6, 10, 255, 3, 7, 11, 255, 4, 8, 12, 255}

	tests := []struct {
		name  string
		file  testFile
		setup func(*testFile)
		want  []byte
	}{
		{"uncompressed", newTestFile(8, gray(0, 1, 2, 3)), nil, []byte{0, 1, 2, 3}},
		{"named layer", newTestFile(8, gray(0, 1, 2, 3)), func(f *testFile) { f.name = strings.Repeat("x", 2000) }, []byte{0, 1, 2, 3}},
		{"other bitmap before image", newTestFile(8, other, gray(0, 1, 2, 3)), nil, []byte{0, 1, 2, 3}},
		{"other bitmap after image", newTestFile(8, gray(0, 1, 2, 3), other), nil, []byte{0, 1, 2, 3}},
		{"v3 other bitmap", newTestFile(8, other, gray(0, 1, 2, 3)), func(f *testFile) { f.version = 3 }, []byte{0, 1, 2, 3}},
		{"rle", newTestFile(8, gray(131, 2, 1, 3)), func(f *testFile) { f.comp = compressionRLE }, []byte{2, 2, 2, 3}},
		{"slack after channel", newTestFile(24, rgb(5000)...), func(f *testFile) { f.comp = compressionLZ77 }, rgbPix},
		{"color block in 24-bit file", newTestFile(24, rgb(0)...), func(f *testFile) {
			f.comp = compressionLZ77
			f.palette = 2
		}, rgbPix},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(&tt.file)
			}
			data := tt.file.bytes()
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if _, pix := pixels(t, img); !bytes.Equal(pix, tt.want) {
				t.Errorf("pixels = %v, want %v", pix, tt.want)
			}
		})
	}
}

// TestDecodeLargeChannels decodes channels that are much larger than the
// buffers of the readers involved.
func TestDecodeLargeChannels(t *testing.T) {
	const width, height = 301, 200
	rnd := rand.New(rand.NewPCG(1, 2))
	want := make([]byte, width*height*4)
	var planes [3][]byte
	for c := range planes {
		planes[c] = make([]byte, width*height)
		for i := range planes[c] {
			planes[c][i] = byte(rnd.Uint32())
			want[i*4+c] = planes[c][i]
			want[i*4+3] = 255
		}
	}

	encodeRLE := func(data []byte) []byte {
		var b []byte
		for run := range slices.Chunk(data, 128) {
			b = append(b, byte(len(run)))
			b = append(b, run...)
		}
		return b
	}
	tests := []struct {
		name   string
		comp   compression
		encode func([]byte) []byte
	}{
		{"none", compressionNone, func(b []byte) []byte { return b }},
		{"rle", compressionRLE, encodeRLE},
		{"lz77", compressionLZ77, func(b []byte) []byte { return deflate(t, b) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(24)
			f.comp = tt.comp
			f.width, f.height = width, height
			f.rect = [4]int32{0, 0, width, height}
			f.saved = f.rect
			for c, plane := range planes {
				f.channels = append(f.channels, testChannel{
					channel: channelRed + channelType(c),
					data:    tt.encode(plane),
				})
			}
			data := f.bytes()
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if want := image.Rect(0, 0, width, height); img.Bounds() != want {
				t.Errorf("bounds = %v, want %v", img.Bounds(), want)
			}
			if typ, pix := pixels(t, img); typ != "NRGBA" || !bytes.Equal(pix, want) {
				t.Errorf("wrong pixels in %s image", typ)
			}
		})
	}
}

func TestDecodeFormats(t *testing.T) {
	const w, h = 2, 1
	setGray := func(f *testFile) { f.grayscale = true }
	mask := func(data ...byte) testChannel {
		return testChannel{bitmap: dibTransMask, data: data}
	}
	color := func(red, green, blue []byte) []testChannel {
		return []testChannel{
			{channel: channelRed, data: red},
			{channel: channelGreen, data: green},
			{channel: channelBlue, data: blue},
		}
	}
	color24 := color([]byte{1, 2}, []byte{3, 4}, []byte{5, 6})
	color48 := color([]byte{1, 2, 3, 4}, []byte{5, 6, 7, 8}, []byte{9, 10, 11, 12})

	tests := []struct {
		name     string
		depth    uint16
		setup    func(*testFile)
		channels []testChannel
		typ      string
		want     []byte
	}{
		{"gray8", 8, setGray, []testChannel{gray(7, 200)}, "Gray", []byte{7, 200}},
		{"gray8 ignores palette", 8, func(f *testFile) {
			f.grayscale = true
			f.palette = 1
		}, []testChannel{gray(7, 200)}, "Gray", []byte{7, 200}},
		{"gray8 mask", 8, setGray, []testChannel{gray(7, 200), mask(0, 128)}, "NRGBA", []byte{7, 7, 7, 0, 200, 200, 200, 128}},
		{"paletted mask", 8, nil, []testChannel{gray(3, 1), mask(10, 255)}, "NRGBA", []byte{3, 3, 3, 10, 1, 1, 1, 255}},
		{"mask before image", 8, nil, []testChannel{mask(10, 255), gray(3, 1)}, "NRGBA", []byte{3, 3, 3, 10, 1, 1, 1, 255}},
		{"bilevel mask", 1, nil, []testChannel{gray(0x40, 0, 0, 0), mask(10, 255)}, "NRGBA", []byte{0, 0, 0, 10, 1, 1, 1, 255}},
		{"gray16 8-bit mask", 16, setGray, []testChannel{gray(1, 2, 3, 4), mask(5, 6)}, "NRGBA64",
			[]byte{2, 1, 2, 1, 2, 1, 5, 5, 4, 3, 4, 3, 4, 3, 6, 6}},
		{"gray16 16-bit mask", 16, setGray, []testChannel{gray(1, 2, 3, 4), mask(5, 6, 7, 8)}, "NRGBA64",
			[]byte{2, 1, 2, 1, 2, 1, 6, 5, 4, 3, 4, 3, 4, 3, 8, 7}},
		{"24-bit", 24, nil, color24, "NRGBA", []byte{1, 3, 5, 255, 2, 4, 6, 255}},
		{"24-bit mask", 24, nil, append(color24[:3:3], mask(0, 9)), "NRGBA", []byte{1, 3, 5, 0, 2, 4, 6, 9}},
		{"48-bit", 48, nil, color48, "NRGBA64",
			[]byte{2, 1, 6, 5, 10, 9, 255, 255, 4, 3, 8, 7, 12, 11, 255, 255}},
		{"48-bit 8-bit mask", 48, nil, append(color48[:3:3], mask(0, 9)), "NRGBA64",
			[]byte{2, 1, 6, 5, 10, 9, 0, 0, 4, 3, 8, 7, 12, 11, 9, 9}},
		{"48-bit 16-bit mask", 48, nil, append(color48[:3:3], mask(1, 2, 3, 4)), "NRGBA64",
			[]byte{2, 1, 6, 5, 10, 9, 2, 1, 4, 3, 8, 7, 12, 11, 4, 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(tt.depth, tt.channels...)
			f.width, f.height = w, h
			f.rect = [4]int32{0, 0, w, h}
			f.saved = f.rect
			if tt.setup != nil {
				tt.setup(&f)
			}
			data := f.bytes()
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			typ, pix := pixels(t, img)
			if typ != tt.typ || !bytes.Equal(pix, tt.want) {
				t.Errorf("got %s %v, want %s %v", typ, pix, tt.typ, tt.want)
			}
		})
	}
}

func TestDecodeBilevelStride(t *testing.T) {
	for _, width := range []int{1, 7, 8, 9, 31, 32, 33, 80} {
		const height = 3
		stride := (width + 31) / 32 * 4
		data := make([]byte, stride*height)
		want := make([]byte, width*height)
		for y := range height {
			for x := range width {
				if (x+y)%3 == 0 {
					want[y*width+x] = 1
					data[y*stride+x/8] |= 0x80 >> (x % 8)
				}
			}
		}
		f := newTestFile(1, gray(data...))
		f.width, f.height = int32(width), height
		f.rect = [4]int32{0, 0, int32(width), height}
		f.saved = f.rect
		file := f.bytes()
		img, err := Decode(bytes.NewReader(file))
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		checkConfig(t, file, img)
		if typ, pix := pixels(t, img); typ != "Paletted" || !bytes.Equal(pix, want) {
			t.Errorf("width %d: got %s %v, want %v", width, typ, pix, want)
		}
	}
}

func TestDecodeUnsupportedDepth(t *testing.T) {
	for _, depth := range []uint16{0, 4, 32, 64} {
		f := newTestFile(depth, gray(0, 1, 2, 3))
		_, err := Decode(bytes.NewReader(f.bytes()))
		if !errors.As(err, new(UnsupportedError)) {
			t.Errorf("depth %d: error = %v, want an UnsupportedError", depth, err)
		}
	}
}

func TestDecodeMalformed(t *testing.T) {
	valid := gray(0, 1, 2, 3)
	transMask := testChannel{bitmap: dibTransMask, data: valid.data}
	userMask := testChannel{bitmap: dibUserMask, data: valid.data}
	badChecksum := deflate(t, []byte{0, 1, 2, 3})
	badChecksum[len(badChecksum)-1] ^= 0xff
	rle := func(f *testFile) { f.comp = compressionRLE }
	lz77 := func(f *testFile) { f.comp = compressionLZ77 }

	tests := []struct {
		name  string
		file  testFile
		setup func(*testFile)
		want  string // substring of the error
	}{
		{"zero width", newTestFile(8, valid), func(f *testFile) { f.width = 0 }, "invalid image dimensions"},
		{"negative height", newTestFile(8, valid), func(f *testFile) { f.height = -1 }, "invalid image dimensions"},
		{"huge canvas", newTestFile(8, valid), func(f *testFile) { f.width, f.height = 1<<31-1, 1<<31-1 }, "too large"},
		{"too many pixels", newTestFile(8, valid), func(f *testFile) { f.width, f.height = 1<<16, 1<<16 }, "too large"},
		{"plane count", newTestFile(8, valid), func(f *testFile) { f.planes = 2 }, "invalid plane count"},
		{"no palette", newTestFile(8, valid), func(f *testFile) { f.palette = 0 }, "missing palette"},
		{"huge palette", newTestFile(8, valid), func(f *testFile) { f.palette = 1 << 27 }, "invalid palette size"},
		{"palette index", newTestFile(8, valid), func(f *testFile) { f.palette = 1 }, "palette index out of range"},
		{"huge layer", newTestFile(8, valid), func(f *testFile) {
			f.rect = [4]int32{0, 0, 5242880, 5242880}
			f.saved = f.rect
		}, "too large"},
		{"reversed saved rect", newTestFile(8, valid), func(f *testFile) { f.saved = [4]int32{2, 2, 0, 0} }, "invalid saved rectangle"},
		{"overflowing rect", newTestFile(8, valid), func(f *testFile) { f.rect = [4]int32{-1 << 31, 0, 1<<31 - 1, 2} }, "too large"},
		{"saved rect outside layer", newTestFile(8, valid), func(f *testFile) { f.saved = [4]int32{1, 0, 3, 2} }, "invalid saved rectangle"},
		{"empty saved rect", newTestFile(8, valid), func(f *testFile) { f.saved = [4]int32{} }, "no image data"},
		{"no channels", newTestFile(8), nil, "no image data"},
		{"only a mask", newTestFile(8, testChannel{bitmap: dibTransMask, data: valid.data}), nil, "no image data"},
		{"composite channel in 24-bit", newTestFile(24, valid), nil, "unexpected channel type"},
		{"composite channel in 48-bit", newTestFile(48, valid), nil, "unexpected channel type"},
		{"red channel in 8-bit", newTestFile(8, testChannel{channel: channelRed, data: valid.data}), nil, "unexpected channel type"},
		{"unknown channel", newTestFile(24, testChannel{channel: 9, data: valid.data}), nil, "unexpected channel type"},
		{"duplicate channel", newTestFile(8, valid, valid), nil, "duplicate channel"},
		{"missing channel", newTestFile(24, testChannel{channel: channelRed, data: valid.data}), nil, "missing channel"},
		{"mask with reversed rect", newTestFile(8, valid, userMask), func(f *testFile) {
			f.mask = f.rect
			f.savedMask = [4]int32{2, 2, 0, 0}
		}, "invalid saved rectangle"},
		{"duplicate user mask", newTestFile(8, valid, userMask, userMask), func(f *testFile) {
			f.mask = f.rect
			f.savedMask = f.saved
		}, "duplicate user mask"},
		{"layer position", newTestFile(8, valid), func(f *testFile) { f.rect = [4]int32{-1 << 31, 0, -1<<31 + 2, 2} }, "layer position out of range"},
		{"duplicate mask", newTestFile(8, valid, transMask, transMask), nil, "duplicate transparency mask"},
		{"mask length", newTestFile(8, valid, testChannel{bitmap: dibTransMask, data: []byte{1}}), nil, "wrong amount of channel data"},
		{"bilevel without row padding", newTestFile(1, gray(0, 0)), nil, "wrong amount of channel data"},
		{"bilevel palette index", newTestFile(1, gray(0x40, 0, 0, 0, 0, 0, 0, 0)), func(f *testFile) { f.palette = 1 }, "palette index out of range"},
		{"uncompressed length", newTestFile(8, gray(0, 1, 2)), nil, "wrong amount of channel data"},
		{"compressed length exceeds block", newTestFile(8, testChannel{data: valid.data, lenDiff: 100}), nil, "channel data exceeds block"},
		{"rle repeat overflow", newTestFile(8, gray(255, 1)), rle, "RLE run exceeds layer"},
		{"rle literal overflow", newTestFile(8, gray(5, 0, 1, 2, 3, 0)), rle, "RLE run exceeds layer"},
		{"rle literal past input", newTestFile(8, testChannel{data: []byte{4, 0, 1}, slack: 10}), rle, "RLE run exceeds channel data"},
		{"rle repeat past input", newTestFile(8, testChannel{data: []byte{132}, slack: 10}), rle, "RLE run exceeds channel data"},
		{"rle short", newTestFile(8, gray(130, 1)), rle, "wrong amount of channel data"},
		{"lz77 short", newTestFile(8, gray(deflate(t, []byte{0, 1})...)), lz77, "wrong amount of channel data"},
		{"lz77 excess", newTestFile(8, gray(deflate(t, []byte{0, 1, 2, 3, 0})...)), lz77, "wrong amount of channel data"},
		{"lz77 checksum", newTestFile(8, gray(badChecksum...)), lz77, zlib.ErrChecksum.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(&tt.file)
			}
			checkError(t, tt.file.bytes(), tt.want)
		})
	}
}

func checkError(t *testing.T, data []byte, want string) {
	t.Helper()
	img, err := Decode(bytes.NewReader(data))
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if errors.As(err, new(internalError)) {
		t.Fatal(err)
	}
	if img != nil {
		t.Fatal("image returned with an error")
	}
}

func TestDecodeMalformedBlocks(t *testing.T) {
	f := newTestFile(8, gray(0, 1, 2, 3))

	t.Run("short header", func(t *testing.T) {
		b := bytes.Clone(f.header())
		le.PutUint32(b[42:], 41)
		checkError(t, append(b, make([]byte, 64)...), "invalid length for general image attributes block")
	})
	t.Run("channel exceeds layer", func(t *testing.T) {
		b := f.bytes()
		i := bytes.LastIndex(b, blockMagic)
		le.PutUint32(b[i+6:], 1000)
		checkError(t, append(b, make([]byte, 2000)...), "data exceeds the enclosing block")
	})
	t.Run("huge block length", func(t *testing.T) {
		b := append(f.header(), f.block(brushBlock, 0, nil)...)
		le.PutUint32(b[len(b)-4:], 1<<32-1)
		if _, err := Decode(bytes.NewReader(b)); err != io.ErrUnexpectedEOF {
			t.Fatalf("error = %v, want %v", err, io.ErrUnexpectedEOF)
		}
	})
	t.Run("no layers", func(t *testing.T) {
		checkError(t, f.header(), "no image data")
	})
}

func TestDecodeTruncated(t *testing.T) {
	for _, comp := range []compression{compressionNone, compressionRLE, compressionLZ77} {
		f := newTestFile(8, gray(0, 1, 2, 3))
		f.comp = comp
		switch comp {
		case compressionRLE:
			f.channels[0].data = []byte{4, 0, 1, 2, 3}
		case compressionLZ77:
			f.channels[0].data = deflate(t, []byte{0, 1, 2, 3})
		}
		b := f.bytes()
		blockEnds := map[int]bool{
			len(f.header()):                       true,
			len(f.header()) + len(f.colorBlock()): true,
		}
		for n := range b {
			want := io.ErrUnexpectedEOF
			if blockEnds[n] {
				want = FormatError("no image data")
			}
			if _, err := Decode(bytes.NewReader(b[:n])); err != want {
				t.Errorf("compression %d, %d of %d bytes: error = %v, want %v", comp, n, len(b), err, want)
			}
		}
	}
}

func TestDecodeAllocation(t *testing.T) {
	palette := newTestFile(8, gray(0, 1, 2, 3))
	palette.palette = 1 << 27

	// The largest layer that is allowed, without the data to fill it.
	layer := newTestFile(48, testChannel{channel: channelRed, data: deflate(t, []byte{0})})
	layer.comp = compressionLZ77
	layer.rect = [4]int32{0, 0, 1 << 14, 1 << 14}
	layer.saved = layer.rect

	for name, f := range map[string]testFile{"palette": palette, "layer": layer} {
		t.Run(name, func(t *testing.T) {
			b := f.bytes()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			if _, err := Decode(bytes.NewReader(b)); err == nil {
				t.Error("expected an error")
			}
			runtime.ReadMemStats(&after)
			if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
				t.Errorf("allocated %d bytes for a %d byte file", n, len(b))
			}
		})
	}
}
