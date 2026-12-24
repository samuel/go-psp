package psp

import (
	"bytes"
	"errors"
	"image"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func FuzzDecode(f *testing.F) {
	// Seed the fuzzer with all test files that successfully decode
	files, err := filepath.Glob("testdata/*.psp*")
	if err == nil {
		files = append(files, "testdata/psp-converter/message.psp")
		for _, filename := range files {
			data, err := os.ReadFile(filename)
			if err != nil {
				continue
			}
			// Only add as seed if it decodes successfully
			if _, err := Decode(bytes.NewReader(data)); err == nil {
				f.Add(data)
			}
		}
	}

	for _, filename := range []string{"left-corners.pspimage", "v13-rgba-lz77.pspimage"} {
		data, err := os.ReadFile(filepath.Join("testdata", filename))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(withVectorLayer(f, data)) // decodes to the embedded composite
	}

	transparent := newTestFile(8, gray(0, 1, 2, 3))
	f.Add(slices.Concat(transparent.header(),
		transparent.block(extendedDataBlock, 0, extendedField(xDataTrnsIndex, 2, 0)),
		transparent.colorBlock(), transparent.layerBank()))

	groups := newTestFile(8)
	groups.testLayer = newTestLayer(0, 0, 2, 2, gray(0, 1, 2, 3))
	groups.more = []testLayer{
		newTestGroup(2), newTestLayer(0, 0, 2, 1, gray(1, 2)),
		newTestGroup(2), newTestLayer(1, 1, 1, 1, gray(3)), newTestMaskLayer(0, 0, 2, 2, 0, 50, 100, 255),
	}
	f.Add(groups.bytes())

	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := DecodeMetadata(bytes.NewReader(data)); errors.As(err, new(internalError)) {
			t.Fatal(err)
		}
		cfg, err := DecodeConfig(bytes.NewReader(data))
		if err != nil {
			if errors.As(err, new(internalError)) {
				t.Fatal(err)
			}
			return
		}
		// The canvas is allocated even if the file has little data, so avoid
		// running out of memory with parallel workers.
		if cfg.Width*cfg.Height > 1<<22 {
			return
		}

		img, err := Decode(bytes.NewReader(data))
		if err != nil {
			if errors.As(err, new(internalError)) {
				t.Fatal(err)
			}
			if img != nil {
				t.Fatal("img != nil on error")
			}
			return
		}
		if img == nil {
			t.Fatal("img == nil without an error")
		}
		if want := image.Rect(0, 0, cfg.Width, cfg.Height); img.Bounds() != want {
			t.Fatalf("bounds = %v, config has %v", img.Bounds(), want)
		}
		if !reflect.DeepEqual(cfg.ColorModel, img.ColorModel()) {
			t.Fatalf("color model of config does not match %T", img)
		}
		// Sample the pixels, since visiting all of them is slow for large images.
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y += 1 + b.Dy()/64 {
			for x := b.Min.X; x < b.Max.X; x += 1 + b.Dx()/64 {
				img.At(x, y)
			}
		}
	})
}
