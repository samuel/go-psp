// Package psp implements a Paint Shop Pro image decoder.
package psp

// https://github.com/GNOME/gimp/blob/2275d4b257e9de36f1ac749e591378e58b348754/plug-ins/common/file-psp.c

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"
)

var (
	fileMagic  = []byte("Paint Shop Pro Image File\n\x1a\x00\x00\x00\x00\x00")
	blockMagic = []byte("~BK\x00")
	chunkMagic = []byte("~FL\x00")
)

// Limits on the size of the canvas and of each layer.
const (
	maxDimension = 1 << 16
	maxPixels    = 1 << 28
)

type decoder struct {
	r              *bufio.Reader
	pos            int64 // offset of the next byte to read
	end            int64 // end of the current block or chunk
	versionMinor   uint16
	versionMajor   uint16
	width          int
	height         int
	res            float64
	resMetric      metric
	comp           compression
	configOnly     bool // skip channel data
	bitDepth       uint16
	planeCount     uint16
	colorCount     uint32
	grayscale      bool
	totalImageSize uint32
	activeLayer    int32
	layerCount     uint16
	xDataTrnsIndex uint16
	creator        creator
	palette        color.Palette
	tmpBuf         []byte
}

type blockHeader struct {
	id      blockID
	dataLen uint32
	initLen uint32 // Only for major ver <= 3
}

type chunkHeader struct {
	fieldKeyword uint16
	dataLen      uint32
}

type creator struct {
	title            string
	creationDate     time.Time
	modificationDate time.Time
	artist           string
	copyright        string
	description      string
	appID            uint32
	appVersion       uint32
}

type layer struct {
	name                  string
	layerType             layerType
	rect                  image.Rectangle
	savedRect             image.Rectangle
	opacity               byte
	blendMode             blendMode
	visible               bool
	transparencyProtected bool
	linkGroupID           byte
	maskRectangle         image.Rectangle
	savedMaskRectangle    image.Rectangle
	maskLinked            bool
	maskDisabled          bool
	invertMaskOnBlend     bool
	blendRangeCount       uint16
	bitmapCount           uint16
	channelCount          uint16
}

// A FormatError reports that the input is not a valid PCX.
type FormatError string

func (e FormatError) Error() string {
	return "psp: invalid format: " + string(e)
}

