package psp

import (
	"fmt"
	"image"
	"io"
	"slices"
	"time"
)

// Metadata describes a PSP image.
//
// Text is returned as it is stored. The file does not record its encoding, which is
// usually the Windows code page of the system that wrote it, so it may not be
// valid UTF-8.
type Metadata struct {
	MajorVersion   int // of the file format, not the application
	Width          int
	Height         int
	BitDepth       int // bits per pixel
	Grayscale      bool
	Resolution     float64 // pixels per ResolutionUnit
	ResolutionUnit ResolutionUnit
	Creator        Creator
	Layers         []Layer // from bottom to top
}

// Creator has information about the origin of an image. Fields that the file does
// not have are zero.
type Creator struct {
	Title       string
	Artist      string
	Copyright   string
	Description string
	Created     time.Time
	Modified    time.Time
	App         CreatorApp
	AppVersion  string // such as "8.1.0.4"
}

// Layer describes a layer of an image.
type Layer struct {
	Name string
	Type LayerType
	// Bounds is the position on the canvas of the pixels of a raster layer or a
	// mask layer. It is empty for other types, and can extend outside the canvas.
	Bounds    image.Rectangle
	Opacity   uint8 // 255 is opaque
	BlendMode BlendMode
	Visible   bool    // a visible layer is not shown if it is in a hidden group
	Layers    []Layer // layers in a group, from bottom to top
}

// DecodeMetadata returns a description of a PSP image without decoding its
// pixels. Most of r is read, since layers are stored with their pixels.
func DecodeMetadata(r io.Reader) (m *Metadata, err error) {
	defer catchErrors(&err)
	d := newHeaderDecoder(r)
	md := &Metadata{
		MajorVersion:   int(d.versionMajor),
		Width:          d.width,
		Height:         d.height,
		BitDepth:       int(d.bitDepth),
		Grayscale:      d.grayscale,
		Resolution:     d.resolution,
		ResolutionUnit: d.unit,
	}
	var creator, layers bool
	for !creator || !layers {
		if d.atEOF() {
			if !layers {
				d.error(FormatError("no layers"))
			}
			break
		}
		d.readBlock(func(bh *blockHeader) {
			switch bh.id {
			case creatorBlock:
				md.Creator = d.readCreator()
				creator = true
			case layerStartBlock:
				md.Layers = d.readLayers()
				layers = true
			}
		})
	}
	return md, nil
}

func (d *decoder) readCreator() Creator {
	var c Creator
	d.readFields(func(id uint16, dataLen int64) {
		field := creatorFieldID(id)
		switch field {
		case crtrFldTitle:
			c.Title = d.readString(dataLen)
		case crtrFldArtist:
			c.Artist = d.readString(dataLen)
		case crtrFldCpyrght:
			c.Copyright = d.readString(dataLen)
		case crtrFldDesc:
			c.Description = d.readString(dataLen)
		}
		if dataLen < 4 {
			return
		}
		switch field {
		case crtrFldCrtDate:
			c.Created = d.readTime()
		case crtrFldModDate:
			c.Modified = d.readTime()
		case crtrFldAppID:
			c.App = CreatorApp(d.readUint32())
		case crtrFldAppVer:
			if v := d.readUint32(); v != 0 {
				c.AppVersion = fmt.Sprintf("%d.%d.%d.%d", v>>24, v>>16&0xff, v>>8&0xff, v&0xff)
			}
		}
	})
	return c
}

// readTime reads the number of seconds since 1970. 0 means that there is no time.
func (d *decoder) readTime() time.Time {
	sec := d.readUint32()
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(int64(sec), 0).UTC()
}

// readLayers reads the attributes of all layers.
func (d *decoder) readLayers() []Layer {
	var layers []Layer
	var counts []uint32 // number of layers in each group
	for d.pos < d.end {
		d.readBlock(func(bh *blockHeader) {
			if bh.id != layerBlock {
				return
			}
			l := d.readLayerInfo(bh)
			info := Layer{
				Name:      l.name,
				Type:      l.typ,
				Opacity:   l.opacity,
				BlendMode: l.blend,
				Visible:   l.visible,
			}
			var count uint32
			switch l.typ {
			case LayerRaster, LayerFloatingRasterSelection:
				info.Bounds = d.savedBounds(l.rect, l.savedRect)
			case LayerMask:
				info.Bounds = d.savedBounds(l.maskRectangle, l.savedMaskRectangle)
			case LayerGroup:
				count = d.readGroupCount()
			}
			layers = append(layers, info)
			counts = append(counts, count)
		})
	}
	return d.nestLayers(layers, counts)
}

// savedBounds returns the position on the canvas of a saved rectangle, or an empty
// rectangle if no pixels are saved.
func (d *decoder) savedBounds(r, saved image.Rectangle) image.Rectangle {
	if emptyRect(saved) {
		return image.Rectangle{}
	}
	d.checkRect(r, saved)
	return d.canvasRect(r, saved)
}

// nestLayers moves the layers of each group into it. A group is followed by its
// layers, and a group in it counts as one layer.
func (d *decoder) nestLayers(layers []Layer, counts []uint32) []Layer {
	// Going backward, the layers of a group are complete when it is reached. They
	// are the last ones in nested, in reverse order.
	var nested []Layer
	for i, l := range slices.Backward(layers) {
		if n := int64(counts[i]); n > 0 {
			if n > int64(len(nested)) {
				d.error(UnsupportedError("layer group with missing layers"))
			}
			start := len(nested) - int(n)
			l.Layers = slices.Clone(nested[start:])
			slices.Reverse(l.Layers)
			nested = nested[:start]
		}
		nested = append(nested, l)
	}
	slices.Reverse(nested)
	return nested
}
