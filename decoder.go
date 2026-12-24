// Package psp implements a Paint Shop Pro image decoder.
package psp

// https://github.com/GNOME/gimp/blob/2275d4b257e9de36f1ac749e591378e58b348754/plug-ins/common/file-psp.c

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"runtime"
	"slices"
)

var (
	fileMagic  = []byte("Paint Shop Pro Image File\n\x1a\x00\x00\x00\x00\x00")
	blockMagic = []byte("~BK\x00")
	fieldMagic = []byte("~FL\x00")
)

// Limits on the size of the canvas and of each layer.
const (
	maxDimension = 1 << 16
	maxPixels    = 1 << 28
)

type decoder struct {
	r            *bufio.Reader
	pos          int64 // offset of the next byte to read
	end          int64 // end of the current block
	versionMajor uint16
	width        int
	height       int
	comp         compression
	bitDepth     uint16
	resolution   float64
	unit         ResolutionUnit
	grayscale    bool
	palette      color.Palette
	transparent  int  // palette index of the transparent color, -1 if there is none
	configOnly   bool // skip channel data
	tmpBuf       []byte

	// Contents of the composite image bank, nil if there is none.
	compositeBank []byte
}

type blockHeader struct {
	id      blockID
	dataLen uint32
	initLen uint32 // only in major version 3
}

type layer struct {
	name               string
	typ                LayerType
	rect               image.Rectangle
	savedRect          image.Rectangle
	opacity            byte
	blend              BlendMode
	visible            bool
	maskRectangle      image.Rectangle
	savedMaskRectangle image.Rectangle
	maskDisabled       bool
	invertMaskOnBlend  bool
}

// A FormatError reports that the input is not a valid PSP file.
type FormatError string

func (e FormatError) Error() string {
	return "psp: invalid format: " + string(e)
}

// An UnsupportedError reports that the variant of the PSP file is not supported.
type UnsupportedError string

func (e UnsupportedError) Error() string {
	return "psp: unsupported variant: " + string(e)
}

// internalError wraps a runtime error caused by a bug in the decoder.
type internalError struct {
	err error
}

func (e internalError) Error() string {
	return "psp: internal error: " + e.err.Error()
}

func (e internalError) Unwrap() error {
	return e.err
}

func init() {
	image.RegisterFormat("psp", string(fileMagic), Decode, DecodeConfig)
}

// Decode reads a PSP image from r and returns it as an image.Image.
// The type of Image returned depends on the PSP contents.
//
// Images and layers larger than 65536 pixels on a side or 2^28 pixels in total
// are rejected. A small file can still result in an image of that size, so use
// DecodeConfig to check the dimensions of untrusted files.
//
// Visible raster layers, layer groups and mask layers are combined into one
// image. If a layer is not supported, such as a visible vector layer, the result
// is the composite image that is embedded in the file. Transparent areas may be white in it, and it may
// have JPEG artifacts. An UnsupportedError is returned if there is no full-size
// composite.
func Decode(r io.Reader) (img image.Image, err error) {
	defer catchErrors(&err)
	d := newDecoder(r)
	return d.decodeLayers().image(), nil
}

// DecodeConfig returns the color model and dimensions of a PSP image
// without decoding the entire image. The color model of 1-bit, 8-bit and 16-bit
// images depends on their layers, so for those most of r is read.
func DecodeConfig(r io.Reader) (config image.Config, err error) {
	defer catchErrors(&err)
	d := newDecoder(r)
	d.configOnly = true
	return image.Config{
		ColorModel: d.colorModel(),
		Width:      d.width,
		Height:     d.height,
	}, nil
}

// catchErrors converts a panic into an error. It can not catch running out of
// memory, so sizes must be validated before allocating.
func catchErrors(err *error) {
	r := recover()
	if r == nil {
		return
	}
	e, ok := r.(error)
	if !ok {
		panic(r)
	}
	if re, ok := e.(runtime.Error); ok {
		e = internalError{err: re}
	} else if errors.Is(e, io.EOF) {
		e = io.ErrUnexpectedEOF
	}
	*err = e
}