// An UnsupportedError reports that the variant of the PCX file is not supported.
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
// Visible raster layers are combined into one image. An UnsupportedError is
// returned if other kinds of layers, such as vector layers, are visible.
func Decode(r io.Reader) (img image.Image, err error) {
	defer catchErrors(&err)
	d := newDecoder(r)
	c := compositor{bounds: d.bounds(), wide: d.wide()}
	d.decodeLayers(c.add)
	return c.image(), nil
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

func newDecoder(r io.Reader) *decoder {
	d := &decoder{
		r:      bufio.NewReader(r),
		end:    math.MaxInt64,
		tmpBuf: make([]byte, 64),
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
	d.versionMajor = decodeUint16(d.tmpBuf[32:34])
	d.versionMinor = decodeUint16(d.tmpBuf[34:36])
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
	d.width = int(int32(decodeUint32(buf[0:4])))
	d.height = int(int32(decodeUint32(buf[4:8])))
	d.res = math.Float64frombits(decodeUint64(buf[8:16]))
	d.resMetric = metric(buf[16])
	d.comp = compression(decodeUint16(buf[17:19]))
	d.bitDepth = decodeUint16(buf[19:21])
	d.planeCount = decodeUint16(buf[21:23])
	d.colorCount = decodeUint32(buf[23:27])
	d.grayscale = buf[27] == 1
	d.totalImageSize = decodeUint32(buf[28:32])
	d.activeLayer = int32(decodeUint32(buf[32:36]))
	d.layerCount = decodeUint16(buf[36:38])

	// Validate some values
	d.checkSize(int64(d.width), int64(d.height))
	if d.planeCount != 1 {
		d.error(FormatError(fmt.Sprintf("invalid plane count %d", d.planeCount)))
	}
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

	var layers int
	var last *rasterLayer
	d.decodeLayers(func(l *rasterLayer) {
		layers++
		last = l
	})
	switch {
	case layers != 1 || last.transparent || !last.isWholeImage(d.bounds()):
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

// decodeLayers calls add for each visible raster layer that has pixels, from
// bottom to top.
func (d *decoder) decodeLayers(add func(*rasterLayer)) {
	var found bool
	for !found {
		if _, err := d.r.Peek(1); errors.Is(err, io.EOF) {
			d.error(FormatError("no image data"))
		} else if err != nil {
			d.error(err)
		}
		d.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case extendedDataBlock:
				d.decodeExtendedDataBlock()
			case creatorBlock:
				d.decodeCreatorBlock()
			case colorBlock:
				if d.paletted() {
					d.decodeColorBlock()
				}
			case layerStartBlock:
				found = d.decodeLayerBank(add)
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

// decodeLayerBank reports whether any layer has pixels, including hidden ones.
func (d *decoder) decodeLayerBank(add func(*rasterLayer)) bool {
	var found bool
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != layerBlock {
				return
			}
			layer := d.readLayerInfo(bh)
			if !d.checkLayerType(&layer) || emptyRect(layer.savedRect) {
				return
			}
			if !layer.visible {
				found = true
				return
			}
			d.readLayerCounts(&layer)
			if l := d.decodeLayer(&layer); l != nil {
				add(l)
				found = true
			}
		})
	}
	return found
}

// checkLayerType reports whether a layer has pixels to draw. Layers that would
// change the image in a way that is not supported cause an error.
func (d *decoder) checkLayerType(l *layer) bool {
	switch l.layerType {
	case layerRaster, layerFloatingRasterSelection:
		return true
	case layerVector, layerAdjustment, layerMask:
		if !l.visible {
			return false
		}
	}
	// Unknown types may be groups, which affect other layers even when hidden.
	d.error(UnsupportedError(fmt.Sprintf("unsupported layer type %s", l.layerType)))
	return false
}

// decodeLayer decodes the channels of a visible raster layer. It returns nil if
// the layer has no pixels.
func (d *decoder) decodeLayer(layer *layer) *rasterLayer {
	if blendFuncs[layer.blendMode] == nil {
		d.error(UnsupportedError(fmt.Sprintf("unsupported blend mode %s", layer.blendMode)))
	}
	d.checkRect(layer.rect, layer.savedRect)

	// Image channels, indexed by channel type.
	var channels [4][]byte
	var transMask, userMaskData []byte
	var found bool
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != channelBlock {
				return
			}
			ch := d.readChannelInfo(bh)
			switch ch.bitmapType {
			case dibImage:
				first, last := d.imageChannels()
				if ch.channelType < first || ch.channelType > last {
					d.error(FormatError(fmt.Sprintf("unexpected channel type %s", ch.channelType)))
				}
				if channels[ch.channelType] != nil {
					d.error(FormatError(fmt.Sprintf("duplicate channel %s", ch.channelType)))
				}
				channels[ch.channelType] = d.readChannelData(int64(ch.compressedLen), d.channelSize(layer.savedRect))
				found = true
			case dibTransMask:
				if transMask != nil {
					d.error(FormatError("duplicate transparency mask"))
				}
				transMask = d.readMask(int64(ch.compressedLen), layer.savedRect)
			case dibUserMask:
				if layer.maskDisabled {
					return
				}
				if userMaskData != nil {
					d.error(FormatError("duplicate user mask"))
				}
				d.checkRect(layer.maskRectangle, layer.savedMaskRectangle)
				userMaskData = d.readMask(int64(ch.compressedLen), layer.savedMaskRectangle)
			}
		})
	}
	if !found {
		return nil
	}
	first, last := d.imageChannels()
	for ct := first; ct <= last; ct++ {
		if channels[ct] == nil {
			d.error(FormatError(fmt.Sprintf("missing channel %s", ct)))
		}
	}

	if d.paletted() && d.palette == nil {
		d.error(FormatError("missing palette"))
	}

	l := &rasterLayer{
		rect:        d.canvasRect(layer.rect, layer.savedRect),
		transparent: transMask != nil,
		opacity:     layer.opacity,
		blend:       layer.blendMode,
	}
	if userMaskData != nil {
		l.mask = &userMask{
			data:   userMaskData,
			rect:   d.canvasRect(layer.maskRectangle, layer.savedMaskRectangle),
			invert: layer.invertMaskOnBlend,
		}
		// The value of a mask outside its rectangle is not documented.
		if visible := l.rect.Intersect(d.bounds()); !visible.In(l.mask.rect) {
			d.error(UnsupportedError("user mask smaller than its layer"))
		}
	}
	if !d.configOnly {
		l.img = d.newImage(l.rect, &channels)
		if transMask != nil {
			l.img = toNRGBA(l.img, transMask)
		}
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
		layer.name = d.readString(int(d.readUint16()))
	} else {
		// The bitmap and channel counts are the last 4 bytes of the info.
		infoLen = int64(bh.initLen) - 4
		layer.name = strings.TrimSpace(d.readString(256))
	}
	layer.layerType = layerType(d.readByte())
	if d.versionMajor < 4 {
		switch layer.layerType {
		case layerNormalV3:
			layer.layerType = layerRaster
		case layerFloatingSelectionV3:
			layer.layerType = layerFloatingRasterSelection
		default:
			d.error(UnsupportedError(fmt.Sprintf("unsupported layer type %d", byte(layer.layerType))))
		}
	}
	layer.rect = d.readRect()
	layer.savedRect = d.readRect()
	layer.opacity = d.readByte()
	layer.blendMode = blendMode(d.readByte())
	layer.visible = d.readByte() != 0
	layer.transparencyProtected = d.readByte() != 0
	layer.linkGroupID = d.readByte()
	layer.maskRectangle = d.readRect()
	layer.savedMaskRectangle = d.readRect()
	layer.maskLinked = d.readByte() != 0
	layer.maskDisabled = d.readByte() != 0
	layer.invertMaskOnBlend = d.readByte() != 0
	layer.blendRangeCount = d.readUint16()
	// TODO: 5 blend ranges, each a 4 byte source and a 4 byte destination range
	d.skipTo(start + infoLen)
	return layer
}

