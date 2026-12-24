package psp

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Files that are not in this repository because their license does not allow it
// or is not known. The URLs and checksums are for a fixed version.
var externalTests = []struct {
	name   string
	url    string
	sum    string // SHA-256 of the download
	member string // file in the zip archive, if it is one
	bounds image.Rectangle
	layers bool // decoded from the layers instead of the composite
}{
	{
		name:   "vector",
		url:    "https://raw.githubusercontent.com/jimpudar/StackView/a26a8cf1683eb1fd192c85e51612e2a4fb058954/Cards/IconST.psp",
		sum:    "1d1f38d7795eb37ca5d85901feb095151c3ab6d98445ba6d0ddeeb90be8fb114",
		bounds: image.Rect(0, 0, 73, 85),
	},
	{
		name:   "vector and raster",
		url:    "https://media.githubusercontent.com/media/jimpudar/StackView/a26a8cf1683eb1fd192c85e51612e2a4fb058954/working%20files/GreenButton.pspimage",
		sum:    "c2146e6a91373e2baba83bd72b98ed081aa22db7be10dc4b728ad2ddfca28fae",
		bounds: image.Rect(0, 0, 55, 51),
	},
	{
		name:   "mask layer",
		url:    "https://gitlab.gnome.org/-/project/1848/uploads/0f1011eb60456bd38bb49658228e2658/logo.pspimage",
		sum:    "6887329eccd6ee46b890f49ffa791058d949750ba6a7e9dbaef5db9c21e74a98",
		bounds: image.Rect(0, 0, 725, 180),
	},
	{
		name:   "vector text",
		url:    "https://github.com/tannerhelland/PhotoDemon/files/8742407/psp810-vector-text.zip",
		sum:    "8886c50d52bc072ffc8c7046cc177db97dec0dc25b7c4c266bad7c3cf0ac658b",
		member: "psp810-vector-text.pspimage",
		bounds: image.Rect(0, 0, 400, 300),
	},
	{
		name:   "transparent layers",
		url:    "https://media.githubusercontent.com/media/JanetGilbert/EasterEgg/01d90b12e13d62523bbe990d51ad45db64ac2e13/Source_Assets/egg_smaller.pspimage",
		sum:    "7dc95fc4a14dfd5a8381270a96a0c4f28de771a5647e989129cd6085fe0719d9",
		bounds: image.Rect(0, 0, 267, 350),
		layers: true,
	},
	{
		name:   "transparent layers 2",
		url:    "https://media.githubusercontent.com/media/JanetGilbert/EasterEgg/01d90b12e13d62523bbe990d51ad45db64ac2e13/Source_Assets/small_plain_egg.pspimage",
		sum:    "9679cdb7a2f4b973d83afd0736f0ac98cc48f5d4279f4dea36232f3c9adb13b5",
		bounds: image.Rect(0, 0, 276, 377),
		layers: true,
	},
}

func TestExternal(t *testing.T) {
	if os.Getenv("PSP_EXTERNAL_TESTS") == "" {
		t.Skip("set PSP_EXTERNAL_TESTS to download and test external files")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "go-psp-testdata")
	if err := os.MkdirAll(cache, 0755); err != nil {
		t.Fatal(err)
	}

	for _, tt := range externalTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, err := download(filepath.Join(cache, tt.sum), tt.url, tt.sum)
			if err != nil {
				t.Fatal(err)
			}
			if tt.member != "" {
				data = unzip(t, data, tt.member)
			}
			img, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			checkConfig(t, data, img)
			if img.Bounds() != tt.bounds {
				t.Fatalf("bounds = %v, want %v", img.Bounds(), tt.bounds)
			}
			compareComposite(t, data, img.(*image.NRGBA), nil)

			d := newDecoder(bytes.NewReader(data))
			err = catchUnsupported(func() { d.combineLayers(&compositor{bounds: d.bounds()}) })
			if layers := err == nil; layers != tt.layers {
				t.Errorf("decoded from the layers = %v, want %v", layers, tt.layers)
			}
		})
	}
}

// download returns the contents of a URL, which are cached in a file if they
// have the expected SHA-256 checksum.
func download(filename, url, sum string) ([]byte, error) {
	check := func(data []byte) error {
		if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
			return fmt.Errorf("checksum of %s is %x, want %s", url, got, sum)
		}
		return nil
	}
	if data, err := os.ReadFile(filename); err == nil && check(data) == nil {
		return data, nil
	}

	client := http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // only read from
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<24))
	if err != nil {
		return nil, err
	}
	if err := check(data); err != nil {
		return nil, err
	}
	return data, os.WriteFile(filename, data, 0644)
}

func unzip(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // only read from
	data, err = io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