// newDecoder reads the header of an image and checks that its pixels can be
// decoded.
func newDecoder(r io.Reader) *decoder {
	d := newHeaderDecoder(r)
	d.checkFormat()
	return d
}

// newHeaderDecoder reads the header of an image.
func newHeaderDecoder(r io.Reader) *decoder {
	d := &decoder{
		r:           bufio.NewReader(r),
		end:         math.MaxInt64,
		transparent: -1,
		tmpBuf:      make([]byte, 64),
	}
	d.readHeader()
	return d
}

func (d *decoder) error(err error) {
	panic(err)
}

func (d *decoder) readHeader() {
	d.read(d.tmpBuf[:36])
	if !bytes.Equal(d.tmpBuf[:32], fileMagic) {
		d.error(FormatError("not a PSP file"))
	}
	d.versionMajor = binary.LittleEndian.Uint16(d.tmpBuf[32:34])
	if d.versionMajor < 3 {
		d.error(UnsupportedError("only major versions >= 3 are supported"))
	}

	d.readBlock(d.readImageBlock)
}

func (d *decoder) readImageBlock(bh *blockHeader) {
	if bh.id != imageBlock {
		d.error(FormatError("missing general image attributes block"))
	}
	minLen := uint32(38)
	if d.versionMajor >= 4 {
		minLen += 4
	}
	if bh.dataLen < minLen {
		d.error(FormatError("invalid length for general image attributes block"))
	}
	if d.versionMajor >= 4 {
		d.readUint32() // chunk length
	}
	buf := d.tmpBuf[:38]
	d.read(buf)
	d.width = int(int32(binary.LittleEndian.Uint32(buf[0:4])))
	d.height = int(int32(binary.LittleEndian.Uint32(buf[4:8])))
	d.resolution = math.Float64frombits(binary.LittleEndian.Uint64(buf[8:16]))
	d.unit = ResolutionUnit(buf[16])
	d.comp = compression(binary.LittleEndian.Uint16(buf[17:19]))
	d.bitDepth = binary.LittleEndian.Uint16(buf[19:21])
	planeCount := binary.LittleEndian.Uint16(buf[21:23])
	// buf[23:27] is the number of colors
	d.grayscale = buf[27] == 1
	// buf[28:38] is the total image size, active layer and layer count

	d.checkSize(int64(d.width), int64(d.height))
	if planeCount != 1 {
		d.error(FormatError(fmt.Sprintf("invalid plane count %d", planeCount)))
	}
}

// checkFormat verifies that the compression and the pixel format are supported.
func (d *decoder) checkFormat() {
	switch d.comp {
	case compressionNone, compressionRLE, compressionLZ77:
	default:
		d.error(UnsupportedError(fmt.Sprintf("unsupported compression (%04x)", d.comp)))
	}
	switch d.bitDepth {
	case 8, 16:
	case 1, 24, 48:
		if d.grayscale {
			d.error(UnsupportedError(fmt.Sprintf("unsupported bit depth %d for grayscale image", d.bitDepth)))
		}
	default:
		d.error(UnsupportedError(fmt.Sprintf("unsupported bit depth %d", d.bitDepth)))
	}
}

func (d *decoder) bounds() image.Rectangle {
	return image.Rect(0, 0, d.width, d.height)
}

// wide reports whether pixels have 16 bits per component.
func (d *decoder) wide() bool {
	return d.bitDepth == 16 || d.bitDepth == 48
}

// colorModel returns the color model of the image that Decode returns.
func (d *decoder) colorModel() color.Model {
	composited := color.NRGBAModel
	if d.wide() {
		composited = color.NRGBA64Model
	}
	if d.bitDepth >= 24 {
		return composited
	}

	l := d.decodeLayers().wholeImage()
	switch {
	case l == nil || l.transparent:
		return composited
	case d.paletted():
		return d.palette
	case d.wide():
		return color.Gray16Model
	}
	return color.GrayModel
}

