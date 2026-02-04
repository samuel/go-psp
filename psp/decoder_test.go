package psp

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecode(t *testing.T) {
	files, err := filepath.Glob("../testdata/*.psp*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no test files found")
	}

	saveOutput := os.Getenv("TEST_SAVE_OUTPUT") != ""
	if saveOutput {
		if err := os.MkdirAll("../testout", 0755); err != nil {
			t.Fatal(err)
		}
	}

	for _, filename := range files {
		t.Run(filepath.Base(filename), func(t *testing.T) {
			f, err := os.Open(filename)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			img, err := Decode(f)
			if err != nil {
				t.Fatal(err)
			}

			if saveOutput {
				base := filepath.Base(filename)
				outName := strings.TrimSuffix(base, filepath.Ext(base)) + ".png"
				outPath := filepath.Join("../testout", outName)
				outFile, err := os.Create(outPath)
				if err != nil {
					t.Fatal(err)
				}
				defer outFile.Close()
				if err := png.Encode(outFile, img); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDecodeConfig(t *testing.T) {
	files, err := filepath.Glob("../testdata/*.psp*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no test files found")
	}

	for _, filename := range files {
		t.Run(filepath.Base(filename), func(t *testing.T) {
			f, err := os.Open(filename)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			_, err = DecodeConfig(f)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
