package syntax

import (
	"testing"

	"github.com/javiermolinar/hush/tui/internal/theme"
)

func TestGoAndMultiLineBlockComments(t *testing.T) {
	sx := Lookup("go")
	if sx == nil {
		t.Fatal("expected Go syntax")
	}
	spans, st := sx.Tokens(`func main() { /* start`, State{})
	if st.Comment != "*/" {
		t.Fatalf("expected open block comment closer, got %q", st.Comment)
	}
	var sawKeyword, sawComment bool
	for _, sp := range spans {
		if sp.Text == "func" && sp.Role == theme.RoleSyntaxKeyword {
			sawKeyword = true
		}
		if sp.Role == theme.RoleSyntaxComment {
			sawComment = true
		}
	}
	if !sawKeyword || !sawComment {
		t.Fatalf("expected keyword and comment spans, got %#v", spans)
	}
	spans2, st2 := sx.Tokens(`still comment */ x := "hi"`, st)
	if st2.Comment != "" {
		t.Fatalf("expected closed comment, got %q", st2.Comment)
	}
	var sawLiteral bool
	for _, sp := range spans2 {
		if sp.Text == `"hi"` && sp.Role == theme.RoleSyntaxLiteral {
			sawLiteral = true
		}
	}
	if !sawLiteral {
		t.Fatalf("expected string literal span, got %#v", spans2)
	}
}