// checkSize rejects dimensions that are empty or exceed the size limits.
func (d *decoder) checkSize(width, height int64) {
	if width <= 0 || height <= 0 {
		d.error(FormatError("invalid image dimensions"))
	}
	if width > maxDimension || height > maxDimension || width*height > maxPixels {
		d.error(UnsupportedError(fmt.Sprintf("image dimensions %dx%d are too large", width, height)))
	}
}

// decodeLayers combines the visible layers. If one is not supported, the result
// is the embedded composite.
func (d *decoder) decodeLayers() *compositor {
	c := &compositor{bounds: d.bounds(), wide: d.wide()}
	err := catchUnsupported(func() { d.combineLayers(c) })
	if err == nil {
		return c
	}
	l := d.decodeEmbeddedComposite()
	if l == nil {
		d.error(err)
	}
	return &compositor{bounds: d.bounds(), wide: d.wide(), first: l}
}

// combineLayers adds the visible layers to c, from bottom to top.
func (d *decoder) combineLayers(c *compositor) {
	var found bool
	for !found {
		if d.atEOF() {
			d.error(FormatError("no image data"))
		}
		d.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case colorBlock:
				if d.paletted() {
					d.decodeColorBlock()
				}
			case extendedDataBlock:
				if d.paletted() {
					d.decodeExtendedData()
				}
			case compositeImageBankBlock:
				// The layers that decide whether it is needed come later.
				d.compositeBank = d.readBytes(int64(bh.dataLen))
			case layerStartBlock:
				d.applyTransparentIndex()
				found = d.decodeLayerBank(c)
			}
		})
	}
}

// paletted reports whether pixels are indexes into a palette.
func (d *decoder) paletted() bool {
	return d.bitDepth <= 8 && !d.grayscale
}

func (d *decoder) decodeColorBlock() {
	start := d.pos
	headerLen := int64(4)
	if d.versionMajor >= 4 {
		headerLen = int64(d.readUint32())
	}
	nColors := int(min(d.readUint32(), math.MaxInt32))
	if nColors < 1 || nColors > 256 {
		d.error(FormatError(fmt.Sprintf("invalid palette size %d", nColors)))
	}
	d.skipTo(start + headerLen)
	var buf [256 * 4]byte
	d.read(buf[:nColors*4])
	d.palette = make([]color.Color, nColors)
	for i := range nColors {
		d.palette[i] = color.RGBA{
			R: buf[i*4+2],
			G: buf[i*4+1],
			B: buf[i*4],
			A: 255, // the last value isn't actually alpha but rather always 0
		}
	}
}

// decodeExtendedData reads the transparency index.
func (d *decoder) decodeExtendedData() {
	d.readFields(func(id uint16, dataLen int64) {
		if extendedDataID(id) == xDataTrnsIndex && dataLen >= 2 {
			d.transparent = int(d.readUint16())
		}
	})
}

// readFields calls fn for each field in the rest of the block. It stops at a field
// that is malformed, since fields have only metadata.
func (d *decoder) readFields(fn func(id uint16, dataLen int64)) {
	const headerLen = 10
	for d.end-d.pos >= headerLen {
		d.read(d.tmpBuf[:headerLen])
		if !bytes.Equal(d.tmpBuf[:4], fieldMagic) {
			return
		}
		id := binary.LittleEndian.Uint16(d.tmpBuf[4:6])
		end := d.pos + int64(binary.LittleEndian.Uint32(d.tmpBuf[6:10]))
		if end > d.end {
			return
		}
		fn(id, end-d.pos)
		d.skipTo(end)
	}
}

