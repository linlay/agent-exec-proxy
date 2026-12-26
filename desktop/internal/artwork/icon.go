// Package artwork draws the same terminal mark at Retina and menu-bar sizes.
package artwork

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

func line(x, y, a, b, c, d float64) float64 {
	x -= a
	y -= b
	c -= a
	d -= b
	t := min(1., max(0., (x*c+y*d)/(c*c+d*d)))
	return math.Hypot(x-t*c, y-t*d)
}
func Icon(n int, template bool) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for j := 0; j < n; j++ {
		for i := 0; i < n; i++ {
			x, y := (float64(i)+.5)/float64(n), (float64(j)+.5)/float64(n)
			shade := (x*.3 + y*.7)
			edge := math.Hypot(max(math.Abs(x-.5)-.225, 0), max(math.Abs(y-.5)-.225, 0)) - .18
			aa := func(d float64) float64 { return min(1., max(0., .5-d*float64(n))) }
			if template {
				x = .5 + (x-.5)*.69
				y = .5 + (y-.5)*.69
			}
			dist := min(line(x, y, .295, .357, .448, .5), line(x, y, .448, .5, .295, .643), line(x, y, .527, .644, .705, .644))
			ink := aa(dist - .043)
			mix := func(c float64) uint8 { return uint8(c*(1-ink) + 255*ink) }
			pix := color.NRGBA{mix(80 - 55*shade), mix(156 - 78*shade), mix(255 - 34*shade), uint8(255 * aa(edge))}
			if template {
				pix = color.NRGBA{0, 0, 0, uint8(255 * ink)}
			}
			img.SetNRGBA(i, j, pix)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
