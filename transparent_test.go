package psp

import (
	"bytes"
	"image/color"
	"slices"
	"testing"
)

func extendedField(id extendedDataID, data ...byte) []byte {
	b := le.AppendUint16(bytes.Clone(fieldMagic), uint16(id))
	b = le.AppendUint32(b, uint32(len(data)))
	return append(b, data...)
}

func TestDecodeTransparentIndex(t *testing.T) {
	grid := extendedField(xDataGrid, make([]byte, 14)...)
	index := func(i uint16) []byte { return extendedField(xDataTrnsIndex, le.AppendUint16(nil, i)...) }
	truncated := index(2)
	truncated = truncated[:len(truncated)-1]

	tests := []struct {
		name  string
		depth uint16
		data  []byte // extended data block
		want  int    // transparent index, -1 if there is none
	}{
		{"index", 8, index(2), 2},
		{"first color", 8, index(0), 0},
		{"last color", 8, index(3), 3},
		{"after other field", 8, slices.Concat(grid, index(2)), 2},
		{"before other field", 8, slices.Concat(index(2), grid), 2},
		{"longer field", 8, slices.Concat(extendedField(xDataTrnsIndex, 2, 0, 9, 9), grid), 2},
		{"before malformed field", 8, slices.Concat(index(2), []byte("not a valid field")), 2},
		{"1-bit", 1, index(1), 1},
		{"v3", 8, index(2), 2},

		{"only other field", 8, grid, -1},
		{"outside palette", 8, index(4), -1},
		{"maximum index", 8, index(0xffff), -1},
		{"short field", 8, extendedField(xDataTrnsIndex, 2), -1},
		{"truncated field", 8, truncated, -1},
		{"after malformed field", 8, slices.Concat([]byte("not a valid field"), index(2)), -1},
		{"empty", 8, nil, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(tt.depth, gray(0, 1, 2, 3))
			want := []byte{0, 1, 2, 3}
			if tt.depth == 1 {
				f = newTestFile(1, gray(0x40, 0, 0, 0, 0x80, 0, 0, 0))
				want = []byte{0, 1, 1, 0}
			}
			if tt.name == "v3" {
				f.version = 3
			}
			ext := f.block(extendedDataBlock, 0, tt.data)
			// The extended data can be on either side of the palette.
			for _, blocks := range [][]byte{
				slices.Concat(ext, f.colorBlock()),
				slices.Concat(f.colorBlock(), ext),
			} {
				data := slices.Concat(f.header(), blocks, f.layerBank())
				img, err := Decode(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				checkConfig(t, data, img)
				if typ, pix := pixels(t, img); typ != "Paletted" || !bytes.Equal(pix, want) {
					t.Errorf("got %s %v, want Paletted %v", typ, pix, want)
				}
				for i, c := range img.ColorModel().(color.Palette) {
					v := byte(i)
					wantColor := color.NRGBA{R: v, G: v, B: v, A: 255}
					if i == tt.want {
						wantColor.A = 0
					}
					// Converting a transparent NRGBA color keeps its components.
					if got := color.NRGBAModel.Convert(c); got != wantColor {
						t.Errorf("color %d = %v, want %v", i, got, wantColor)
					}
				}
			}
		})
	}
}

func TestDecodeTransparentIndexLayers(t *testing.T) {
	mask := testChannel{bitmap: dibTransMask, data: []byte{100, 101, 102, 103}}
	setGray := func(f *testFile) { f.grayscale = true }
	tests := []struct {
		name     string
		channels []testChannel
		setup    func(*testFile)
		typ      string
		want     []byte
	}{
		{"mask", []testChannel{gray(0, 1, 2, 3), mask}, nil, "NRGBA",
			[]byte{0, 0, 0, 100, 1, 1, 1, 101, 2, 2, 2, 0, 3, 3, 3, 103}},
		{"over another layer", []testChannel{gray(3, 3, 3, 3)}, func(f *testFile) {
			f.more = []testLayer{newTestLayer(0, 0, 2, 2, gray(0, 1, 2, 2))}
		}, "NRGBA", []byte{0, 0, 0, 255, 1, 1, 1, 255, 3, 3, 3, 255, 3, 3, 3, 255}},
		{"grayscale", []testChannel{gray(0, 1, 2, 3)}, setGray, "Gray", []byte{0, 1, 2, 3}},
		{"grayscale mask", []testChannel{gray(0, 1, 2, 3), mask}, setGray, "NRGBA",
			[]byte{0, 0, 0, 100, 1, 1, 1, 101, 2, 2, 2, 102, 3, 3, 3, 103}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(8, tt.channels...)
			if tt.setup != nil {
				tt.setup(&f)
			}
			ext := f.block(extendedDataBlock, 0, extendedField(xDataTrnsIndex, 2, 0))
			data := slices.Concat(f.header(), ext, f.colorBlock(), f.layerBank())
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if typ, pix := pixels(t, img); typ != tt.typ || !bytes.Equal(pix, tt.want) {
				t.Errorf("got %s %v, want %s %v", typ, pix, tt.typ, tt.want)
			}
		})
	}
}