// applyTransparentIndex makes a color of the palette transparent. An index
// outside the palette is ignored.
func (d *decoder) applyTransparentIndex() {
	if d.transparent < 0 || d.transparent >= len(d.palette) {
		return
	}
	c := color.NRGBAModel.Convert(d.palette[d.transparent]).(color.NRGBA)
	c.A = 0
	d.palette[d.transparent] = c
}

// decodeLayerBank reports whether any layer has pixels, including hidden ones.
func (d *decoder) decodeLayerBank(c *compositor) bool {
	var found bool
	levels := layerStack{{comp: c}}
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != layerBlock {
				return
			}
			layer := d.readLayerInfo(bh)
			levels.top().remaining-- // has no meaning in the main level
			if d.decodeAnyLayer(&levels, &layer) {
				found = true
			}
			levels.closeGroups()
		})
	}
	if len(levels) > 1 {
		d.error(UnsupportedError("layer group with missing layers"))
	}
	return found
}

// decodeAnyLayer adds a layer of any type to the level it is in. It reports
// whether the layer has pixels, even if it is hidden.
func (d *decoder) decodeAnyLayer(levels *layerStack, layer *layer) bool {
	level := levels.top()
	visible := layer.visible && !level.hidden
	switch layer.typ {
	case LayerRaster, LayerFloatingRasterSelection:
		if emptyRect(layer.savedRect) {
			return false
		}
		if !visible {
			return true
		}
		d.skipLayerExtensions()
		l := d.decodeLayer(layer)
		if l != nil {
			level.comp.add(l)
		}
		return l != nil
	case LayerGroup:
		d.openGroup(levels, layer)
		return false
	case LayerMask:
		if visible {
			if m := d.decodeMaskLayer(layer); m != nil {
				level.comp.applyMask(m, layer.opacity)
			}
		}
		return false
	case LayerVector, LayerAdjustment:
		if !visible {
			return false
		}
	}
	// Unknown types may affect other layers even when hidden.
	d.error(UnsupportedError(fmt.Sprintf("unsupported layer type %s", layer.typ)))
	return false
}

// decodeLayer decodes the channels of a visible raster layer. It returns nil if
// the layer has no pixels.
func (d *decoder) decodeLayer(layer *layer) *rasterLayer {
	d.checkBlendMode(layer.blend)
	d.checkRect(layer.rect, layer.savedRect)

	var b bitmap
	mask := userMask{invert: layer.invertMaskOnBlend}
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != channelBlock {
				return
			}
			ch := d.readChannelInfo(bh)
			switch ch.bitmapType {
			case dibImage:
				d.readImageChannel(&b, ch, layer.savedRect)
			case dibTransMask:
				d.readTransMask(&b, ch, layer.savedRect)
			case dibUserMask:
				if !layer.maskDisabled {
					d.readUserMask(&mask, ch, layer)
				}
			}
		})
	}
	if !b.found {
		return nil
	}
	d.checkBitmap(&b)

	l := &rasterLayer{
		rect:        d.canvasRect(layer.rect, layer.savedRect),
		transparent: b.transMask != nil,
		opacity:     layer.opacity,
		blend:       layer.blend,
	}
	if mask.data != nil {
		l.mask = &mask
		// The value of a mask outside its rectangle is not documented.
		if visible := l.rect.Intersect(d.bounds()); !visible.In(l.mask.rect) {
			d.error(UnsupportedError("user mask smaller than its layer"))
		}
	}
	if !d.configOnly {
		l.img = d.bitmapImage(l.rect, &b)
	}
	return l
}

// canvasRect returns the position on the canvas of a saved rectangle, which is
// relative to the rectangle it belongs to.
func (d *decoder) canvasRect(r, saved image.Rectangle) image.Rectangle {
	const limit = 1 << 30
	if r.Min.X < -limit || r.Min.X > limit || r.Min.Y < -limit || r.Min.Y > limit {
		d.error(FormatError("layer position out of range"))
	}
	return saved.Add(r.Min)
}

