package artwork

import (
	"image"
	"image/color"
)

func pasteImage(dst *image.NRGBA, x, y int, src *image.NRGBA) {
	b := src.Bounds()
	for sy := 0; sy < b.Dy(); sy++ {
		for sx := 0; sx < b.Dx(); sx++ {
			dx, dy := x+sx, y+sy
			if dx < 0 || dy < 0 || dx >= dst.Bounds().Dx() || dy >= dst.Bounds().Dy() {
				continue
			}
			c := src.NRGBAAt(b.Min.X+sx, b.Min.Y+sy)
			if c.A == 255 {
				dst.SetNRGBA(dx, dy, c)
				continue
			}
			if c.A == 0 {
				continue
			}
			dst.SetNRGBA(dx, dy, blendOver(dst.NRGBAAt(dx, dy), c))
		}
	}
}

func blendOver(dst, src color.NRGBA) color.NRGBA {
	sa := float64(src.A) / 255.0
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA == 0 {
		return color.NRGBA{}
	}
	blend := func(s, d uint8) uint8 {
		value := (float64(s)*sa + float64(d)*da*(1-sa)) / outA
		if value < 0 {
			return 0
		}
		if value > 255 {
			return 255
		}
		return uint8(value + 0.5)
	}
	return color.NRGBA{
		R: blend(src.R, dst.R),
		G: blend(src.G, dst.G),
		B: blend(src.B, dst.B),
		A: uint8(outA*255 + 0.5),
	}
}
