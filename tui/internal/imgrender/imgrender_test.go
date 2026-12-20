package imgrender

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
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

func TestKittyUploadAndPlaceholders(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 8))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	d, err := Decode(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	cols, rows := PreviewCells(d, 36)
	if cols <= 0 || rows <= 0 {
		t.Fatalf("unexpected cells: %dx%d", cols, rows)
	}
	upload := KittyUpload(d, 42, cols, rows)
	if !strings.Contains(upload, "a=T") || !strings.Contains(upload, "U=1") || !strings.Contains(upload, "i=42") {
		t.Fatalf("unexpected Kitty upload sequence: %q", upload)
	}
	placeholders := KittyPlaceholders(42, cols, rows)
	if len(placeholders) != rows {
		t.Fatalf("got %d placeholder rows, want %d", len(placeholders), rows)
	}
	for i, row := range placeholders {
		if !strings.ContainsRune(row, kitty.Placeholder) {
			t.Errorf("row %d missing kitty placeholder rune", i)
		}
		if w := ansi.StringWidth(row); w != cols {
			t.Errorf("row %d width = %d, want %d", i, w, cols)
		}
	}
	if del := KittyDelete(42); !strings.Contains(del, "a=d") || !strings.Contains(del, "i=42") {
		t.Fatalf("unexpected KittyDelete: %q", del)
	}
}
