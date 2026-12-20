package imgrender

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	maxPreviewAxis  = 320
	maxDecodePixels = 24_000_000
)

// Decoded holds a downsampled RGBA preview and original dimensions.
type Decoded struct {
	Img    *image.NRGBA
	Width  int
	Height int
	Format string
}

// Decode safely decodes PNG/JPEG/GIF/WebP bytes into a bounded RGBA preview.
func Decode(data []byte) (Decoded, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > maxDecodePixels {
		return Decoded{}, errors.New("invalid or oversized image")
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Decoded{}, err
	}
	b := decoded.Bounds()
	scale := max(maxPreviewAxis, cfg.Width, cfg.Height)
	w, h := max(1, cfg.Width*maxPreviewAxis/scale), max(1, cfg.Height*maxPreviewAxis/scale)
	preview := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			preview.Set(x, y, decoded.At(b.Min.X+(2*x+1)*b.Dx()/(2*w), b.Min.Y+(2*y+1)*b.Dy()/(2*h)))
		}
	}
	return Decoded{Img: preview, Width: cfg.Width, Height: cfg.Height, Format: format}, nil
}

// HalfBlock renders a Decoded image using Unicode half-blocks (▀/▄) and 24-bit
// RGB color escapes, bounded to fit within maxCols (at most 36×12 cells).
func HalfBlock(d Decoded, maxCols int, backgrounds bool) []string {
	if d.Img == nil || maxCols <= 0 {
		return nil
	}
	w, h := d.Img.Rect.Dx(), d.Img.Rect.Dy()
	cols := min(36, maxCols, max(1, w), max(1, 24*w/h))
	rows := min(12, max(1, (cols*h+w)/(2*w)))

	b := d.Img.Bounds()
	pixel := func(x, y int) color.NRGBA {
		return d.Img.NRGBAAt(b.Min.X+(2*x+1)*b.Dx()/(2*cols), b.Min.Y+(2*y+1)*b.Dy()/(4*rows))
	}
	lines := make([]string, rows)
	for row := range lines {
		var line strings.Builder
		for col := range cols {
			top, bottom := pixel(col, 2*row), pixel(col, 2*row+1)
			switch {
			case top.A == 0 && bottom.A == 0:
				line.WriteByte(' ')
			case bottom.A == 0:
				fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%dm▀\x1b[39m", top.R, top.G, top.B)
			case top.A == 0:
				fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%dm▄\x1b[39m", bottom.R, bottom.G, bottom.B)
			case backgrounds:
				fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀\x1b[39;49m", top.R, top.G, top.B, bottom.R, bottom.G, bottom.B)
			default:
				r := uint8((int(top.R) + int(bottom.R)) / 2)
				g := uint8((int(top.G) + int(bottom.G)) / 2)
				bl := uint8((int(top.B) + int(bottom.B)) / 2)
				fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%dm█\x1b[39m", r, g, bl)
			}
		}
		lines[row] = line.String()
	}
	return lines
}
