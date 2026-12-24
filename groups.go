package psp

import "fmt"

// layerLevel is a layer group, or the main level that all other layers are in.
type layerLevel struct {
	comp      *compositor
	group     layer
	remaining uint32 // number of layers of the group still to be read
	hidden    bool   // the group or one that it is in is hidden
}

// layerStack has the levels that the current layer is in, starting with the main
// level. In the file a group is followed by its layers.
type layerStack []layerLevel

func (s layerStack) top() *layerLevel {
	return &s[len(s)-1]
}

// closeGroups draws the groups that are complete.
func (s *layerStack) closeGroups() {
	for len(*s) > 1 && s.top().remaining == 0 {
		g := s.top()
		*s = (*s)[:len(*s)-1]
		if !g.hidden && g.comp.drawn {
			s.top().comp.add(&rasterLayer{
				img:         g.comp.newImage(g.comp.area),
				rect:        g.comp.area,
				transparent: true,
				opacity:     g.group.opacity,
				blend:       g.group.blendMode,
			})
		}
	}
}

// openGroup adds the level of a group layer. The layers in a group are combined
// before the opacity and the blend mode of the group apply.
func (d *decoder) openGroup(s *layerStack, l *layer) {
	hidden := s.top().hidden || !l.visible
	if !hidden {
		d.checkBlendMode(l.blendMode)
	}
	// Each level can need an image of the size of the canvas.
	if int64(len(*s))*int64(d.width)*int64(d.height) > maxPixels {
		d.error(UnsupportedError("too many nested layer groups"))
	}
	*s = append(*s, layerLevel{
		comp:      &compositor{bounds: d.bounds(), wide: d.wide(), group: true},
		group:     *l,
		remaining: d.readGroupCount(),
		hidden:    hidden,
	})
}

// readGroupCount returns the number of layers in a group. A group in it counts as
// one layer.
func (d *decoder) readGroupCount() uint32 {
	var count uint32
	var found bool
	for !found && d.atBlock() {
		d.readBlock(func(bh *blockHeader) {
			if bh.id == groupExtensionBlock {
				d.readUint32() // chunk length
				count = d.readUint32()
				found = true
			}
		})
	}
	if !found {
		d.error(FormatError("missing layer count of group"))
	}
	return count
}

// decodeMaskLayer returns the mask of a visible mask layer, or nil if it is
// disabled. Everything outside the rectangle of the mask is hidden.
func (d *decoder) decodeMaskLayer(l *layer) *userMask {
	if l.maskDisabled {
		return nil
	}
	m := &userMask{invert: l.invertMaskOnBlend}
	if !emptyRect(l.savedMaskRectangle) {
		d.skipLayerExtensions()
		for d.pos < d.end {
			d.readBlock(func(bh *blockHeader) {
				if bh.id != channelBlock {
					return
				}
				if ch := d.readChannelInfo(bh); ch.bitmapType == dibUserMask {
					d.readUserMask(m, ch, l)
				}
			})
		}
		if m.data == nil {
			d.error(FormatError("missing mask of mask layer"))
		}
	}
	// It is not known whether inverting also applies outside the rectangle.
	if m.invert && !d.bounds().In(m.rect) {
		d.error(UnsupportedError("inverted mask layer smaller than the image"))
	}
	return m
}

// readUserMask reads the pixels of a mask and sets its position.
func (d *decoder) readUserMask(m *userMask, ch channelInfo, l *layer) {
	if m.data != nil {
		d.error(FormatError("duplicate user mask"))
	}
	d.checkRect(l.maskRectangle, l.savedMaskRectangle)
	m.data = d.readMask(int64(ch.compressedLen), l.savedMaskRectangle)
	m.rect = d.canvasRect(l.maskRectangle, l.savedMaskRectangle)
}

func (d *decoder) checkBlendMode(mode blendMode) {
	if blendFuncs[mode] == nil {
		d.error(UnsupportedError(fmt.Sprintf("unsupported blend mode %s", mode)))
	}
}