func emptyRect(r image.Rectangle) bool {
	return r.Min.X == r.Max.X || r.Min.Y == r.Max.Y
}

// imageChannels returns the range of channel types that make up an image.
func (d *decoder) imageChannels() (first, last channelType) {
	if d.bitDepth >= 24 {
		return channelRed, channelBlue
	}
	return channelComposite, channelComposite
}

// channelSize returns the size in bytes of an uncompressed image channel.
func (d *decoder) channelSize(r image.Rectangle) int64 {
	width, height := int64(r.Dx()), int64(r.Dy())
	switch d.bitDepth {
	case 1:
		return bilevelStride(width) * height
	case 16, 48:
		return width * height * 2
	}
	return width * height
}

// bilevelStride returns the number of bytes in a row of 1-bit pixels, which is
// padded to a multiple of 4.
func bilevelStride(width int64) int64 {
	return (width + 31) / 32 * 4
}

// readMask reads a transparency or user mask and returns it with 8 bits per pixel, or
// 16 bits in little-endian order if that is how it is stored.
func (d *decoder) readMask(compressedLen int64, r image.Rectangle) []byte {
	size := int64(r.Dx()) * int64(r.Dy())
	if d.bitDepth == 16 || d.bitDepth == 48 {
		return d.readChannelData(compressedLen, size, size*2)
	}
	return d.readChannelData(compressedLen, size)
}

// checkRect validates a rectangle and the part of it that is saved in the file.
func (d *decoder) checkRect(r, s image.Rectangle) {
	width, height := int64(r.Max.X)-int64(r.Min.X), int64(r.Max.Y)-int64(r.Min.Y)
	d.checkSize(width, height)
	// The saved rectangle is relative to the other one.
	if s.Min.X < 0 || s.Min.Y < 0 || s.Min.X >= s.Max.X || s.Min.Y >= s.Max.Y ||
		int64(s.Max.X) > width || int64(s.Max.Y) > height {
		d.error(FormatError("invalid saved rectangle"))
	}
}

// readLayerInfo reads the layer attributes.
func (d *decoder) readLayerInfo(bh *blockHeader) layer {
	var layer layer
	start := d.pos
	var infoLen int64
	if d.versionMajor >= 4 {
		infoLen = int64(d.readUint32())
		layer.name = d.readString(int64(d.readUint16()))
	} else {
		// The bitmap and channel counts are the last 4 bytes of the info.
		infoLen = int64(bh.initLen) - 4
		layer.name = d.readString(256)
	}
	layer.typ = LayerType(d.readByte())
	if d.versionMajor < 4 {
		switch layer.typ {
		case layerNormalV3:
			layer.typ = LayerRaster
		case layerFloatingSelectionV3:
			layer.typ = LayerFloatingRasterSelection
		default:
			d.error(UnsupportedError(fmt.Sprintf("unsupported layer type %d", byte(layer.typ))))
		}
	}
	layer.rect = d.readRect()
	layer.savedRect = d.readRect()
	layer.opacity = d.readByte()
	layer.blend = BlendMode(d.readByte())
	layer.visible = d.readByte() != 0
	d.skip(2) // transparency protected, link group
	layer.maskRectangle = d.readRect()
	layer.savedMaskRectangle = d.readRect()
	d.skip(1) // mask linked
	layer.maskDisabled = d.readByte() != 0
	layer.invertMaskOnBlend = d.readByte() != 0
	// TODO: a uint16 count and 5 blend ranges, each a 4 byte source and a 4 byte
	// destination range
	d.skipTo(start + infoLen)
	return layer
}

// skipLayerExtensions skips the part of a layer between its attributes and its
// first channel.
func (d *decoder) skipLayerExtensions() {
	if d.versionMajor < 4 {
		d.skip(4) // bitmap and channel counts
		return
	}
	for d.atBlock() {
		d.readBlock(func(*blockHeader) {})
	}
	d.skipChunk() // bitmap and channel counts
}

