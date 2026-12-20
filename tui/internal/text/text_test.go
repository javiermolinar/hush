package text

import (
	"strings"
	"testing"
)

func TestSafeTextAndOneLine(t *testing.T) {
	got := SafeText("ok\x1b[31m\t\x7f\nline2")
	if strings.ContainsRune(got, '\x1b') || strings.ContainsRune(got, '\t') || strings.ContainsRune(got, 0x7f) {
		t.Fatalf("unexpected raw control char in %q", got)
	}
	if !strings.Contains(got, "␛") || !strings.Contains(got, "␡") || !strings.Contains(got, "\n") {
		t.Fatalf("expected visualized controls and preserved newline, got %q", got)
	}
	if one := OneLine("a\nb\nc"); one != "a b c" {
		t.Fatalf("OneLine = %q, want %q", one, "a b c")
	}
}

func TestTruncateFitAndSliceCells(t *testing.T) {
	if got := Truncate("hello world", 7); Width(got) > 7 || !strings.HasSuffix(got, "…") {
		t.Fatalf("Truncate = %q (width %d)", got, Width(got))
	}
	if got := Fit("hi", 5); got != "hi   " {
		t.Fatalf("Fit = %q, want %q", got, "hi   ")
	}
	styled := "\x1b[31mabcdef\x1b[0m"
	if got := SliceCells(styled, 2, 5); got != "cde" {
		t.Fatalf("SliceCells = %q, want %q", got, "cde")
	}
}

func TestWrapBalancesMarkup(t *testing.T) {
	lines := Wrap("\x1b[34mhello world from hush\x1b[0m", 10)
	if len(lines) < 2 {
		t.Fatalf("expected wrapped lines, got %#v", lines)
	}
	for i, l := range lines {
		if Width(l) > 10 {
			t.Errorf("line %d exceeds width 10: %q", i, l)
		}
		if !strings.Contains(l, "\x1b[m") && !strings.Contains(l, "\x1b[0m") {
			t.Errorf("line %d missing reset after balanced wrap: %q", i, l)
		}
	}
}
