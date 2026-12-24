Paint Shop Pro (PSP) Image Format Decoder For Go
================================================

    import _ "samuelks.com/psp" // registers the format with the image package

Supported files:

- Major version 3 and later
- 1-bit and 8-bit paletted, 8-bit and 16-bit grayscale, 24-bit and 48-bit color
- Uncompressed, RLE and LZ77 compression
- Transparency masks

Only the first raster layer that has pixels is decoded. 4-bit images are not supported.
