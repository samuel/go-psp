package psp

import (
	"bufio"
	"bytes"
	"image"
	"math"
)

// bitmap holds the uncompressed channels of an image.
type bitmap struct {
	channels  [4][]byte // image channels, indexed by channel type
	transMask []byte    // nil if there is none
	found     bool      // at least one image channel was read
}

// catchUnsupported calls fn and returns the UnsupportedError it causes, if any.
// Other errors are passed on.
func catchUnsupported(fn func()) (err error) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case UnsupportedError:
			err = r
		default:
			panic(r)
		}
	}()
	fn()
	return nil
}

// decodeEmbeddedComposite decodes the image of all layers combined that the
// application saved in the composite image bank. It returns nil if there is
// none with the size and bit depth of the canvas and lossless compression.
func (d *decoder) decodeEmbeddedComposite() *rasterLayer {
	if d.compositeBank == nil {
		return nil
	}
	bank := &decoder{
		r:            bufio.NewReader(bytes.NewReader(d.compositeBank)),
		end:          int64(len(d.compositeBank)),
		versionMajor: d.versionMajor,
		width:        d.width,
		height:       d.height,
		bitDepth:     d.bitDepth,
		grayscale:    d.grayscale,
		palette:      d.palette,
		configOnly:   d.configOnly,
		tmpBuf:       make([]byte, 64),
	}

	// The bank has a block of attributes for each image, followed by the images
	// in the same order.
	var attributes, images int
	composite := -1
	var l *rasterLayer
	bank.skipChunk() // image count
	for l == nil && bank.pos < bank.end {
		bank.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case compositeAttributesBlock:
				if composite < 0 && bank.readCompositeAttributes() {
					composite = attributes
				}
				attributes++
			case thumbnailBlock, jpegBlock:
				if images == composite && bh.id == thumbnailBlock {
					l = bank.decodeCompositeImage()
				}
				images++
			}
		})
	}
	if l != nil {
		d.palette = bank.palette
	}
	return l
}

// readCompositeAttributes reports whether the attributes are those of a usable
// composite, and if so prepares for decoding it.
func (d *decoder) readCompositeAttributes() bool {
	d.readUint32() // chunk length
	width, height := d.readUint32(), d.readUint32()
	bitDepth := d.readUint16()
	comp := compression(d.readUint16())
	planeCount := d.readUint16()
	d.readUint32() // number of colors
	typ := compositeImageType(d.readUint16())

	if typ != compositeImageFull || int64(width) != int64(d.width) || int64(height) != int64(d.height) ||
		bitDepth != d.bitDepth || planeCount != 1 {
		return false
	}
	switch comp {
	case compressionNone, compressionRLE, compressionLZ77:
		d.comp = comp
		return true
	}
	return false
}

// decodeCompositeImage returns nil if there are no image channels.
func (d *decoder) decodeCompositeImage() *rasterLayer {
	d.skipChunk() // bitmap and channel counts
	var b bitmap
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case colorBlock:
				if d.paletted() {
					d.decodeColorBlock()
				}
			case channelBlock:
				ch := d.readChannelInfo(bh)
				switch ch.bitmapType {
				case dibComposite:
					d.readImageChannel(&b, ch, d.bounds())
				case dibCompositeTransMask:
					d.readTransMask(&b, ch, d.bounds())
				}
			}
		})
	}
	if !b.found {
		return nil
	}
	d.checkBitmap(&b)
	l := &rasterLayer{
		rect:        d.bounds(),
		transparent: b.transMask != nil,
		opacity:     math.MaxUint8,
		blend:       blendNormal,
	}
	if !d.configOnly {
		l.img = d.bitmapImage(l.rect, &b)
	}
	return l
}

// readImageChannel reads an image channel of a bitmap that covers r.
func (d *decoder) readImageChannel(b *bitmap, ch channelInfo, r image.Rectangle) {
	first, last := d.imageChannels()
	if ch.channelType < first || ch.channelType > last {
		d.error(FormatError("unexpected channel type " + ch.channelType.String()))
	}
	if b.channels[ch.channelType] != nil {
		d.error(FormatError("duplicate channel " + ch.channelType.String()))
	}
	b.channels[ch.channelType] = d.readChannelData(int64(ch.compressedLen), d.channelSize(r))
	b.found = true
}

// readTransMask reads the transparency mask of a bitmap that covers r.
func (d *decoder) readTransMask(b *bitmap, ch channelInfo, r image.Rectangle) {
	if b.transMask != nil {
		d.error(FormatError("duplicate transparency mask"))
	}
	b.transMask = d.readMask(int64(ch.compressedLen), r)
}

// checkBitmap verifies that everything needed to assemble the image was read.
func (d *decoder) checkBitmap(b *bitmap) {
	first, last := d.imageChannels()
	for ct := first; ct <= last; ct++ {
		if b.channels[ct] == nil {
			d.error(FormatError("missing channel " + ct.String()))
		}
	}
	if d.paletted() && d.palette == nil {
		d.error(FormatError("missing palette"))
	}
}

// bitmapImage assembles the image of a bitmap that covers r.
func (d *decoder) bitmapImage(r image.Rectangle, b *bitmap) image.Image {
	img := d.newImage(r, &b.channels)
	if b.transMask != nil {
		img = toNRGBA(img, b.transMask)
	}
	return img
}

// skipChunk skips data that starts with its own length.
func (d *decoder) skipChunk() {
	start := d.pos
	d.skipTo(start + int64(d.readUint32()))
}