type channelInfo struct {
	compressedLen uint32
	bitmapType    bitmapType
	channelType   channelType
}

func (d *decoder) readChannelInfo(bh *blockHeader) channelInfo {
	start := d.pos
	infoLen := int64(bh.initLen)
	if d.versionMajor >= 4 {
		infoLen = int64(d.readUint32())
	}
	var ch channelInfo
	ch.compressedLen = d.readUint32()
	d.readUint32() // uncompressed length of the whole layer, not of this channel
	ch.bitmapType = bitmapType(d.readUint16())
	ch.channelType = channelType(d.readUint16())
	d.skipTo(start + infoLen)
	return ch
}

// readChannelData reads and decompresses the data of a channel, which must
// decompress to exactly one of the given sizes, in increasing order. The buffer
// grows with the data so that a small file can not cause a large allocation. The
// result is empty but not nil if only the configuration is needed.
func (d *decoder) readChannelData(compressedLen int64, sizes ...int64) []byte {
	if compressedLen > d.end-d.pos {
		d.error(FormatError("channel data exceeds block"))
	}
	if d.configOnly {
		return []byte{}
	}
	maxSize := sizes[len(sizes)-1]
	var data []byte
	switch d.comp {
	case compressionLZ77:
		data = d.readLZ77(compressedLen, maxSize)
	case compressionRLE:
		data = d.readRLE(compressedLen, maxSize)
	case compressionNone:
		if !slices.Contains(sizes, compressedLen) {
			d.error(FormatError("wrong amount of channel data"))
		}
		data = d.readBytes(compressedLen)
	}
	if !slices.Contains(sizes, int64(len(data))) {
		d.error(FormatError("wrong amount of channel data"))
	}
	return data
}

func (d *decoder) readLZ77(compressedLen, maxSize int64) []byte {
	lr := &io.LimitedReader{R: d.r, N: compressedLen}
	zr, err := zlib.NewReader(lr)
	if err != nil {
		d.error(err)
	}
	// Reading past the maximum size detects excess data and makes the zlib
	// reader verify the checksum.
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(zr, maxSize+1)); err != nil {
		d.error(err)
	}
	d.pos += compressedLen - lr.N
	return buf.Bytes()
}

func (d *decoder) readRLE(compressedLen, maxSize int64) []byte {
	var buf []byte
	for n := compressedLen; n > 0; {
		run := int64(d.readByte())
		n--
		inputLen := run
		if run > 128 {
			run -= 128
			inputLen = 1
		}
		if inputLen > n {
			d.error(FormatError("RLE run exceeds channel data"))
		}
		if run > maxSize-int64(len(buf)) {
			d.error(FormatError("RLE run exceeds layer"))
		}
		var tmp [128]byte
		d.read(tmp[:inputLen])
		n -= inputLen
		if inputLen != run {
			for i := range run {
				tmp[i] = tmp[0]
			}
		}
		buf = append(buf, tmp[:run]...)
	}
	return buf
}

// newImage assembles an image from validated channel data.
func (d *decoder) newImage(r image.Rectangle, channels *[4][]byte) image.Image {
	composite := channels[channelComposite]
	switch d.bitDepth {
	case 1, 8:
		if d.grayscale {
			return &image.Gray{Pix: composite, Stride: r.Dx(), Rect: r}
		}
		pix := composite
		if d.bitDepth == 1 {
			pix = unpackBilevel(composite, r.Dx(), r.Dy())
		}
		for _, b := range pix {
			if int(b) >= len(d.palette) {
				d.error(FormatError("palette index out of range"))
			}
		}
		return &image.Paletted{Pix: pix, Stride: r.Dx(), Rect: r, Palette: d.palette}
	case 16:
		img := image.NewGray16(r)
		for i := 0; i < len(composite); i += 2 {
			img.Pix[i] = composite[i+1]
			img.Pix[i+1] = composite[i]
		}
		return img
	case 24:
		img := image.NewNRGBA(r)
		red, green, blue := channels[channelRed], channels[channelGreen], channels[channelBlue]
		for i := range red {
			copy(img.Pix[i*4:], []byte{red[i], green[i], blue[i], 255})
		}
		return img
	case 48:
		img := image.NewNRGBA64(r)
		red, green, blue := channels[channelRed], channels[channelGreen], channels[channelBlue]
		for i := 0; i < len(red); i += 2 {
			copy(img.Pix[i*4:], []byte{
				red[i+1], red[i],
				green[i+1], green[i],
				blue[i+1], blue[i],
				255, 255,
			})
		}
		return img
	}
	d.error(UnsupportedError(fmt.Sprintf("unsupported bit depth %d", d.bitDepth)))
	return nil
}

