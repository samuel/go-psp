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
	colorModel     color.Model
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
	blendingMode          byte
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
// are rejected.
func Decode(r io.Reader) (img image.Image, err error) {
	defer catchErrors(&err)
	d := newDecoder(r)
	return d.decode(), nil
}

// DecodeConfig returns the color model and dimensions of a PSP image
// without decoding the entire image.
func DecodeConfig(r io.Reader) (config image.Config, err error) {
	defer catchErrors(&err)
	d := newDecoder(r)
	return image.Config{
		ColorModel: d.colorModel,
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
	if d.grayscale {
		switch d.bitDepth {
		case 8:
			d.colorModel = color.GrayModel
		case 16:
			d.colorModel = color.Gray16Model
		default:
			d.error(UnsupportedError(fmt.Sprintf("unsupported bit depth %d for grayscale image", d.bitDepth)))
		}
	} else {
		switch d.bitDepth {
		// case 1: // TODO: not sure how to decode this properly
		case 16:
			d.colorModel = color.Gray16Model
		case 8, 24:
			d.colorModel = color.RGBAModel
		case 48, 64:
			d.colorModel = color.RGBA64Model
		default:
			d.error(UnsupportedError(fmt.Sprintf("unsupported bit depth %d", d.bitDepth)))
		}
	}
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

func (d *decoder) decode() image.Image {
	var img image.Image
	for img == nil {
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
				if d.bitDepth <= 8 {
					d.decodeColorBlock()
				}
			case layerStartBlock:
				img = d.decodeLayers()
			}
		})
	}
	return img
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

// decodeLayers returns the image of the first layer that has one, or nil if
// there is none.
func (d *decoder) decodeLayers() image.Image {
	var img image.Image
	for d.pos < d.end && img == nil {
		d.readBlock(func(bh *blockHeader) {
			if bh.id == layerBlock {
				img = d.decodeLayer(bh)
			}
		})
	}
	return img
}

// decodeLayer returns the image of a layer, or nil if the layer has no pixels.
func (d *decoder) decodeLayer(bh *blockHeader) image.Image {
	layer := d.readLayerInfo(bh)

	// Image channels, indexed by channel type.
	var channels [4][]byte
	var found bool
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != channelBlock {
				return
			}
			ch := d.readChannelInfo(bh)
			// TODO: ignoring other bitmap types (e.g. mask)
			if ch.bitmapType != dibImage || layer.savedRect.Dx() == 0 || layer.savedRect.Dy() == 0 {
				return
			}
			first, last := d.imageChannels()
			if ch.channelType < first || ch.channelType > last {
				d.error(FormatError(fmt.Sprintf("unexpected channel type %s", ch.channelType)))
			}
			if channels[ch.channelType] != nil {
				d.error(FormatError(fmt.Sprintf("duplicate channel %s", ch.channelType)))
			}
			if !found {
				d.checkLayerRect(&layer)
				found = true
			}
			size := int64(layer.savedRect.Dx()) * int64(layer.savedRect.Dy())
			if d.bitDepth >= 16 && d.bitDepth != 24 {
				size *= 2
			}
			channels[ch.channelType] = d.readChannelData(int64(ch.compressedLen), size)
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
	return d.newImage(layer.savedRect, &channels)
}

// imageChannels returns the range of channel types that make up an image.
func (d *decoder) imageChannels() (first, last channelType) {
	if d.bitDepth >= 24 {
		return channelRed, channelBlue
	}
	return channelComposite, channelComposite
}

func (d *decoder) checkLayerRect(l *layer) {
	r, s := l.rect, l.savedRect
	width, height := int64(r.Max.X)-int64(r.Min.X), int64(r.Max.Y)-int64(r.Min.Y)
	d.checkSize(width, height)
	// The saved rectangle is relative to the layer rectangle.
	if s.Min.X < 0 || s.Min.Y < 0 || s.Min.X >= s.Max.X || s.Min.Y >= s.Max.Y ||
		int64(s.Max.X) > width || int64(s.Max.Y) > height {
		d.error(FormatError("invalid saved layer rectangle"))
	}
}

// readLayerInfo reads the layer attributes up to the first channel block.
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
	layer.rect = d.readRect()
	layer.savedRect = d.readRect()
	layer.opacity = d.readByte()
	layer.blendingMode = d.readByte()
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

	if d.versionMajor < 4 {
		layer.bitmapCount = d.readUint16()
		layer.channelCount = d.readUint16()
		return layer
	}
	for d.atBlock() {
		d.readBlock(func(*blockHeader) {}) // layer extension
	}
	start = d.pos
	chunkLen := int64(d.readUint32())
	layer.bitmapCount = d.readUint16()
	layer.channelCount = d.readUint16()
	d.skipTo(start + chunkLen)
	return layer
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
// decompress to exactly size bytes. The buffer grows with the data so that a
// small file can not cause a large allocation.
func (d *decoder) readChannelData(compressedLen, size int64) []byte {
	if compressedLen > d.end-d.pos {
		d.error(FormatError("channel data exceeds block"))
	}
	var data []byte
	switch d.comp {
	case compressionLZ77:
		data = d.readLZ77(compressedLen, size)
	case compressionRLE:
		data = d.readRLE(compressedLen, size)
	case compressionNone:
		if compressedLen != size {
			d.error(FormatError("wrong amount of channel data"))
		}
		var buf bytes.Buffer
		n, err := io.CopyN(&buf, d.r, size)
		d.pos += n
		if err != nil {
			d.error(err)
		}
		data = buf.Bytes()
	}
	if int64(len(data)) != size {
		d.error(FormatError("wrong amount of channel data"))
	}
	return data
}

func (d *decoder) readLZ77(compressedLen, size int64) []byte {
	lr := &io.LimitedReader{R: d.r, N: compressedLen}
	zr, err := zlib.NewReader(lr)
	if err != nil {
		d.error(err)
	}
	// Reading past the expected size detects excess data and makes the zlib
	// reader verify the checksum.
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(zr, size+1)); err != nil {
		d.error(err)
	}
	d.pos += compressedLen - lr.N
	return buf.Bytes()
}

func (d *decoder) readRLE(compressedLen, size int64) []byte {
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
		if run > size-int64(len(buf)) {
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
	case 8:
		if d.palette == nil {
			if d.grayscale {
				d.error(UnsupportedError("8-bit grayscale without a palette"))
			}
			d.error(FormatError("missing palette"))
		}
		for _, b := range composite {
			if int(b) >= len(d.palette) {
				d.error(FormatError("palette index out of range"))
			}
		}
		return &image.Paletted{Pix: composite, Stride: r.Dx(), Rect: r, Palette: d.palette}
	case 16:
		img := image.NewGray16(r)
		for i := 0; i < len(composite); i += 2 {
			img.Pix[i] = composite[i+1]
			img.Pix[i+1] = composite[i]
		}
		return img
	case 24:
		img := image.NewRGBA(r)
		red, green, blue := channels[channelRed], channels[channelGreen], channels[channelBlue]
		for i := range red {
			copy(img.Pix[i*4:], []byte{red[i], green[i], blue[i], 255})
		}
		return img
	case 48, 64:
		img := image.NewRGBA64(r)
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
