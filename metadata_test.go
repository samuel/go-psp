package psp

import (
	"bytes"
	"image"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDecodeMetadata(t *testing.T) {
	date := func(sec int64) time.Time { return time.Unix(sec, 0).UTC() }
	raster := func(name string, r image.Rectangle, opacity uint8, blend BlendMode, visible bool) Layer {
		return Layer{Name: name, Type: LayerRaster, Bounds: r, Opacity: opacity, BlendMode: blend, Visible: visible}
	}
	tests := []struct {
		filename string
		want     Metadata
	}{
		{"left-corners.pspimage", Metadata{
			MajorVersion: 9, Width: 6, Height: 300, BitDepth: 24, Resolution: 200, ResolutionUnit: UnitInch,
			Creator: Creator{Created: date(0x46a055db), Modified: date(0x46a05fa9), App: AppPaintShopPro, AppVersion: "11.2.0.4"},
			Layers: []Layer{
				raster("BG", image.Rectangle{}, 255, BlendNormal, true),
				raster("Main Color", image.Rect(0, 0, 6, 50), 204, BlendNormal, true),
				raster("Corner", image.Rect(2, 2, 3, 3), 20, BlendNormal, false),
				raster("Inner Borders", image.Rect(1, 1, 6, 5), 179, BlendSoftLight, true),
				raster("Gradient", image.Rect(2, 2, 6, 39), 51, BlendSoftLight, true),
				raster("Gray Bottom", image.Rect(0, 50, 6, 300), 255, BlendNormal, true),
			},
		}},
		{"v13-rgba-lz77.pspimage", Metadata{
			MajorVersion: 13, Width: 80, Height: 80, BitDepth: 24, Resolution: 200, ResolutionUnit: UnitInch,
			Creator: Creator{Created: date(0x55df9f48), Modified: date(0x55df9f91), App: AppPaintShopPro, AppVersion: "18.0.0.4"},
			Layers:  []Layer{raster("Raster 1", image.Rect(9, 7, 70, 72), 255, BlendNormal, true)},
		}},
		{"v3-paletted-lz77.pspimage", Metadata{
			MajorVersion: 3, Width: 80, Height: 80, BitDepth: 8, Resolution: 72, ResolutionUnit: UnitInch,
			Creator: Creator{Modified: date(0x55dfa2a5)},
			Layers:  []Layer{raster("Background", image.Rect(0, 0, 80, 80), 255, BlendNormal, true)},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			got, err := DecodeMetadata(bytes.NewReader(readTestFile(t, tt.filename)))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, &tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, &tt.want)
			}
		})
	}
}