// readLayerCounts reads the part of a layer between its attributes and its
// first channel.
func (d *decoder) readLayerCounts(layer *layer) {
	if d.versionMajor < 4 {
		layer.bitmapCount = d.readUint16()
		layer.channelCount = d.readUint16()
		return
	}
	for d.atBlock() {
		d.readBlock(func(*blockHeader) {}) // layer extension
	}
	start := d.pos
	chunkLen := int64(d.readUint32())
	layer.bitmapCount = d.readUint16()
	layer.channelCount = d.readUint16()
	d.skipTo(start + chunkLen)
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
		var buf bytes.Buffer
		n, err := io.CopyN(&buf, d.r, compressedLen)
		d.pos += n
		if err != nil {
			d.error(err)
		}
		data = buf.Bytes()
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

// toNRGBA converts an opaque image to NRGBA or NRGBA64, with the alpha channel
// taken from a mask that has 1 byte per pixel, or 2 in little-endian order.
// Without a mask the alpha channel is not changed. The image is reused if
// possible.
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
			c := src.Palette[index].(color.RGBA)
			copy(dst.Pix[i*4:], []byte{c.R, c.G, c.B})
		}
		img = dst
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

func (d *decoder) dump(n int) {
	if cap(d.tmpBuf) < n {
		d.tmpBuf = make([]byte, n)
	}
	d.read(d.tmpBuf[:n])
	fmt.Println(hex.Dump(d.tmpBuf[:n]))
}

func (d *decoder) decodeExtendedDataBlock() {
	for d.pos < d.end {
		// TODO: xDataTrnsIndex
		d.readChunk(func(*chunkHeader) {})
	}
}

func (d *decoder) decodeCreatorBlock() {
	for d.pos < d.end {
		d.readChunk(func(ch *chunkHeader) {
			switch ch.fieldKeyword {
			case crtrFldTitle:
				d.creator.title = d.readString(int(ch.dataLen))
			case crtrFldCrtDate:
				d.creator.creationDate = time.Unix(int64(d.readUint32()), 0)
			case crtrFldModDate:
				d.creator.modificationDate = time.Unix(int64(d.readUint32()), 0)
			case crtrFldArtist:
				d.creator.artist = d.readString(int(ch.dataLen))
			case crtrFldCpyrght:
				d.creator.copyright = d.readString(int(ch.dataLen))
			case crtrFldDesc:
				d.creator.description = d.readString(int(ch.dataLen))
			case crtrFldAppID:
				d.creator.appID = d.readUint32()
			case crtrFldAppVer:
				d.creator.appVersion = d.readUint32()
			}
		})
	}
}

