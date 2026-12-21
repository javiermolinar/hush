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
	pal := &theme.Palette{TrueColor: true}
	pal.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOff)
	r := Renderer{Palette: pal, Workspace: "/work/hush"}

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
	p := &theme.Palette{TrueColor: true, Background: theme.RGB(0x101010)}
	p.Refresh(theme.NamedTheme{}, theme.FillOn)
	r := Renderer{Palette: p, Workspace: "/Work/Repo"}
	heading := strings.Join(r.Render("## [Docs](https://example.net/fooBar) `Foo/main.go:12`", 100, false), "\n")
	for _, want := range []string{"\x1b]8;;https://example.net/fooBar\x1b\\", "\x1b]8;line=12;file:///Work/Repo/Foo/main.go\x1b\\", p.AccentBoldInk.Start} {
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
