package psp

import (
	"math"
	"testing"
)

func TestBlendFuncs(t *testing.T) {
	level := func(v float64) [3]float64 { return [3]float64{v, v, v} }
	type test struct {
		mode    BlendMode
		b, s, w [3]float64
	}
	var tests []test
	for _, tt := range []struct {
		mode    BlendMode
		b, s, w float64
	}{
		{BlendNormal, 0.2, 0.6, 0.6},
		{BlendDissolve, 0.2, 0.6, 0.6},
		{BlendDarken, 0.2, 0.6, 0.2},
		{BlendLighten, 0.2, 0.6, 0.6},
		{BlendMultiply, 0.2, 0.6, 0.12},
		{BlendScreen, 0.2, 0.6, 0.68},
		{BlendOverlay, 0.2, 0.6, 0.24},
		{BlendOverlay, 0.6, 0.2, 0.36},
		{BlendHardLight, 0.2, 0.6, 0.36},
		{BlendHardLight, 0.6, 0.2, 0.24},
		{BlendSoftLight, 0.2, 0.5, 0.2},
		{BlendSoftLight, 0.6, 0.25, 0.48},
		{BlendSoftLight, 0.25, 1, 0.5},
		{BlendSoftLight, 0.64, 1, 0.8},
		{BlendSoftLight, 0.1, 1, 0.296},
		{BlendDifference, 0.2, 0.6, 0.4},
		{BlendDifference, 0.6, 0.2, 0.4},
		{BlendExclusion, 0.2, 0.6, 0.56},
		{BlendDodge, 0.2, 0.6, 0.5},
		{BlendDodge, 0.5, 0.6, 1},
		{BlendDodge, 0, 1, 0},
		{BlendDodge, 0.1, 1, 1},
		{BlendBurn, 0.8, 0.5, 0.6},
		{BlendBurn, 0.2, 0.5, 0},
		{BlendBurn, 1, 0, 1},
		{BlendBurn, 0.9, 0, 0},
	} {
		tests = append(tests, test{tt.mode, level(tt.b), level(tt.s), level(tt.w)})
	}

	// The backdrop has luminosity 0.44 and saturation 0.4. The source has
	// luminosity 0.3 and saturation 1.
	b, s := [3]float64{0.2, 0.6, 0.24}, [3]float64{1, 0, 0}
	lum := 0.3*0.2 + 0.59*0.6 + 0.11*0.24 // 0.4404
	tests = append(tests,
		// Red with saturation 0.4 has luminosity 0.12, so add lum-0.12.
		test{BlendHue, b, s, [3]float64{0.4 + lum - 0.12, lum - 0.12, lum - 0.12}},
		// (0, 1, 0.1) has luminosity 0.601. The minimum is then lum-0.601 = -0.1606,
		// so scale the distance to lum by lum/0.601.
		test{BlendSaturation, b, s, [3]float64{
			0,
			lum + 0.399*lum/0.601,
			lum - 0.501*lum/0.601,
		}},
		// Red moved to lum is (1.1404, 0.1404, 0.1404). The maximum is lum+0.7,
		// so scale the distance to lum by (1-lum)/0.7.
		test{BlendColor, b, s, [3]float64{
			1,
			lum - 0.3*(1-lum)/0.7,
			lum - 0.3*(1-lum)/0.7,
		}},
		test{BlendLuminosity, b, s, [3]float64{0.2 + 0.3 - lum, 0.6 + 0.3 - lum, 0.24 + 0.3 - lum}},
		// A gray source has no hue.
		test{BlendHue, b, level(0.7), level(lum)},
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
