package imgrender

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func TestDecodeAndHalfBlock(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x33, G: 0x88, B: 0xdd, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	d, err := Decode(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if d.Width != 8 || d.Height != 6 || d.Format != "png" {
		t.Fatalf("unexpected decoded metadata: %+v", d)
	}
	rows := HalfBlock(d, 20, true)
	if len(rows) == 0 || !strings.Contains(rows[0], "▀") {
		t.Fatalf("expected 2x half-block rows, got %#v", rows)
	}
	if _, err := Decode([]byte("not an image")); err == nil {
		t.Fatal("expected error decoding invalid image bytes")
	}
}
