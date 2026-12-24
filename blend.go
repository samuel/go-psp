package psp

import "math"

// blendFunc combines a backdrop and a source color, with components from 0 to 1.
type blendFunc func(backdrop, source [3]float64) [3]float64

// The formulas are those of the W3C Compositing and Blending specification.
// Paint Shop Pro uses a different formula for at least soft light.
var blendFuncs = map[BlendMode]blendFunc{
	BlendNormal:     blendSource,
	BlendDarken:     separable(func(b, s float64) float64 { return min(b, s) }),
	BlendLighten:    separable(func(b, s float64) float64 { return max(b, s) }),
	BlendHue:        blendHueFunc,
	BlendSaturation: blendSaturationFunc,
	BlendColor:      blendColorFunc,
	BlendLuminosity: blendLuminosityFunc,
	BlendMultiply:   separable(multiply),
	BlendScreen:     separable(screen),
	// Dissolve depends on a random number generator that is not documented.
	BlendDissolve:   blendSource,
	BlendOverlay:    separable(func(b, s float64) float64 { return hardLight(s, b) }),
	BlendHardLight:  separable(hardLight),
	BlendSoftLight:  separable(softLight),
	BlendDifference: separable(func(b, s float64) float64 { return math.Abs(b - s) }),
	BlendDodge:      separable(dodge),
	BlendBurn:       separable(burn),
	BlendExclusion:  separable(func(b, s float64) float64 { return b + s - 2*b*s }),
	// How these differ from the modes above is not documented.
	BlendTrueHue:        blendHueFunc,
	BlendTrueSaturation: blendSaturationFunc,
	BlendTrueColor:      blendColorFunc,
	BlendTrueLightness:  blendLuminosityFunc,
}

func separable(f func(b, s float64) float64) blendFunc {
	return func(b, s [3]float64) [3]float64 {
		return [3]float64{f(b[0], s[0]), f(b[1], s[1]), f(b[2], s[2])}
	}
}

func blendSource(_, s [3]float64) [3]float64 {
	return s
}

func multiply(b, s float64) float64 {
	return b * s
}

func screen(b, s float64) float64 {
	return b + s - b*s
}

func hardLight(b, s float64) float64 {
	if s <= 0.5 {
		return multiply(b, 2*s)
	}
	return screen(b, 2*s-1)
}

func softLight(b, s float64) float64 {
	if s <= 0.5 {
		return b - (1-2*s)*b*(1-b)
	}
	d := math.Sqrt(b)
	if b <= 0.25 {
		d = ((16*b-12)*b + 4) * b
	}
	return b + (2*s-1)*(d-b)
}

func dodge(b, s float64) float64 {
	switch {
	case b <= 0:
		return 0
	case s >= 1:
		return 1
	}
	return min(1, b/(1-s))
}

func burn(b, s float64) float64 {
	switch {
	case b >= 1:
		return 1
	case s <= 0:
		return 0
	}
	return 1 - min(1, (1-b)/s)
}

func blendHueFunc(b, s [3]float64) [3]float64 {
	return setLuminosity(setSaturation(s, saturation(b)), luminosity(b))
}

func blendSaturationFunc(b, s [3]float64) [3]float64 {
	return setLuminosity(setSaturation(b, saturation(s)), luminosity(b))
}

func blendColorFunc(b, s [3]float64) [3]float64 {
	return setLuminosity(s, luminosity(b))
}

func blendLuminosityFunc(b, s [3]float64) [3]float64 {
	return setLuminosity(b, luminosity(s))
}

func luminosity(c [3]float64) float64 {
	return 0.3*c[0] + 0.59*c[1] + 0.11*c[2]
}

func setLuminosity(c [3]float64, lum float64) [3]float64 {
	diff := lum - luminosity(c)
	for i := range c {
		c[i] += diff
	}
	// Move components that are out of range toward the luminosity.
	low, high := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])
	if low < 0 {
		for i := range c {
			c[i] = lum + (c[i]-lum)*lum/(lum-low)
		}
	}
	if high > 1 {
		for i := range c {
			c[i] = lum + (c[i]-lum)*(1-lum)/(high-lum)
		}
	}
	return c
}

func saturation(c [3]float64) float64 {
	return max(c[0], c[1], c[2]) - min(c[0], c[1], c[2])
}

func setSaturation(c [3]float64, sat float64) [3]float64 {
	low, high := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])
	if high <= low {
		return [3]float64{}
	}
	for i := range c {
		c[i] = (c[i] - low) * sat / (high - low)
	}
	return c
}
