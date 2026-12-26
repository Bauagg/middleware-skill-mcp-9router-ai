package clients

import (
	"bytes"
	"image/png"
	"testing"
)

func TestBlankCanvas(t *testing.T) {
	canvas, ok := blankCanvas("1080x1920")
	if !ok {
		t.Fatal("kanvas tidak dibuat")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(canvas.Data))
	if err != nil || cfg.Width != 1080 || cfg.Height != 1920 {
		t.Fatalf("ukuran %dx%d (%v)", cfg.Width, cfg.Height, err)
	}
	for _, size := range []string{"", "auto", "10x10", "99999x1024"} {
		if _, ok := blankCanvas(size); ok {
			t.Errorf("size %q seharusnya ditolak", size)
		}
	}
}