// unpackBilevel converts 1-bit pixels, most significant bit first, to one byte
// per pixel.
func unpackBilevel(data []byte, width, height int) []byte {
	stride := int(bilevelStride(int64(width)))
	pix := make([]byte, width*height)
	for y := range height {
		row := data[y*stride:]
		for x := range width {
			pix[y*width+x] = row[x/8] >> (7 - x%8) & 1
		}
	}
	return pix
}

// toNRGBA converts an image to NRGBA or NRGBA64, with the alpha channel taken
// from a mask that has 1 byte per pixel, or 2 in little-endian order. Without a
// mask the alpha channel is not changed. Pixels with a transparent palette color
// are transparent in either case. The image is reused if possible.
func toNRGBA(img image.Image, mask []byte) image.Image {
	r := img.Bounds()
	n := r.Dx() * r.Dy()
	alpha := func(i int) (hi, lo byte) {
		switch len(mask) {
		case 0:
			return 255, 255
		case n:
			return mask[i], mask[i]
		}
		return mask[i*2+1], mask[i*2]
	}

	switch img.(type) {
	case *image.NRGBA, *image.NRGBA64:
		if mask == nil {
			return img
		}
	}
	switch src := img.(type) {
	case *image.Gray16:
		dst := image.NewNRGBA64(r)
		for i := range n {
			hi, lo := src.Pix[i*2], src.Pix[i*2+1]
			copy(dst.Pix[i*8:], []byte{hi, lo, hi, lo, hi, lo})
		}
		img = dst
	case *image.Gray:
		dst := image.NewNRGBA(r)
		for i, y := range src.Pix {
			copy(dst.Pix[i*4:], []byte{y, y, y})
		}
		img = dst
	case *image.Paletted:
		dst := image.NewNRGBA(r)
		for i, index := range src.Pix {
			switch c := src.Palette[index].(type) {
			case color.RGBA:
				a, _ := alpha(i)
				copy(dst.Pix[i*4:], []byte{c.R, c.G, c.B, a})
			case color.NRGBA: // the transparent color
				copy(dst.Pix[i*4:], []byte{c.R, c.G, c.B, c.A})
			}
		}
		return dst
	}

	switch dst := img.(type) {
	case *image.NRGBA:
		for i := range n {
			dst.Pix[i*4+3], _ = alpha(i)
		}
	case *image.NRGBA64:
		for i := range n {
			dst.Pix[i*8+6], dst.Pix[i*8+7] = alpha(i)
		}
	}
	return img
}

// readBlock reads a block header, calls fn with reads limited to the block's
// data, and then skips whatever fn left unread.
func (d *decoder) readBlock(fn func(bh *blockHeader)) {
	var bh blockHeader
	d.readBlockHeader(&bh)
	d.checkRemaining(int64(bh.dataLen))
	parentEnd := d.end
	d.end = d.pos + int64(bh.dataLen)
	fn(&bh)
	d.skipTo(d.end)
	d.end = parentEnd
}

