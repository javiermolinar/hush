package markdown

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func TestMarkdownLinksOSC8AndSecurity(t *testing.T) {
	pal := &theme.Palette{TrueColor: true}
	pal.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOff)
	r := Renderer{Palette: pal, Workspace: "/work/hush"}

	src := "Visit [Hush](https://example.com/hush), bad [xss](javascript:alert(1)), and `tui/v2/model.go:12`."
	lines := r.Render(src, 120, false)
	joined := strings.Join(lines, "\n")

	if !strings.Contains(joined, "\x1b]8;;https://example.com/hush\x1b\\") {
		t.Fatalf("expected OSC 8 https link in %q", joined)
	}
	if strings.Contains(joined, "javascript:") {
		t.Fatalf("javascript: scheme must never be linked: %q", joined)
	}
	if !strings.Contains(joined, "\x1b]8;line=12;file:///work/hush/tui/v2/model.go\x1b\\") {
		t.Fatalf("expected OSC 8 workspace file link in %q", joined)
	}
	// Traversal outside workspace must never become a file:// link.
	escapeLines := r.Render("See [secret](../../etc/passwd) and `../outside.go`.", 120, false)
	if strings.Contains(strings.Join(escapeLines, "\n"), "file://") {
		t.Fatalf("path traversal outside workspace must not link: %#v", escapeLines)
	}
}

func TestCodeBlockFramingAndTable(t *testing.T) {
	pal := &theme.Palette{TrueColor: true}
	pal.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOff)
	r := Renderer{Palette: pal}

	lines := r.Render("```go\nfunc f() {}\n```\n\n| A | B |\n|---|---|\n| 1 | 2 |", 60, false)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "── go ─ copy") || !strings.Contains(plain, "func f()") || !strings.Contains(plain, "1  2") {
		t.Fatalf("unexpected rendered markdown:\n%s", plain)
	}
}
