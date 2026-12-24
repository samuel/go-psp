package psp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const palettedSum = "2ac2ddb69386bc5053b7923d35ba26cac77ff448616b1639c120a8e762e465eb"

var decodeTests = []struct {
	filename string
	bounds   image.Rectangle
	typ      string
	sum      string // SHA-256 of the pixel data, empty if the output is incomplete
}{
	// TODO: only the first layer is returned
	{"left-corners.pspimage", image.Rect(0, 0, 6, 50), "NRGBA", ""},
	{"v10a-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v10b-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v12-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-bw-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", "891a8981450970a3f2098661eeea749dd1e462c75764cca1efa304cad7b1152a"},
	{"v13-gray16-lz77.pspimage", image.Rect(0, 0, 80, 80), "Gray16", "2c03bc6b560841d8583baedcf520518e1fabf33088c465179b75b9216137b93d"},
	{"v13-paletted-lz77.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-paletted-none.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-paletted-rle.pspimage", image.Rect(0, 0, 80, 80), "Paletted", palettedSum},
	{"v13-rgb-lz77.pspimage", image.Rect(0, 0, 80, 80), "NRGBA", "6a87edcd66a1d99253d380be8ee7c4ace1558deee537defca7a9b8bca77ef629"},
	{"v13-rgb16-lz77.pspimage", image.Rect(0, 0, 80, 80), "NRGBA64", "bf58fda12ada76e71205ea39767c2ba814ecbb35ecdd4d6469f21454eeb27d69"},
	{"v13-rgba-lz77.pspimage", image.Rect(9, 7, 70, 72), "NRGBA", "9e1aa21bf91aba2ebe43c897737ce1976b80de92b911519b5eb70c29effe4446"},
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
			if img.Bounds() != tt.bounds {
				t.Errorf("bounds = %v, want %v", img.Bounds(), tt.bounds)
			}
			typ, pix := pixels(t, img)
			if typ != tt.typ {
				t.Errorf("type = %s, want %s", typ, tt.typ)
			}
			if sum := sha256.Sum256(pix); tt.sum != "" && hex.EncodeToString(sum[:]) != tt.sum {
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

func TestDecodeConfig(t *testing.T) {
	for _, tt := range decodeTests {
		t.Run(tt.filename, func(t *testing.T) {
			data := readTestFile(t, tt.filename)
			if _, err := DecodeConfig(bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
