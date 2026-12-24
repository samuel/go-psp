package psp

import (
	"math"
	"testing"
)

func TestBlendFuncs(t *testing.T) {
	level := func(v float64) [3]float64 { return [3]float64{v, v, v} }
	type test struct {
		mode    blendMode
		b, s, w [3]float64
	}
	var tests []test
	for _, tt := range []struct {
		mode    blendMode
		b, s, w float64
	}{
		{blendNormal, 0.2, 0.6, 0.6},
		{blendDissolve, 0.2, 0.6, 0.6},
		{blendDarken, 0.2, 0.6, 0.2},
		{blendLighten, 0.2, 0.6, 0.6},
		{blendMultiply, 0.2, 0.6, 0.12},
		{blendScreen, 0.2, 0.6, 0.68},
		{blendOverlay, 0.2, 0.6, 0.24},
		{blendOverlay, 0.6, 0.2, 0.36},
		{blendHardLight, 0.2, 0.6, 0.36},
		{blendHardLight, 0.6, 0.2, 0.24},
		{blendSoftLight, 0.2, 0.5, 0.2},
		{blendSoftLight, 0.6, 0.25, 0.48},
		{blendSoftLight, 0.25, 1, 0.5},
		{blendSoftLight, 0.64, 1, 0.8},
		{blendSoftLight, 0.1, 1, 0.296},
		{blendDifference, 0.2, 0.6, 0.4},
		{blendDifference, 0.6, 0.2, 0.4},
		{blendExclusion, 0.2, 0.6, 0.56},
		{blendDodge, 0.2, 0.6, 0.5},
		{blendDodge, 0.5, 0.6, 1},
		{blendDodge, 0, 1, 0},
		{blendDodge, 0.1, 1, 1},
		{blendBurn, 0.8, 0.5, 0.6},
		{blendBurn, 0.2, 0.5, 0},
		{blendBurn, 1, 0, 1},
		{blendBurn, 0.9, 0, 0},
	} {
		tests = append(tests, test{tt.mode, level(tt.b), level(tt.s), level(tt.w)})
	}

	// The backdrop has luminosity 0.44 and saturation 0.4. The source has
	// luminosity 0.3 and saturation 1.
	b, s := [3]float64{0.2, 0.6, 0.24}, [3]float64{1, 0, 0}
	lum := 0.3*0.2 + 0.59*0.6 + 0.11*0.24 // 0.4404
	tests = append(tests,
		// Red with saturation 0.4 has luminosity 0.12, so add lum-0.12.
		test{blendHue, b, s, [3]float64{0.4 + lum - 0.12, lum - 0.12, lum - 0.12}},
		// (0, 1, 0.1) has luminosity 0.601. The minimum is then lum-0.601 = -0.1606,
		// so scale the distance to lum by lum/0.601.
		test{blendSaturation, b, s, [3]float64{
			0,
			lum + 0.399*lum/0.601,
			lum - 0.501*lum/0.601,
		}},
		// Red moved to lum is (1.1404, 0.1404, 0.1404). The maximum is lum+0.7,
		// so scale the distance to lum by (1-lum)/0.7.
		test{blendColor, b, s, [3]float64{
			1,
			lum - 0.3*(1-lum)/0.7,
			lum - 0.3*(1-lum)/0.7,
		}},
		test{blendLuminosity, b, s, [3]float64{0.2 + 0.3 - lum, 0.6 + 0.3 - lum, 0.24 + 0.3 - lum}},
		// A gray source has no hue.
		test{blendHue, b, level(0.7), level(lum)},
	)
	for _, tt := range tests {
		got := blendFuncs[tt.mode](tt.b, tt.s)
		for i := range got {
			if math.Abs(got[i]-tt.w[i]) > 1e-9 {
				t.Errorf("%s(%v, %v) = %v, want %v", tt.mode, tt.b, tt.s, got, tt.w)
				break
			}
		}
	}
}

func TestBlendFuncsRange(t *testing.T) {
	levels := []float64{0, 0.001, 0.25, 0.5, 0.75, 0.999, 1}
	for mode, f := range blendFuncs {
		for i := range len(levels) * len(levels) * len(levels) {
			n := len(levels)
			b := [3]float64{levels[i%n], levels[i/n%n], levels[i/n/n]}
			for j := range len(levels) {
				s := [3]float64{levels[j], levels[(i+j)%n], levels[(i/n+2*j)%n]}
				for _, v := range f(b, s) {
					if math.IsNaN(v) || v < -1e-9 || v > 1+1e-9 {
						t.Fatalf("%s(%v, %v) = %v", mode, b, s, f(b, s))
					}
				}
			}
		}
	}
}
