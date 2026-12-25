package clients

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

const canvasNote = "\n\nThe LAST attached image is an empty canvas that only sets the output size and aspect ratio. " +
	"The result must have exactly that aspect ratio with the design filling all of it. Do not show the empty canvas or its color."

// sisi kanvas yang masuk akal; di luar ini size dianggap salah tulis
const (
	minCanvasSide = 256
	maxCanvasSide = 4096
)

// blankCanvas membuat gambar polos berukuran size ("lebar x tinggi"); false
// bila size kosong atau tidak terbaca.
func blankCanvas(size string) (InputImage, bool) {
	var w, h int
	if n, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil || n != 2 {
		return InputImage{}, false
	}
	if min(w, h) < minCanvasSide || max(w, h) > maxCanvasSide {
		return InputImage{}, false
	}
	img := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Gray{Y: 0xf2}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return InputImage{}, false
	}
	return InputImage{Data: buf.Bytes(), MIME: "image/png"}, true
}
