package psp

import (
	"bufio"
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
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
// none with the size and bit depth of the canvas. JPEG is used only if there is
// no lossless one.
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
	lossless, lossy := -1, -1
	var l *rasterLayer
	bank.skipChunk() // image count
	for l == nil && bank.pos < bank.end {
		bank.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case compositeAttributesBlock:
				comp, ok := bank.readCompositeAttributes()
				switch {
				case !ok:
				case comp == compressionJPEG:
					if lossy < 0 {
						lossy = attributes
					}
				case lossless < 0:
					lossless = attributes
					bank.comp = comp
				}
				attributes++
			case thumbnailBlock:
				if images == lossless {
					l = bank.decodeCompositeImage()
				}
				images++
			case jpegBlock:
				if images == lossy && lossless < 0 {
					l = bank.decodeJPEGComposite()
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

// readCompositeAttributes returns the compression of an image in the bank, and
// whether it is a composite that can replace the layers.
func (d *decoder) readCompositeAttributes() (comp compression, ok bool) {
	d.readUint32() // chunk length
	width, height := d.readUint32(), d.readUint32()
	bitDepth := d.readUint16()
	comp = compression(d.readUint16())
	planeCount := d.readUint16()
	d.readUint32() // number of colors
	typ := compositeImageType(d.readUint16())

	if typ != compositeImageFull || int64(width) != int64(d.width) || int64(height) != int64(d.height) ||
		bitDepth != d.bitDepth || planeCount != 1 {
		return comp, false
	}
	switch comp {
	case compressionNone, compressionRLE, compressionLZ77:
		return comp, true
	case compressionJPEG:
		return comp, d.bitDepth == 24 || d.bitDepth == 8 && d.grayscale
	}
	return comp, false
}

// wholeImageLayer returns a layer without pixels that is the whole image.
func (d *decoder) wholeImageLayer() *rasterLayer {
	return &rasterLayer{rect: d.bounds(), opacity: math.MaxUint8, blend: BlendNormal}
}

func (d *decoder) decodeJPEGComposite() *rasterLayer {
	start := d.pos
	infoLen := int64(d.readUint32())
	compressedLen := int64(d.readUint32())
	d.skipTo(start + infoLen)
	if compressedLen > d.end-d.pos {
		d.error(FormatError("JPEG data exceeds block"))
	}
	l := d.wholeImageLayer()
	if d.configOnly {
		return l
	}

	data := d.readBytes(compressedLen)
	// Check the size before the pixels are allocated.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		d.error(err)
	}
	if cfg.Width != d.width || cfg.Height != d.height {
		d.error(FormatError("wrong size of JPEG composite"))
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		d.error(err)
	}
	if d.grayscale {
		dst := image.NewGray(l.rect)
		draw.Draw(dst, dst.Rect, img, image.Point{}, draw.Src)
		l.img = dst
		return l
	}
	// JPEG images are opaque, so RGBA and NRGBA pixels are the same. Drawing to
	// RGBA is faster.
	dst := image.NewRGBA(l.rect)
	draw.Draw(dst, dst.Rect, img, image.Point{}, draw.Src)
	l.img = &image.NRGBA{Pix: dst.Pix, Stride: dst.Stride, Rect: dst.Rect}
	return l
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
	l := d.wholeImageLayer()
	l.transparent = b.transMask != nil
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