// readBlock reads a block header, calls fn with reads limited to the block's
// data, and then skips whatever fn left unread.
func (d *decoder) readBlock(fn func(bh *blockHeader)) {
	var bh blockHeader
	d.readBlockHeader(&bh)
	d.readSection(int64(bh.dataLen), func() { fn(&bh) })
}

// readChunk is like readBlock but for chunks.
func (d *decoder) readChunk(fn func(ch *chunkHeader)) {
	var ch chunkHeader
	d.readChunkHeader(&ch)
	d.readSection(int64(ch.dataLen), func() { fn(&ch) })
}

func (d *decoder) readSection(n int64, fn func()) {
	d.checkRemaining(n)
	parentEnd := d.end
	d.end = d.pos + n
	fn()
	d.skipTo(d.end)
	d.end = parentEnd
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

// readRect reads a rectangle without validating it. The result may not be well
// formed.
func (d *decoder) readRect() image.Rectangle {
	d.read(d.tmpBuf[:16])
	return image.Rectangle{
		Min: image.Point{
			X: int(int32(decodeUint32(d.tmpBuf[:4]))),
			Y: int(int32(decodeUint32(d.tmpBuf[4:8]))),
		},
		Max: image.Point{
			X: int(int32(decodeUint32(d.tmpBuf[8:12]))),
			Y: int(int32(decodeUint32(d.tmpBuf[12:16]))),
		},
	}
}

func (d *decoder) readString(n int) string {
	// sanity check
	if n < 0 || n > 1024 {
		d.error(FormatError("bad string length"))
	}
	if cap(d.tmpBuf) < n {
		d.tmpBuf = make([]byte, n)
	}
	d.read(d.tmpBuf[:n])
	return string(d.tmpBuf[:n])
}

func (d *decoder) readByte() byte {
	d.read(d.tmpBuf[:1])
	return d.tmpBuf[0]
}

func (d *decoder) readUint16() uint16 {
	d.read(d.tmpBuf[:2])
	return decodeUint16(d.tmpBuf[:2])
}

func (d *decoder) readUint32() uint32 {
	d.read(d.tmpBuf[:4])
	return decodeUint32(d.tmpBuf[:4])
}

func (d *decoder) readChunkHeader(ch *chunkHeader) {
	d.read(d.tmpBuf[:10])
	d.decodeChunkHeader(d.tmpBuf[:10], ch)
}

func (d *decoder) decodeChunkHeader(buf []byte, ch *chunkHeader) {
	if !bytes.Equal(buf[:4], chunkMagic) {
		d.error(FormatError("bad chunk magic"))
	}
	ch.fieldKeyword = decodeUint16(buf[4:6])
	ch.dataLen = decodeUint32(buf[6:10])
}

// readBlockHeader reads the next block from the file. it accepts a block
// rather than returning one so that the buffer can be reused.
func (d *decoder) readBlockHeader(bh *blockHeader) {
	if d.versionMajor > 3 {
		d.read(d.tmpBuf[:10])
		bh.initLen = 0xDEADBEEF
		bh.dataLen = decodeUint32(d.tmpBuf[6:10])
	} else {
		d.read(d.tmpBuf[:14])
		bh.initLen = decodeUint32(d.tmpBuf[6:10])
		bh.dataLen = decodeUint32(d.tmpBuf[10:14])
	}
	if !bytes.Equal(d.tmpBuf[:4], blockMagic) {
		d.error(FormatError("bad block magic"))
	}
	bh.id = blockID(decodeUint16(d.tmpBuf[4:6]))
}

func decodeUint16(b []byte) uint16 {
	return uint16(b[0]) | (uint16(b[1]) << 8)
}

func decodeUint32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func decodeUint64(b []byte) uint64 {
	return uint64(b[0]) | (uint64(b[1]) << 8) | (uint64(b[2]) << 16) | (uint64(b[3]) << 24) |
		(uint64(b[4]) << 32) | (uint64(b[5]) << 40) | (uint64(b[6]) << 48) | (uint64(b[7]) << 56)
}
