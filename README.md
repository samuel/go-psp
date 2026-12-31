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

`psp.DecodeMetadata` returns the resolution, the title, artist, dates and other creator data, and the
layers with their names, positions, opacity, blend modes and groups. It does not decode pixels, so it also
works for files with a bit depth that is not supported.

Supported files:

- Major version 3 and later
- 1-bit and 8-bit paletted, 8-bit and 16-bit grayscale, 24-bit and 48-bit color
- Uncompressed, RLE and LZ77 compression
- Raster layers with offsets, opacity, transparency masks, user masks and blend modes
- Layer groups and mask layers

Visible layers are combined into one image. A file with one opaque layer that covers the canvas keeps
its native type, such as `*image.Paletted`. The transparent color of a paletted image, if it has one, has
an alpha of 0 in the palette. Other files decode to `*image.NRGBA`, or `*image.NRGBA64`
if they have 16 bits per component.

Files with layers that are not supported decode to the composite image that Paint Shop Pro embeds in the
file, if it has the size and bit depth of the image. The layers that need it are unknown layer types,
visible vector or adjustment layers, and layers with a user mask that does not cover them. A lossless composite is preferred, but files from Paint Shop Pro 7 often have only a JPEG one. The
composite may not store transparency, in which case transparent areas are white. Without a usable
composite these files return an error.

Limitations:

- 4-bit images return an error.
- Blend modes use the W3C formulas. Soft light differs from Paint Shop Pro by up to 13 of 255 levels
  in the one sample available. The hue, saturation, color and luminosity modes are approximations.
- The layers in a group are combined with each other before the group is blended with the layers below
  it. This may differ from Paint Shop Pro if a layer in a group has a blend mode other than normal.
- Dissolve is treated as normal, and blend ranges are ignored.
- Images and layers are limited to 65536 pixels on a side and 2^28 pixels in total.

Tests
-----

Some test files can not be included in this repository because of their license. To download them and run
the tests that use them:

```sh
PSP_EXTERNAL_TESTS=1 go test -run TestExternal .
```

The files are kept in the user cache directory.

The files in `testdata/psp-converter` are from [psp-converter](https://github.com/waruyama/psp-converter),
under the MIT license in that directory.

License
-------

MIT. See [LICENSE](LICENSE).
