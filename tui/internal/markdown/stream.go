package markdown

import (
	"strings"

	"github.com/javiermolinar/hush/tui/internal/syntax"
	"github.com/javiermolinar/hush/tui/internal/text"
	gparser "github.com/yuin/goldmark/parser"
	gtext "github.com/yuin/goldmark/text"
)

const streamMaxRows = 512

// Stream caches the stable rendered prefix and any open fenced code block of a
// growing Markdown response so each appended token only lays out the tail.
type Stream struct {
	width           int
	themeRev        uint64
	workspace       string
	quiet           bool
	canRun          bool
	text            string
	stable, scanned int
	blank, unsafe   bool
	refsSeen        bool
	fence           string
	fenceAt         int
	completed       []string
	codeCount       int
	open            *openFence
}

type openFence struct {
	at, next, widest, width, index int
	lang                           string
	state                          syntax.State
	before, source, rows           []string
}

func fenceAfter(open, line string) string {
	s := strings.TrimLeft(line, " ")
	if len(line)-len(s) > 3 {
		return open
	}
	if open != "" {
		if strings.HasPrefix(s, open) && strings.TrimSpace(strings.TrimLeft(s, open[:1])) == "" {
			return ""
		}
		return open
	}
	if strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
		info := strings.TrimLeft(s, s[:1])
		if s[0] == '`' && strings.ContainsRune(info, '`') {
			return ""
		}
		return s[:len(s)-len(info)]
	}
	return ""
}

// Render incrementally lays out source, reusing the stable prefix when source
// grows append-only at the same width, theme revision, workspace, and tone.
func (st *Stream) Render(r Renderer, source string, width int, quiet bool) []string {
	if width <= 0 {
		return nil
	}
	source = strings.ReplaceAll(source, "\r\n", "\n")
	var themeRev uint64
	if r.Palette != nil {
		themeRev = r.Palette.Revision
	}
	appendOnly := st.text != "" && strings.HasPrefix(source, st.text)
	if !appendOnly || st.width != width || st.themeRev != themeRev || st.workspace != r.Workspace || st.quiet != quiet || st.canRun != r.CanRun {
		refsSeen := appendOnly && st.refsSeen
		*st = Stream{
			width:     width,
			themeRev:  themeRev,
			workspace: r.Workspace,
			quiet:     quiet,
			canRun:    r.CanRun,
			refsSeen:  refsSeen,
		}
	}
	oldStable := st.stable
	for {
		i := strings.IndexByte(source[st.scanned:], '\n')
		if i < 0 {
			break
		}
		at := st.scanned
		line := source[at : at+i]
		st.scanned += i + 1
		// Cut only at an independently starting paragraph/heading after a
		// blank line, outside fences and before any HTML or reference link.
		if st.blank && st.fence == "" && !st.unsafe && !st.refsSeen && line != "" &&
			!strings.ContainsRune(" \t-*+<>=_~", rune(line[0])) && !(line[0] >= '0' && line[0] <= '9') {
			st.stable = at
		}
		if strings.HasPrefix(strings.TrimSpace(line), "<") {
			st.unsafe = true
		}
		next := fenceAfter(st.fence, line)
		if st.fence == "" && next != "" {
			st.fenceAt = at
		}
		st.fence, st.blank = next, strings.TrimSpace(line) == ""
	}
	st.text = source
	d := doc{r: r, quiet: quiet, codes: st.codeCount}
	rows, refs := d.streamRows(st, source, oldStable)
	if !refs {
		return rows
	}
	// A late reference definition can reinterpret earlier inline text.
	st.refsSeen = true
	st.stable, st.codeCount, d.codes = 0, 0, 0
	st.completed, st.open = nil, nil
	rows, _ = d.streamRows(st, source, 0)
	return rows
}

