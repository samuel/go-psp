package psp

import (
	"encoding/binary"
	"image"
	"math"
)

// rasterLayer is a visible layer with decoded pixels.
type rasterLayer struct {
	img         image.Image     // nil if only the configuration is needed
	rect        image.Rectangle // position on the canvas
	transparent bool            // the image has an alpha channel
	opacity     byte
	blend       BlendMode
	mask        *userMask // nil if there is none
}

// isWholeImage reports whether the image of the layer is the result if there
// are no other layers.
func (l *rasterLayer) isWholeImage(canvas image.Rectangle) bool {
	return l.rect == canvas && l.opacity == math.MaxUint8 && l.blend == BlendNormal && l.mask == nil
}

// userMask is a mask with 1 byte per pixel, or 2 in little-endian order.
type userMask struct {
	data   []byte
	rect   image.Rectangle // positioned on the canvas
	invert bool
}

// at returns the mask value at a point inside the mask, from 0 to 1.
func (m *userMask) at(x, y int) float64 {
	i := (y-m.rect.Min.Y)*m.rect.Dx() + x - m.rect.Min.X
	var v float64
	if len(m.data) == m.rect.Dx()*m.rect.Dy() {
		v = float64(m.data[i]) / math.MaxUint8
	} else {
		v = float64(binary.LittleEndian.Uint16(m.data[i*2:])) / math.MaxUint16
	}
	if m.invert {
		return 1 - v
	}
	return v
}

// compositor combines layers from bottom to top.
type compositor struct {
	bounds image.Rectangle
	wide   bool            // 16 bits per component instead of 8
	group  bool            // combines the layers of a group
	area   image.Rectangle // part of bounds that pix covers
	pix    []byte          // non-premultiplied RGBA with 16-bit components in big-endian order
	first  *rasterLayer    // not drawn yet
	drawn  bool            // a layer was drawn, even if only the configuration is needed
}

func (c *compositor) add(l *rasterLayer) {
	// The canvas is not needed if the first layer turns out to be the whole image.
	if !c.group && !c.drawn && c.first == nil {
		c.first = l
		return
	}
	c.drawFirst()
	c.draw(l)
}

func (c *compositor) drawFirst() {
	if l := c.first; l != nil {
		c.first = nil
		c.draw(l)
	}
}

// wholeImage returns the only layer if it needs no compositing, or nil.
func (c *compositor) wholeImage() *rasterLayer {
	if c.first != nil && c.first.isWholeImage(c.bounds) {
		return c.first
	}
	return nil
}

// image returns the result. It is the image of the layer itself if there is
// only one and it needs no compositing.
func (c *compositor) image() image.Image {
	if l := c.wholeImage(); l != nil {
		return l.img
	}
	c.drawFirst()
	c.grow(c.bounds)
	return c.newImage(c.bounds)
}

// newImage returns the pixels, which must cover r.
func (c *compositor) newImage(r image.Rectangle) image.Image {
	stride := r.Dx() * c.pixelSize()
	if c.wide {
		return &image.NRGBA64{Pix: c.pix, Stride: stride, Rect: r}
	}
	return &image.NRGBA{Pix: c.pix, Stride: stride, Rect: r}
}

// grow extends the area that has pixels to include r.
func (c *compositor) grow(r image.Rectangle) {
	if r.In(c.area) {
		return
	}
	area := c.area.Union(r)
	size := c.pixelSize()
	pix := make([]byte, area.Dx()*area.Dy()*size)
	oldStride, stride := c.area.Dx()*size, area.Dx()*size
	offset := (c.area.Min.Y-area.Min.Y)*stride + (c.area.Min.X-area.Min.X)*size
	for y := range c.area.Dy() {
		copy(pix[offset+y*stride:], c.pix[y*oldStride:][:oldStride])
	}
	c.area, c.pix = area, pix
}

// applyMask multiplies the alpha channel of the layers added so far by a mask.
// The mask is 0 outside its rectangle.
func (c *compositor) applyMask(m *userMask, opacity byte) {
	c.drawFirst()
	size := c.pixelSize()
	op := float64(opacity) / math.MaxUint8
	for i := range len(c.pix) / size {
		p := image.Pt(c.area.Min.X+i%c.area.Dx(), c.area.Min.Y+i/c.area.Dx())
		var v float64
		if p.In(m.rect) {
			v = m.at(p.X, p.Y)
		}
		pix := c.pix[i*size:][:size]
		col, alpha := c.load(pix)
		c.store(pix, col, alpha*(1-op*(1-v)))
	}
}

func (c *compositor) pixelSize() int {
	if c.wide {
		return 8
	}
	return 4
}

func (c *compositor) draw(l *rasterLayer) {
	c.drawn = true
	r := l.rect.Intersect(c.bounds)
	if l.img == nil || r.Empty() {
		return
	}
	if c.group {
		c.grow(r)
	} else {
		c.grow(c.bounds)
	}
	var src []byte
	var srcStride int
	switch img := toNRGBA(l.img, nil).(type) {
	case *image.NRGBA:
		src, srcStride = img.Pix[img.PixOffset(r.Min.X, r.Min.Y):], img.Stride
	case *image.NRGBA64:
		src, srcStride = img.Pix[img.PixOffset(r.Min.X, r.Min.Y):], img.Stride
	}
	size := c.pixelSize()
	dstStride := c.area.Dx() * size
	dst := c.pix[(r.Min.Y-c.area.Min.Y)*dstStride+(r.Min.X-c.area.Min.X)*size:]

	blend := blendFuncs[l.blend]
	opacity := float64(l.opacity) / math.MaxUint8
	for y := range r.Dy() {
		for x := range r.Dx() {
			s := src[y*srcStride+x*size:][:size]
			d := dst[y*dstStride+x*size:][:size]
			sc, sa := c.load(s)
			sa *= opacity
			if l.mask != nil {
				sa *= l.mask.at(r.Min.X+x, r.Min.Y+y)
			}
			if sa <= 0 {
				continue
			}
			dc, da := c.load(d)
			if da <= 0 {
				c.store(d, sc, sa)
				continue
			}
			bc := blend(dc, sc)
			alpha := sa + da - sa*da
			for i := range dc {
				dc[i] = (sa*(1-da)*sc[i] + sa*da*bc[i] + (1-sa)*da*dc[i]) / alpha
			}
			c.store(d, dc, alpha)
		}
	}
}

// load returns the color and alpha of a pixel, with values from 0 to 1.
func (c *compositor) load(p []byte) (color [3]float64, alpha float64) {
	if c.wide {
		for i := range color {
			color[i] = float64(binary.BigEndian.Uint16(p[i*2:])) / math.MaxUint16
		}
		return color, float64(binary.BigEndian.Uint16(p[6:])) / math.MaxUint16
	}
	for i := range color {
		color[i] = float64(p[i]) / math.MaxUint8
	}
	return color, float64(p[3]) / math.MaxUint8
}

func (c *compositor) store(p []byte, color [3]float64, alpha float64) {
	for i, v := range [4]float64{color[0], color[1], color[2], alpha} {
		v = min(max(v, 0), 1)
		if c.wide {
			binary.BigEndian.PutUint16(p[i*2:], uint16(math.Round(v*math.MaxUint16)))
		} else {
			p[i] = byte(math.Round(v * math.MaxUint8))
		}
	}
}
