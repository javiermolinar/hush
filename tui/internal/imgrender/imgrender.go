package imgrender

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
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

// SupportsKitty reports whether the current terminal supports Kitty Graphics
// Protocol Unicode placeholders directly (Rex, Ghostty, Kitty outside multiplexers).
func SupportsKitty() bool {
	if os.Getenv("TMUX") != "" || os.Getenv("ZELLIJ") != "" || os.Getenv("STY") != "" {
		return false
	}
	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if termProg == "rex" || termProg == "ghostty" || termProg == "kitty" {
		return true
	}
	return os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("TERM") == "xterm-kitty"
}

// PreviewCells computes bounded terminal cell dimensions (max 36x12, 1:2 aspect).
func PreviewCells(d Decoded, maxCols int) (cols, rows int) {
	if d.Img == nil || maxCols <= 0 {
		return 0, 0
	}
	w, h := d.Img.Rect.Dx(), d.Img.Rect.Dy()
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	cols = min(36, maxCols, max(1, w), max(1, 24*w/h))
	rows = min(12, max(1, (cols*h+w)/(2*w)))
	return cols, rows
}

// KittyUpload encodes packed straight-alpha RGBA chunks and creates a Kitty
// virtual placement (U=1) for Unicode placeholders, compatible with Rex & Kitty.
func KittyUpload(d Decoded, id, cols, rows int) string {
	img := d.Img
	if img == nil || id <= 0 || id > 0xffffff || cols <= 0 || rows <= 0 {
		return ""
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	pix := make([]byte, 0, w*h*4)
	for y := range h {
		pix = append(pix, img.Pix[y*img.Stride:y*img.Stride+w*4]...)
	}
	data := []byte(base64.StdEncoding.EncodeToString(pix))
	var out strings.Builder
	for i := 0; i < len(data); {
		end := min(len(data), i+kitty.MaxChunkSize)
		more := "m=0"
		if end < len(data) {
			more = "m=1"
		}
		if i == 0 {
			out.WriteString(ansi.KittyGraphics(data[i:end], "a=T", "t=d", "f=32", "U=1", "p=1", "q=1", more,
				fmt.Sprintf("i=%d", id), fmt.Sprintf("s=%d", w), fmt.Sprintf("v=%d", h), fmt.Sprintf("c=%d", cols), fmt.Sprintf("r=%d", rows)))
		} else {
			out.WriteString(ansi.KittyGraphics(data[i:end], more))
		}
		i = end
	}
	return out.String()
}

// KittyPlaceholders renders the Unicode placeholder grid referencing image id.
func KittyPlaceholders(id, cols, rows int) []string {
	if id <= 0 || id > 0xffffff || cols <= 0 || rows <= 0 {
		return nil
	}
	sgr := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", id>>16&255, id>>8&255, id&255)
	lines := make([]string, rows)
	for y := range lines {
		var line strings.Builder
		line.WriteString(sgr)
		for x := range cols {
			line.WriteRune(kitty.Placeholder)
			line.WriteRune(kitty.Diacritic(y))
			line.WriteRune(kitty.Diacritic(x))
		}
		line.WriteString("\x1b[39m")
		lines[y] = line.String()
	}
	return lines
}

// KittyDelete returns the APC sequence deleting a previously uploaded Kitty image.
func KittyDelete(id int) string {
	if id <= 0 || id > 0xffffff {
		return ""
	}
	return ansi.KittyGraphics(nil, "a=d", "d=I", "q=1", fmt.Sprintf("i=%d", id))
}

// HalfBlock renders a Decoded image using Unicode half-blocks (▀/▄) and 24-bit
// RGB color escapes, bounded to fit within maxCols (at most 36×12 cells).
func HalfBlock(d Decoded, maxCols int, backgrounds bool) []string {
	cols, rows := PreviewCells(d, maxCols)
	if cols <= 0 || rows <= 0 {
		return nil
	}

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
