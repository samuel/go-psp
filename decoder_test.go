package psp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const palettedSum = "408ec613e7f65b6f1b274d6cf4e74487fb1e64ac541a26ea07568b5cb1578c95"

var decodeTests = []struct {
	filename string
	bounds   image.Rectangle
	typ      string
	sum      string // SHA-256 of the pixel data
}{
	{"left-corners.pspimage", image.Rect(0, 0, 6, 300), "NRGBA", "ed262c0483e4405cd3a52d777b1aca2a474ede9888951c2d916b94929788dfc0"},
	{"v10a-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v10b-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v12-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-bw-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", "b455a415238611407bf9815829b055e90200b8aa35fda2da9ee968dc49229c38"},
	{"v13-gray16-lz77.pspimage", image.Rect(0, 0, 80, 80), "Gray16", "b020cf45d1126a319a2cfed003d58af0a947d4460f68de4df4614e1fcc1f96c9"},
	{"v13-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-paletted-none.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-paletted-rle.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-rgb-lz77.pspimage", image.Rect(0, 0, 80, 80), "NRGBA", "c280f639d124ea5b5978854ec5e36ed44a938234487eff7a1e8c9372b4bbd2b1"},
	{"v13-rgb16-lz77.pspimage", image.Rect(0, 0, 80, 80), "NRGBA64", "c504026bf06d3eaff4fd83bf6898bafce8fcad73506576f5ecdc687bd981f7ab"},
	{"v13-rgba-lz77.pspimage", image.Rect(0, 0, 80, 80), "NRGBA", "1c9d43638ee534bf4399d3ca3946aafdc08af071b78e0145da8b7ce2fbac7771"},
	{"v3-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v4-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v5-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v6-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v7-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v8-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v9-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
}

func readTestFile(t *testing.T, filename string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filename))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// pixels returns the type name and pixel data of an image.
func pixels(t *testing.T, img image.Image) (string, []byte) {
	t.Helper()
	switch img := img.(type) {
	case *image.Paletted:
		return "Paletted", img.Pix
	case *image.Gray:
		return "Gray", img.Pix
	case *image.Gray16:
		return "Gray16", img.Pix
	case *image.NRGBA:
		return "NRGBA", img.Pix
	case *image.NRGBA64:
		return "NRGBA64", img.Pix
	}
	t.Fatalf("unexpected image type %T", img)
	return "", nil
}

func TestDecode(t *testing.T) {
	saveOutput := os.Getenv("TEST_SAVE_OUTPUT") != ""
	if saveOutput {
		if err := os.MkdirAll("testout", 0755); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range decodeTests {
		t.Run(tt.filename, func(t *testing.T) {
			data := readTestFile(t, tt.filename)
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if img.Bounds() != tt.bounds {
				t.Errorf("bounds = %v, want %v", img.Bounds(), tt.bounds)
			}
			typ, pix := pixels(t, img)
			if typ != tt.typ {
				t.Errorf("type = %s, want %s", typ, tt.typ)
			}
			if sum := sha256.Sum256(pix); hex.EncodeToString(sum[:]) != tt.sum {
				t.Errorf("checksum = %x, want %s", sum, tt.sum)
			}

			if saveOutput {
				var buf bytes.Buffer
				if err := png.Encode(&buf, img); err != nil {
					t.Fatal(err)
				}
				outName := strings.TrimSuffix(tt.filename, filepath.Ext(tt.filename)) + ".png"
				if err := os.WriteFile(filepath.Join("testout", outName), buf.Bytes(), 0644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// checkConfig verifies that DecodeConfig agrees with the decoded image.
func checkConfig(t *testing.T, data []byte, img image.Image) {
	t.Helper()
	cfg, err := DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if want := image.Rect(0, 0, cfg.Width, cfg.Height); img.Bounds() != want {
		t.Errorf("bounds = %v, config has %v", img.Bounds(), want)
	}
	if !reflect.DeepEqual(cfg.ColorModel, img.ColorModel()) {
		t.Errorf("color model of config does not match %T", img)
	}
}

func TestDecodeConfigSkipsChannels(t *testing.T) {
	f := newTestFile(8, gray(1, 2, 3)) // not valid LZ77 data
	f.comp = compressionLZ77
	cfg, err := DecodeConfig(bytes.NewReader(f.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := cfg.ColorModel.(color.Palette); !ok || len(p) != f.palette {
		t.Errorf("color model = %v, want a palette of %d colors", cfg.ColorModel, f.palette)
	}
}

func TestDecodeConfigMalformed(t *testing.T) {
	noPalette := newTestFile(8, gray(0, 1, 2, 3))
	noPalette.palette = 0
	noImage := newTestFile(8)
	vector := newTestFile(8)
	vector.typ = LayerVector
	for name, f := range map[string]testFile{"no palette": noPalette, "no image": noImage, "vector layer": vector} {
		if _, err := DecodeConfig(bytes.NewReader(f.bytes())); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestDecodeIgnoresMetadata(t *testing.T) {
	f := newTestFile(8, gray(0, 1, 2, 3))
	data := f.header()
	for _, id := range []blockID{creatorBlock, extendedDataBlock, brushBlock, 1000} {
		data = append(data, f.block(id, 0, []byte("not a valid block"))...)
	}
	data = append(data, f.colorBlock()...)
	data = append(data, f.layerBank()...)
	img, err := Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, pix := pixels(t, img); !bytes.Equal(pix, []byte{0, 1, 2, 3}) {
		t.Errorf("pixels = %v", pix)
	}
}