// atEOF reports whether the end of the input is reached.
func (d *decoder) atEOF() bool {
	_, err := d.r.Peek(1)
	if err != nil && !errors.Is(err, io.EOF) {
		d.error(err)
	}
	return err != nil
}

// atBlock reports whether the next bytes in the current block start a block.
func (d *decoder) atBlock() bool {
	if d.end-d.pos < int64(len(blockMagic)) {
		return false
	}
	b, err := d.r.Peek(len(blockMagic))
	if err != nil {
		d.error(err)
	}
	return bytes.Equal(b, blockMagic)
}

func (d *decoder) checkRemaining(n int64) {
	if n > d.end-d.pos {
		d.error(FormatError("data exceeds the enclosing block"))
	}
}

func (d *decoder) skip(n int64) {
	d.skipTo(d.pos + n)
}

// skipTo skips to an absolute offset in the current block.
func (d *decoder) skipTo(pos int64) {
	if pos < d.pos {
		d.error(FormatError("invalid header length"))
	}
	d.checkRemaining(pos - d.pos)
	for d.pos < pos {
		n, err := d.r.Discard(int(min(pos-d.pos, 1<<30)))
		d.pos += int64(n)
		if err != nil {
			d.error(err)
		}
	}
}

func (d *decoder) read(b []byte) {
	d.checkRemaining(int64(len(b)))
	n, err := io.ReadFull(d.r, b)
	d.pos += int64(n)
	if err != nil {
		d.error(err)
	}
}

// readBytes reads n bytes into a buffer that grows with the data, so that a small
// file can not cause a large allocation.
func (d *decoder) readBytes(n int64) []byte {
	d.checkRemaining(n)
	var buf bytes.Buffer
	n, err := io.CopyN(&buf, d.r, n)
	d.pos += n
	if err != nil {
		d.error(err)
	}
	return buf.Bytes()
}

// readString reads n bytes of text, which end at the first zero byte if there is
// one.
func (d *decoder) readString(n int64) string {
	b, _, _ := bytes.Cut(d.readBytes(n), []byte{0})
	return string(b)
}

// readRect reads a rectangle without validating it. The result may not be well
// formed.
func (d *decoder) readRect() image.Rectangle {
	d.read(d.tmpBuf[:16])
	return image.Rectangle{
		Min: image.Point{
			X: int(int32(binary.LittleEndian.Uint32(d.tmpBuf[:4]))),
			Y: int(int32(binary.LittleEndian.Uint32(d.tmpBuf[4:8]))),
		},
		Max: image.Point{
			X: int(int32(binary.LittleEndian.Uint32(d.tmpBuf[8:12]))),
			Y: int(int32(binary.LittleEndian.Uint32(d.tmpBuf[12:16]))),
		},
	}
}

func (d *decoder) readByte() byte {
	d.read(d.tmpBuf[:1])
	return d.tmpBuf[0]
}

func (d *decoder) readUint16() uint16 {
	d.read(d.tmpBuf[:2])
	return binary.LittleEndian.Uint16(d.tmpBuf[:2])
}

func (d *decoder) readUint32() uint32 {
	d.read(d.tmpBuf[:4])
	return binary.LittleEndian.Uint32(d.tmpBuf[:4])
}

func (d *decoder) readBlockHeader(bh *blockHeader) {
	if d.versionMajor > 3 {
		d.read(d.tmpBuf[:10])
		bh.dataLen = binary.LittleEndian.Uint32(d.tmpBuf[6:10])
	} else {
		d.read(d.tmpBuf[:14])
		bh.initLen = binary.LittleEndian.Uint32(d.tmpBuf[6:10])
		bh.dataLen = binary.LittleEndian.Uint32(d.tmpBuf[10:14])
	}
	if !bytes.Equal(d.tmpBuf[:4], blockMagic) {
		d.error(FormatError("bad block magic"))
	}
	bh.id = blockID(binary.LittleEndian.Uint16(d.tmpBuf[4:6]))
}
