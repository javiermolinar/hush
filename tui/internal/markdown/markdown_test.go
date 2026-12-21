package markdown

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func makeTestWorkspace(t *testing.T, relFiles ...string) string {
	t.Helper()
	ws := t.TempDir()
	for _, rel := range relFiles {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("package test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestMarkdownLinksOSC8AndSecurity(t *testing.T) {
	ws := makeTestWorkspace(t, "tui/v2/model.go")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(ws, "escape.txt"))

	pal := &theme.Palette{TrueColor: true, Background: theme.RGB(0x0e1116)}
	pal.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOn)
	r := Renderer{Palette: pal, Workspace: ws}

	src := "Visit [Hush](https://example.com/hush), bad [xss](javascript:alert(1)), and `tui/v2/model.go:12`."
	lines := r.Render(src, 160, false)
	joined := strings.Join(lines, "\n")

	if !strings.Contains(joined, "\x1b]8;;https://example.com/hush\x1b\\") {
		t.Fatalf("expected OSC 8 https link in %q", joined)
	}
	if !strings.Contains(joined, pal.DottedLinkInk.Start) {
		t.Fatalf("expected dotted/Faint underline for resolved links in %q", joined)
	}
	if strings.Contains(joined, "javascript:") {
		t.Fatalf("javascript: scheme must never be linked: %q", joined)
	}
	wantFileURI := "file://" + filepath.ToSlash(filepath.Join(ws, "tui/v2/model.go"))
	if !strings.Contains(joined, "\x1b]8;line=12;"+wantFileURI+"\x1b\\") {
		t.Fatalf("expected OSC 8 workspace file link %q in %q", wantFileURI, joined)
	}
	// Traversal outside workspace and escaping symlinks must never become file:// links.
	escapeLines := r.Render("See [secret](../../etc/passwd), `../outside.go`, and `escape.txt`.", 160, false)
	if strings.Contains(strings.Join(escapeLines, "\n"), "file://") {
		t.Fatalf("path traversal or symlink escape must not link: %#v", escapeLines)
	}
	// Directories and dotted code identifiers must render as plain inline code without OSC 8 or underline.
	identLines := r.Render("Inspect `tui/v2`, `sdk.Client`, `ext.paneControl.bind`, and `missing/file.go`.", 160, false)
	identJoined := strings.Join(identLines, "\n")
	if strings.Contains(identJoined, "\x1b]8;") {
		t.Fatalf("non-resolving identifiers/directories must not emit OSC 8 links: %q", identJoined)
	}
	if strings.Contains(identJoined, pal.DottedLinkInk.Start) || strings.Contains(identJoined, theme.PathUnderline.Start) || strings.Contains(identJoined, theme.LinkUnderline.Start) {
		t.Fatalf("non-resolving identifiers/directories must not be underlined: %q", identJoined)
	}
	if !strings.Contains(identJoined, pal.ChromeInk) {
		t.Fatalf("expected plain inline code tint for identifiers: %q", identJoined)
	}
	// Nested links inside [label](url), @param, and IPv4:port must not create bogus file:// links;
	// Wikipedia URLs ending in balanced ')' must preserve the closing paren.
	edgeLines := r.Render("Check [tui/v2/model.go:12](https://github.com/org/repo), @param, 127.0.0.1:8080, https://en.wikipedia.org/wiki/Go_(programming_language).", 200, false)
	edgeJoined := strings.Join(edgeLines, "\n")
	if strings.Contains(edgeJoined, "file://") {
		t.Fatalf("unexpected file:// link in edge cases: %q", edgeJoined)
	}
	if !strings.Contains(edgeJoined, "https://en.wikipedia.org/wiki/Go_(programming_language)\x1b\\") {
		t.Fatalf("expected balanced Wikipedia URL preserved: %q", edgeJoined)
	}
}

func TestPlainSummaryStripsEmphasis(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"**Inspecting the layout**\n\nChecking *alignment* and `links.go`.", "Inspecting the layout Checking alignment and links.go."},
		{"**Streaming partial bold", "Streaming partial bold"},
		{"### Step 1: __Verify__ [docs](https://example.com) ~~old~~", "Step 1: Verify docs old"},
	}
	for _, tc := range cases {
		got := PlainSummary(tc.in)
		if got != tc.want {
			t.Errorf("PlainSummary(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(got, "**") {
			t.Errorf("PlainSummary(%q) left literal **: %q", tc.in, got)
		}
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

func TestStreamEquivalenceAndLateRef(t *testing.T) {
	ws := makeTestWorkspace(t, "tui/v2/model.go")
	pal := &theme.Palette{TrueColor: true}
	pal.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOff)
	r := Renderer{Palette: pal, Workspace: ws}

	doc := "## Title\n\nFirst paragraph with `tui/v2/model.go` and [link][ref].\n\n```go\nfunc main() {\n\tprintln(42)\n}\n```\n\nSecond paragraph.\n\n[ref]: https://example.org/ref\n"
	var st Stream
	for step := 7; step <= len(doc); step += 7 {
		got := st.Render(r, doc[:step], 80, false)
		want := r.Render(doc[:step], 80, false)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("mismatch at prefix %d:\ngot:\n%s\nwant:\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	got := st.Render(r, doc, 80, false)
	want := r.Render(doc, 80, false)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("final mismatch:\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestHeadingLinksAndQuietCode(t *testing.T) {
	ws := makeTestWorkspace(t, "Foo/main.go")
	p := &theme.Palette{TrueColor: true, Background: theme.RGB(0x101010)}
	p.Refresh(theme.NamedTheme{}, theme.FillOn)
	r := Renderer{Palette: p, Workspace: ws}
	heading := strings.Join(r.Render("## [Docs](https://example.net/fooBar) `Foo/main.go:12`", 100, false), "\n")
	wantFile := "\x1b]8;line=12;file://" + filepath.ToSlash(filepath.Join(ws, "Foo/main.go")) + "\x1b\\"
	for _, want := range []string{"\x1b]8;;https://example.net/fooBar\x1b\\", wantFile, p.AccentBoldInk.Start} {
		if !strings.Contains(heading, want) {
			t.Fatalf("heading lost %q: %q", want, heading)
		}
	}
	if got := ansi.Strip(heading); got != "Docs Foo/main.go:12" {
		t.Fatalf("heading %q", got)
	}
	for _, line := range r.Render("# X", 4, false) {
		if ansi.StringWidth(line) > 4 {
			t.Fatalf("oversized heading %q", line)
		}
	}
	for _, quiet := range []bool{false, true} {
		label := r.Render("```go\nx\n```", 60, quiet)[0]
		if strings.Contains(label, p.Roles[theme.RoleFaint].Ink.Start) || (quiet && ansi.Strip(label) != label) {
			t.Fatalf("quiet=%v: %q", quiet, label)
		}
	}
}
