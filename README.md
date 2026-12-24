Paint Shop Pro (PSP) Image Format Decoder For Go
================================================

Import the package to register the format with the standard `image` package:

```go
import (
	"image"

	_ "samuelks.com/psp"
)

img, format, err := image.Decode(r) // format is "psp"
```

Or call `psp.Decode` and `psp.DecodeConfig` directly. A small file can declare a very large canvas, so
check the dimensions of untrusted files with `DecodeConfig` before decoding them.

Supported files:

- Major version 3 and later
- 1-bit and 8-bit paletted, 8-bit and 16-bit grayscale, 24-bit and 48-bit color
- Uncompressed, RLE and LZ77 compression
- Raster layers with offsets, opacity, transparency masks, user masks and blend modes

Visible layers are combined into one image. A file with one opaque layer that covers the canvas keeps
its native type, such as `*image.Paletted`. Other files decode to `*image.NRGBA`, or `*image.NRGBA64`
if they have 16 bits per component.

Limitations:

- 4-bit images, layer groups, unknown layer types, and visible vector, adjustment or mask layers
  return an error.
- User masks that do not cover their layer return an error.
- Blend modes use the W3C formulas. Soft light differs from Paint Shop Pro by up to 13 of 255 levels
  in the one sample available. The hue, saturation, color and luminosity modes are approximations.
- Dissolve is treated as normal, and blend ranges are ignored.
- Images and layers are limited to 65536 pixels on a side and 2^28 pixels in total.