func TestDecodeMetadataAllFiles(t *testing.T) {
	files, err := filepath.Glob("testdata/*.psp*")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, "testdata/psp-converter/flag_brazil.psp", "testdata/psp-converter/message.psp")
	for _, filename := range files {
		name := strings.TrimPrefix(filepath.ToSlash(filename), "testdata/")
		t.Run(name, func(t *testing.T) {
			data := readTestFile(t, name)
			m, err := DecodeMetadata(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := DecodeConfig(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if m.Width != cfg.Width || m.Height != cfg.Height {
				t.Errorf("size = %dx%d, want %dx%d", m.Width, m.Height, cfg.Width, cfg.Height)
			}
			if m.Creator.Modified.IsZero() || m.Resolution < 28 || len(m.Layers) == 0 || m.Layers[0].Name == "" {
				t.Errorf("incomplete metadata: %+v", m)
			}
		})
	}
}

func TestDecodeMetadataCreator(t *testing.T) {
	field := func(id creatorFieldID, data ...byte) []byte { return extendedField(extendedDataID(id), data...) }
	all := slices.Concat(
		field(crtrFldTitle, []byte("Title\x00junk")...),
		field(crtrFldArtist, []byte("Artist")...),
		field(99, 1, 2, 3),
		field(crtrFldCpyrght, []byte("\xa9 2024")...),
		field(crtrFldDesc),
		field(crtrFldCrtDate, 1, 0, 0, 0),
		field(crtrFldModDate, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0),
		field(crtrFldAppID, 1, 0, 0, 0),
		field(crtrFldAppVer, 4, 0, 1, 8),
	)
	want := Creator{
		Title: "Title", Artist: "Artist", Copyright: "\xa9 2024",
		Created: time.Unix(1, 0).UTC(), Modified: time.Unix(math.MaxUint32, 0).UTC(),
		App: AppPaintShopPro, AppVersion: "8.1.0.4",
	}
	tests := []struct {
		name string
		data []byte
		want Creator
	}{
		{"all fields", all, want},
		{"malformed field", slices.Concat(field(crtrFldTitle, 'a'), []byte("not a valid field")), Creator{Title: "a"}},
		{"short values", slices.Concat(field(crtrFldCrtDate, 1), field(crtrFldAppVer), field(crtrFldArtist, 'b')), Creator{Artist: "b"}},
		{"empty", nil, Creator{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(8, gray(0, 1, 2, 3))
			block := f.block(creatorBlock, 0, tt.data)
			for _, data := range [][]byte{
				slices.Concat(f.header(), block, f.layerBank()),
				slices.Concat(f.header(), f.layerBank(), block),
			} {
				m, err := DecodeMetadata(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				if m.Creator != tt.want {
					t.Errorf("got %+v, want %+v", m.Creator, tt.want)
				}
				if len(m.Layers) != 1 {
					t.Errorf("got %d layers", len(m.Layers))
				}
			}
		})
	}
}

func TestDecodeMetadataLayers(t *testing.T) {
	named := func(name string, l testLayer) testLayer { l.name = name; return l }
	// describe returns the names of layers, with those of groups in parentheses.
	var describe func(layers []Layer) string
	describe = func(layers []Layer) string {
		var b strings.Builder
		for _, l := range layers {
			b.WriteString(l.Name)
			if l.Type == LayerGroup {
				b.WriteString("(" + describe(l.Layers) + ")")
			}
		}
		return b.String()
	}
	a, b, c := named("a", newTestLayer(-1, 0, 2, 2)), named("b", testLayer{typ: LayerVector}), named("c", testLayer{typ: 9})
	group := func(count uint32) testLayer { return named("g", newTestGroup(count)) }

	tests := []struct {
		name    string
		layers  []testLayer
		want    string
		wantErr string
	}{
		{"flat", []testLayer{a, b, c}, "abc", ""},
		{"group", []testLayer{a, group(2), b, c}, "ag(bc)", ""},
		{"nested", []testLayer{group(3), a, group(1), b, c, a}, "g(ag(b)c)a", ""},
		{"groups that end together", []testLayer{group(1), group(1), a, b}, "g(g(a))b", ""},
		{"empty group", []testLayer{group(0), a}, "g()a", ""},
		{"missing layers", []testLayer{a, group(2), a}, "", "layer group with missing layers"},
		{"missing layer count", []testLayer{{typ: LayerGroup}}, "", "missing layer count"},
		{"invalid position", []testLayer{newTestLayer(math.MaxInt32-1, 0, 1, 1)}, "", "layer position out of range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTestFile(4) // the pixels are not supported
			f.testLayer, f.more = tt.layers[0], tt.layers[1:]
			m, err := DecodeMetadata(bytes.NewReader(f.bytes()))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				if m != nil {
					t.Error("metadata returned with an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(m.Layers); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}

	t.Run("bounds", func(t *testing.T) {
		f := newTestFile(24)
		f.testLayer = a
		f.more = []testLayer{newTestMaskLayer(3, 4, 2, 1, 0, 0), b}
		m, err := DecodeMetadata(bytes.NewReader(f.bytes()))
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []image.Rectangle{image.Rect(-1, 0, 1, 2), image.Rect(3, 4, 5, 5), {}} {
			if got := m.Layers[i].Bounds; got != want {
				t.Errorf("layer %d: bounds = %v, want %v", i, got, want)
			}
		}
	})
	t.Run("no layers", func(t *testing.T) {
		f := newTestFile(24)
		if _, err := DecodeMetadata(bytes.NewReader(f.header())); err == nil {
			t.Error("no error")
		}
	})
}