func (d *doc) streamChunk(st *Stream, source string) ([]string, bool) {
	d.src = []byte(source)
	if st.refsSeen {
		root := parser.Parser().Parse(gtext.NewReader(d.src))
		return d.children(root, st.width), false
	}
	ctx := gparser.NewContext()
	root := parser.Parser().Parse(gtext.NewReader(d.src), gparser.WithContext(ctx))
	if len(ctx.References()) != 0 {
		return nil, true
	}
	return d.children(root, st.width), false
}

func (d *doc) streamRows(st *Stream, s string, oldStable int) ([]string, bool) {
	if st.stable > oldStable {
		rows, refs := d.streamChunk(st, s[oldStable:st.stable])
		if refs {
			return nil, true
		}
		st.completed = joinStreamRows(st.completed, rows)
		st.codeCount = d.codes
		if len(st.completed) > streamMaxRows {
			st.completed = append([]string(nil), st.completed[len(st.completed)-streamMaxRows:]...)
		}
	}
	var tail []string
	var refs bool
	if st.fence != "" && st.fenceAt >= st.stable && s[st.fenceAt] == st.fence[0] && fenceAfter(st.fence, s[st.scanned:]) != "" {
		tail, refs = d.liveFence(st, s)
	} else {
		st.open = nil
		tail, refs = d.streamChunk(st, s[st.stable:])
	}
	if refs {
		return nil, true
	}
	before := st.completed
	if len(before) == 0 {
		return tail, false
	}
	if len(tail) >= streamMaxRows {
		return tail[len(tail)-streamMaxRows:], false
	}
	separator := 0
	if len(tail) != 0 {
		separator = 1
	}
	keep := min(len(before), streamMaxRows-len(tail)-separator)
	rows := make([]string, keep+separator+len(tail))
	copy(rows, before[len(before)-keep:])
	copy(rows[keep+separator:], tail)
	return rows, false
}

func joinStreamRows(before, after []string) []string {
	if len(before) > 0 && len(after) > 0 {
		before = append(before, "")
	}
	return append(before, after...)
}

func (d *doc) liveFence(st *Stream, s string) ([]string, bool) {
	f := st.open
	if f == nil || f.at != st.fenceAt {
		nl := strings.IndexByte(s[st.fenceAt:], '\n') + st.fenceAt
		lang := ""
		if fields := strings.Fields(strings.TrimLeft(s[st.fenceAt:nl], st.fence[:1])); len(fields) > 0 {
			lang = strings.ToLower(fields[0])
		}
		before, refs := d.streamChunk(st, s[st.stable:st.fenceAt])
		if refs {
			return nil, true
		}
		f = &openFence{at: st.fenceAt, next: nl + 1, index: d.codes, lang: lang, before: before}
		st.open = f
	}
	for i := strings.IndexByte(s[f.next:], '\n'); i >= 0; i = strings.IndexByte(s[f.next:], '\n') {
		line := text.SafeText(s[f.next : f.next+i])
		f.next += i + 1
		f.source = append(f.source, line)
		f.widest = max(f.widest, text.Width(line))
		rows, state := d.codeLine(line, f.lang, f.width, f.state)
		f.state = state
		f.rows = append(f.rows, rows...)
	}
	partial := text.SafeText(s[f.next:])
	width := frameWidth(st.width, max(f.widest, text.Width(partial)))
	if width != f.width {
		f.width, f.state, f.rows = width, syntax.State{}, f.rows[:0]
		for _, line := range f.source {
			rows, state := d.codeLine(line, f.lang, width, f.state)
			f.state = state
			f.rows = append(f.rows, rows...)
		}
	}
	top, bottom, _, _ := d.frameCode(f.lang, width, !d.quiet, false)
	rows := append([]string{top}, f.rows[max(0, len(f.rows)-streamMaxRows):]...)
	if partial != "" || len(f.source) == 0 {
		p, _ := d.codeLine(partial, f.lang, width, f.state)
		rows = append(rows, p...)
	}
	return joinStreamRows(append([]string(nil), f.before...), append(rows, bottom)), false
}
