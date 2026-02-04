package psp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func FuzzDecode(f *testing.F) {
	// Seed the fuzzer with all test files that successfully decode
	files, err := filepath.Glob("../testdata/*.psp*")
	if err == nil {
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

	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return
		}
		_ = cfg

		img, err := Decode(bytes.NewReader(data))
		if err != nil {
			if img != nil {
				t.Fatal("img != nil on error")
			}
			return
		}
	})
}
