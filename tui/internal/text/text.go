package text

import (
	"strings"
	"unicode"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	oscEnd     = "\x1b\\"
	oscLink    = "\x1b]8;"
	oscLinkEnd = oscLink + ";" + oscEnd
)

var spaces256 = strings.Repeat(" ", 256)

// Limit truncates s to at most size UTF-8 bytes without splitting a rune.
func Limit(s string, size int) string {
	if len(s) <= size {
		return s
	}
	if size <= 0 {
		return ""
	}
	for size > 0 && !utf8.RuneStart(s[size]) {
		size--
	}
	return strings.Clone(s[:size])
}

// SafeText visualizes untrusted control characters (including ESC as ␛)
// while keeping newlines and mapping tabs to spaces.
func SafeText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case r == 0x7f:
			return '␡'
		case r < 32:
			return '\u2400' + r
		case unicode.IsControl(r):
			return '\uFFFD'
		default:
			return r
		}
	}, s)
}

// OneLine returns a single-line sanitized string.
func OneLine(s string) string {
	return strings.ReplaceAll(SafeText(s), "\n", " ")
}

// Width returns the terminal cell width of s (ignoring ANSI escapes).
func Width(s string) int { return ansi.StringWidth(s) }

// Cut truncates s to at most w terminal cells without adding an ellipsis.
func Cut(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "")
}

// SliceCells strips ANSI styling from s and returns the cell range [left, right).
func SliceCells(s string, left, right int) string {
	if right <= left || right <= 0 {
		return ""
	}
	if left < 0 {
		left = 0
	}
	return ansi.Cut(ansi.Strip(s), left, right)
}

// Truncate truncates s to at most w terminal cells, appending "…" if clipped.
func Truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if Width(s) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	return ansi.Truncate(s, w, "…")
}

// Fit clips or space-pads s to exactly w terminal cells.
func Fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	n := Width(s)
	if n > w {
		s = Cut(s, w)
		n = Width(s)
	}
	pad := w - n
	if pad <= 0 {
		return s
	}
	if pad <= len(spaces256) {
		return s + spaces256[:pad]
	}
	return s + strings.Repeat(" ", pad)
}

// Spaces returns n ASCII spaces.
func Spaces(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= len(spaces256) {
		return spaces256[:n]
	}
	return strings.Repeat(" ", n)
}

// Wrap wraps styled text to width w, balancing SGR and OSC 8 across lines.
func Wrap(s string, w int) []string {
	if s == "" {
		return nil
	}
	w = max(1, w)
	lines := strings.Split(ansi.Wrap(s, w, ""), "\n")
	var out []string
	for i, line := range lines {
		if Width(line) > w {
			if out == nil {
				out = append(make([]string, 0, len(lines)+1), lines[:i]...)
			}
			out = append(out, strings.Split(ansi.Hardwrap(line, w, true), "\n")...)
		} else if out != nil {
			out = append(out, line)
		}
	}
	if out != nil {
		lines = out
	}
	if len(lines) > 1 && strings.ContainsRune(s, '\x1b') {
		BalanceRowMarkup(lines)
	}
	return lines
}

// BalanceRowMarkup closes and reopens SGR/OSC 8 sequences at physical row boundaries.
func BalanceRowMarkup(lines []string) {
	var pen uv.Style
	var link string
	p := ansi.GetParser()
	defer ansi.PutParser(p)
	for i, line := range lines {
		prefix := link
		if !pen.IsZero() {
			prefix = pen.String() + prefix
		}
		for rest := line; ; {
			at := strings.IndexByte(rest, '\x1b')
			if at < 0 {
				break
			}
			seq, _, n, _ := ansi.DecodeSequence(rest[at:], 0, p)
			if n == 0 {
				break
			}
			rest = rest[at+n:]
			switch {
			case ansi.HasCsiPrefix(seq) && p.Command() == 'm':
				uv.ReadStyle(p.Params(), &pen)
			case seq == oscLinkEnd:
				link = ""
			case strings.HasPrefix(seq, oscLink):
				link = seq
			}
		}
		suffix := ""
		if link != "" {
			suffix = oscLinkEnd
		}
		if !pen.IsZero() {
			suffix += ansi.ResetStyle
		}
		lines[i] = prefix + line + suffix
	}
}
