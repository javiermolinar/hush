package tui

import (
	"github.com/javiermolinar/hush/tui/internal/syntax"
)

// syntax delegates to tui/internal/syntax so both tui and tui/v2 share one
// multi-line code tokenizer while preserving existing package-private types.
type codeSpan struct {
	s    string
	role colorRole
}

type hlState = syntax.State

type syntaxAdapter struct {
	sx *syntax.Syntax
}

func (a *syntaxAdapter) tokens(l string, st hlState) ([]codeSpan, hlState) {
	spans, next := a.sx.Tokens(l, st)
	out := make([]codeSpan, len(spans))
	for i, sp := range spans {
		out[i] = codeSpan{s: sp.Text, role: colorRole(sp.Role)}
	}
	return out, next
}

var syntaxes = func() map[string]*syntaxAdapter {
	all := syntax.All()
	out := make(map[string]*syntaxAdapter, len(all))
	for k, v := range all {
		out[k] = &syntaxAdapter{sx: v}
	}
	return out
}()
