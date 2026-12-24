package install

import (
	"bytes"
	"image"
	"image/color"
	"image/png"

	"aigentum/terminal/assets/icon"
)

// defaultIconSVG is a self-contained icon written when a payload omits one.
var defaultIconSVG = string(icon.SVG)

// defaultIconPNG generates a small valid 32x32 PNG icon (useful as a fallback).
func defaultIconPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			c := color.RGBA{30, 37, 48, 255}
			if (x == 10 && y >= 9 && y <= 23) || (x >= 10 && x <= 16 && y == 23) || (x >= 18 && x <= 24 && y == 21) {
				c = color.RGBA{142, 197, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
