package markdown

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/syntax"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gfm "github.com/yuin/goldmark/extension"
	table "github.com/yuin/goldmark/extension/ast"
	gtext "github.com/yuin/goldmark/text"
)

var parser = goldmark.New(goldmark.WithExtensions(gfm.Table, gfm.Strikethrough, gfm.TaskList))

const (
	oscLinkStart = "\x1b]8;"
	oscLinkEnd   = "\x1b]8;;\x1b\\"
	oscST        = "\x1b\\"
)

var bareRefs = regexp.MustCompile(`https?://[^\s<>"'\x{2400}-\x{2426}]+|@"[^"\r\n]+"|@[A-Za-z0-9_./-]+(?::[0-9]+)?|/?(?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.[A-Za-z0-9_-]+:[1-9][0-9]*`)
var ipv4Port = regexp.MustCompile(`^\d{1,3}(?:\.\d{1,3}){3}:\d+$`)

// Renderer renders GFM Markdown and syntax-highlighted code blocks using a shared Palette.
type Renderer struct {
	Palette   *theme.Palette
	Workspace string // optional absolute workspace root for validated file:// OSC 8 links
	CanRun    bool   // show a "run" action beside "copy" on shell command code blocks
}

// CodeRow records the interactive header geometry of a rendered code block.
type CodeRow struct {
	Index    int
	Runnable bool
	RunStart int
	RunEnd   int
}

// CodeBlock holds a code block's source text, normalized lowercase language
// tag, and whether a fenced block had an explicit closing fence.
type CodeBlock struct {
	Lang   string
	Code   string
	Closed bool
}

// IsClosedFence reports whether a fenced code block is non-empty and followed
// by an explicit closing fence line in src (rather than terminated by EOF or a
// container boundary after an abort/truncation).
func IsClosedFence(src []byte, n *ast.FencedCodeBlock) bool {
	if n == nil || n.Lines().Len() == 0 {
		return false
	}
	stop := n.Lines().At(n.Lines().Len() - 1).Stop
	if stop < 0 || stop >= len(src) {
		return false
	}
	rest := src[stop:]
	if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	// Strip optional blockquote markers and indentation before the closing fence.
	for len(rest) > 0 {
		if rest[0] == ' ' || rest[0] == '\t' || rest[0] == '>' {
			rest = rest[1:]
			continue
		}
		break
	}
	if len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return false
	}
	fence := rest[0]
	i := 0
	for i < len(rest) && rest[i] == fence {
		i++
	}
	if i < 3 {
		return false
	}
	for ; i < len(rest); i++ {
		if rest[i] != ' ' && rest[i] != '\t' {
			return false
		}
	}
	return true
}

// IsRunnableLang reports whether a fenced code block language identifies a
// shell command that can be executed directly in a terminal pane.
func IsRunnableLang(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "sh", "bash", "zsh", "fish", "shell", "ksh", "dash", "ash", "mksh":
		return true
	default:
		return false
	}
}

// SafeRunnableCommand normalizes CRLF line endings and verifies that cmd is
// non-empty and contains no control characters other than '\n' and '\t'.
func SafeRunnableCommand(cmd string) (string, bool) {
	cmd = strings.ReplaceAll(cmd, "\r\n", "\n")
	if strings.TrimSpace(cmd) == "" {
		return "", false
	}
	for _, r := range cmd {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return "", false
		}
	}
	return cmd, true
}

// ExtractCodeBlocks returns the raw source of every code block in source in
// document order, normalizing CRLF line endings while preserving tabs.
func ExtractCodeBlocks(source string) []string {
	blocks := ExtractCodeBlocksWithLang(source)
	out := make([]string, len(blocks))
	for i, blk := range blocks {
		out[i] = blk.Code
	}
	return out
}

// ExtractCodeBlocksWithLang returns every code block's raw source and
// normalized lowercase language tag in document order, normalizing CRLF line
// endings while preserving tabs and leaving unsafe control characters intact
// for callers to validate before execution.
func ExtractCodeBlocksWithLang(source string) []CodeBlock {
	b := []byte(strings.ReplaceAll(source, "\r\n", "\n"))
	root := parser.Parser().Parse(gtext.NewReader(b))
	var out []CodeBlock
	_ = ast.Walk(root, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if enter && (n.Kind() == ast.KindCodeBlock || n.Kind() == ast.KindFencedCodeBlock) {
			var s bytes.Buffer
			for i := 0; i < n.Lines().Len(); i++ {
				seg := n.Lines().At(i)
				s.Write(seg.Value(b))
			}
			lang := ""
			closed := false
			if fenced, ok := n.(*ast.FencedCodeBlock); ok {
				lang = strings.ToLower(string(fenced.Language(b)))
				closed = IsClosedFence(b, fenced)
			}
			out = append(out, CodeBlock{Lang: lang, Code: strings.TrimSuffix(s.String(), "\n"), Closed: closed})
		}
		return ast.WalkContinue, nil
	})
	return out
}

// PlainSummary strips Markdown syntax (emphasis, inline code, links, headings)
// and collapses whitespace into a single-line plain summary suitable for
// collapsed reasoning previews. Any unclosed streaming "**" delimiters are also
// removed so literal emphasis markers never leak into the summary.
func PlainSummary(source string) string {
	safe := text.SafeText(source)
	if strings.TrimSpace(safe) == "" {
		return ""
	}
	b := []byte(safe)
	root := parser.Parser().Parse(gtext.NewReader(b))
	var out strings.Builder
	out.Grow(len(safe))
	writeSep := func() {
		if out.Len() == 0 {
			return
		}
		s := out.String()
		if s[len(s)-1] != ' ' {
			out.WriteByte(' ')
		}
	}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		switch v := n.(type) {
		case *ast.Text:
			out.Write(v.Segment.Value(b))
			if v.SoftLineBreak() || v.HardLineBreak() {
				writeSep()
			}
			return
		case *ast.String:
			out.Write(v.Value)
			return
		case *ast.RawHTML:
			return
		case *ast.HTMLBlock:
			return
		case *table.TaskCheckBox:
			return
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			for i := 0; i < n.Lines().Len(); i++ {
				seg := n.Lines().At(i)
				writeSep()
				out.Write(seg.Value(b))
			}
			writeSep()
			return
		}
		isBlock := n.Type() == ast.TypeBlock && n != root
		if isBlock {
			writeSep()
		}
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			walk(c)
		}
		if isBlock {
			writeSep()
		}
	}
	walk(root)
	summary := strings.ReplaceAll(out.String(), "**", "")
	return strings.TrimSpace(text.OneLine(summary))
}

// Render lays out Markdown source to lines bounded by width cells.
func (r Renderer) Render(source string, width int, quiet bool) []string {
	lines, _ := r.RenderAnnotated(source, width, quiet)
	return lines
}

// RenderAnnotated lays out Markdown and returns line-index -> code-block header
// metadata for every framed code block top rule (without emitting private OSC 8 schemes).
func (r Renderer) RenderAnnotated(source string, width int, quiet bool) ([]string, map[int]CodeRow) {
	if width <= 0 {
		return nil, nil
	}
	src := []byte(strings.ReplaceAll(source, "\r\n", "\n"))
	root := parser.Parser().Parse(gtext.NewReader(src))
	d := doc{r: r, src: src, quiet: quiet}
	return d.childrenAnnotated(root, width)
}

// RenderCode lays out a framed syntax-highlighted code block.
func (r Renderer) RenderCode(source, lang string, width int, copyLabel bool) []string {
	if width <= 0 {
		return nil
	}
	d := doc{r: r}
	lines := strings.Split(strings.TrimSuffix(text.SafeText(strings.ReplaceAll(source, "\r\n", "\n")), "\n"), "\n")
	rows, _ := d.codeAnnotated(lines, strings.ToLower(lang), width, copyLabel, true)
	return rows
}

type doc struct {
	r            Renderer
	src          []byte
	quiet        bool
	codes        int
	resolvedWS   string
	resolvedWSOK bool
	fileExists   map[string]bool
}

func (d *doc) ink(role theme.Role, s string) string {
	if d.r.Palette == nil {
		return s
	}
	return d.r.Palette.Ink(role, s)
}

func (d *doc) meta(s string) string {
	if d.quiet {
		return s
	}
	return d.ink(theme.RoleQuiet, s)
}

func (d *doc) children(parent ast.Node, w int) []string {
	lines, _ := d.childrenAnnotated(parent, w)
	return lines
}

func (d *doc) childrenAnnotated(parent ast.Node, w int) ([]string, map[int]CodeRow) {
	var out []string
	var codeRows map[int]CodeRow
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		rows, nested := d.blockAnnotated(n, w)
		if len(rows) > 0 {
			if len(out) > 0 {
				out = append(out, "")
			}
			if !d.quiet && len(nested) > 0 {
				if codeRows == nil {
					codeRows = make(map[int]CodeRow, len(nested))
				}
				base := len(out)
				for relY, cr := range nested {
					codeRows[base+relY] = cr
				}
			}
			out = append(out, rows...)
		}
	}
	return out, codeRows
}

func (d *doc) blockAnnotated(n ast.Node, w int) ([]string, map[int]CodeRow) {
	w = max(1, w)
	switch v := n.(type) {
	case *ast.ThematicBreak:
		return []string{d.meta("· · ·")}, nil
	case *ast.Heading:
		s := d.inline(n, true)
		if d.quiet {
			return text.Wrap(s, w), nil
		}
		switch v.Level {
		case 1:
			rule := d.ink(theme.RoleFaint, strings.Repeat("─", w))
			lines := text.Wrap(d.ink(theme.RoleStrong, s), w)
			return append([]string{rule}, lines...), nil
		case 2:
			if d.r.Palette != nil && d.r.Palette.AccentBoldInk.Start != "" {
				return text.Wrap(d.r.Palette.AccentBoldInk.Paint(s), w), nil
			}
			return text.Wrap(d.ink(theme.RoleStrong, s), w), nil
		default:
			return text.Wrap(d.ink(theme.RoleStrong, s), w), nil
		}
	case *ast.Paragraph, *ast.TextBlock:
		return text.Wrap(d.inline(n, true), w), nil
	case *ast.FencedCodeBlock:
		rows, cr := d.codeAnnotated(d.codeSource(n), strings.ToLower(string(v.Language(d.src))), w, !d.quiet, IsClosedFence(d.src, v))
		if cr == nil {
			return rows, nil
		}
		return rows, map[int]CodeRow{0: *cr}
	case *ast.CodeBlock:
		rows, cr := d.codeAnnotated(d.codeSource(n), "", w, !d.quiet, false)
		if cr == nil {
			return rows, nil
		}
		return rows, map[int]CodeRow{0: *cr}
	case *ast.Blockquote:
		if w < 4 {
			return d.childrenAnnotated(n, w)
		}
		rows, nested := d.childrenAnnotated(n, w-2)
		for i, s := range rows {
			rows[i] = d.meta("│ ") + s
		}
		for relY, cr := range nested {
			if cr.Runnable {
				cr.RunStart += 2
				cr.RunEnd += 2
				nested[relY] = cr
			}
		}
		return rows, nested
	case *ast.List:
		var out []string
		var codeRows map[int]CodeRow
		index := v.Start
		for item := v.FirstChild(); item != nil; item = item.NextSibling() {
			bullet := "• "
			if v.IsOrdered() {
				bullet = strconv.Itoa(index) + ". "
				index++
			}
			if p := item.FirstChild(); p != nil {
				if task, ok := p.FirstChild().(*table.TaskCheckBox); ok {
					if task.IsChecked {
						bullet = "✓ "
					} else {
						bullet = "☐ "
					}
				}
			}
			indent := text.Width(bullet)
			base := len(out)
			if w-indent < 2 {
				rows, nested := d.childrenAnnotated(item, w)
				out = append(out, rows...)
				if len(nested) > 0 {
					if codeRows == nil {
						codeRows = make(map[int]CodeRow, len(nested))
					}
					for relY, cr := range nested {
						codeRows[base+relY] = cr
					}
				}
				continue
			}
			rows, nested := d.childrenAnnotated(item, w-indent)
			for i, s := range rows {
				if i == 0 {
					out = append(out, d.meta(bullet)+s)
				} else {
					out = append(out, text.Spaces(indent)+s)
				}
			}
			if len(nested) > 0 {
				if codeRows == nil {
					codeRows = make(map[int]CodeRow, len(nested))
				}
				for relY, cr := range nested {
					if cr.Runnable {
						cr.RunStart += indent
						cr.RunEnd += indent
					}
					codeRows[base+relY] = cr
				}
			}
		}
		return out, codeRows
	case *table.Table:
		return d.layoutTable(v, w), nil
	case *ast.HTMLBlock:
		var b strings.Builder
		for i := 0; i < v.Lines().Len(); i++ {
			line := v.Lines().At(i)
			b.Write(line.Value(d.src))
		}
		s := strings.TrimSpace(text.SafeText(b.String()))
		if strings.HasPrefix(s, "<!--") {
			return nil, nil
		}
		return text.Wrap(d.meta(s), w), nil
	default:
		return text.Wrap(d.inline(n, true), w), nil
	}
}

func (d *doc) inline(n ast.Node, links bool) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		s := ""
		switch v := c.(type) {
		case *ast.Text:
			var run strings.Builder
			for {
				tv := c.(*ast.Text)
				run.WriteString(text.SafeText(string(tv.Segment.Value(d.src))))
				if tv.HardLineBreak() {
					run.WriteByte('\n')
					break
				}
				if tv.SoftLineBreak() {
					run.WriteByte(' ')
					break
				}
				next, ok := c.NextSibling().(*ast.Text)
				if !ok || next == nil {
					break
				}
				c = next
			}
			s = run.String()
			if links {
				s = d.linkify(s)
			}
		case *ast.String:
			s = text.SafeText(string(v.Value))
			if links {
				s = d.linkify(s)
			}
		case *ast.CodeSpan:
			s = strings.TrimSpace(strings.ReplaceAll(d.inline(v, false), "\n", " "))
			if links && !d.quiet && s != "" && !strings.ContainsAny(s, " \t") && (strings.ContainsRune(s, '/') || filepath.Ext(s) != "") {
				if params, uri := d.fileLink(s); uri != "" {
					s = d.hyperlink(s, params, uri, true)
					break
				}
			}
			if !d.quiet && s != "" && d.r.Palette != nil && d.r.Palette.ChromeInk != "" {
				s = theme.Surface(s, d.r.Palette.ChromeInk)
			}
		case *ast.Link:
			s = d.inline(v, false)
			if links {
				params, uri, isPath := d.markdownLink(string(v.Destination))
				if uri != "" {
					s = d.hyperlink(s, params, uri, isPath)
				} else if !d.quiet {
					s = d.ink(theme.RoleLink, s)
				}
			}
		case *ast.Image:
			s = "▣ " + d.inline(v, false)
			if links {
				if params, uri, isPath := d.markdownLink(string(v.Destination)); uri != "" {
					s = d.hyperlink(s, params, uri, isPath)
				}
			}
		case *ast.AutoLink:
			s = text.SafeText(string(v.Label(d.src)))
			if links {
				dest := string(v.URL(d.src))
				if v.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(dest, "mailto:") {
					dest = "mailto:" + dest
				}
				if u := safeURL(dest); u != "" {
					s = d.hyperlink(s, "", u, false)
				} else if !d.quiet {
					s = d.ink(theme.RoleLink, s)
				}
			}
		case *ast.Emphasis:
			s = d.inline(v, links)
			if v.Level == 2 && !d.quiet {
				s = d.ink(theme.RoleStrong, s)
			}
		case *table.Strikethrough:
			s = d.inline(v, links)
			if !d.quiet {
				s = theme.StrikeInk.Paint(s)
			}
		case *table.TaskCheckBox:
			continue
		case *ast.RawHTML:
			for i := 0; i < v.Segments.Len(); i++ {
				seg := v.Segments.At(i)
				s += text.SafeText(string(seg.Value(d.src)))
			}
			if strings.HasPrefix(s, "<!--") {
				s = ""
			} else {
				s = d.meta(s)
			}
		default:
			s = d.inline(c, links)
		}
		b.WriteString(s)
	}
	return b.String()
}

func (d *doc) layoutTable(n *table.Table, w int) []string {
	var data [][]string
	for row := n.FirstChild(); row != nil; row = row.NextSibling() {
		var cells []string
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, d.inline(cell, true))
		}
		data = append(data, cells)
	}
	if len(data) == 0 || len(data[0]) == 0 {
		return nil
	}
	widths := make([]int, len(data[0]))
	for _, r := range data {
		for i, s := range r[:min(len(r), len(widths))] {
			widths[i] = max(widths[i], text.Width(s))
		}
	}
	need := 2 * (len(widths) - 1)
	for _, col := range widths {
		need += col
	}
	var out []string
	if need > w {
		for _, r := range data[1:] {
			if len(r) == 0 {
				continue
			}
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, text.Wrap(r[0], w)...)
			for j := 1; j < min(len(r), len(widths)); j++ {
				out = append(out, text.Wrap(d.meta(data[0][j]+": ")+r[j], w)...)
			}
		}
		if len(out) == 0 {
			out = text.Wrap(strings.Join(data[0], " · "), w)
		}
		return out
	}
	for i, row := range data {
		cells := make([]string, len(widths))
		for j, v := range widths {
			s := ""
			if j < len(row) {
				s = row[j]
			}
			cells[j] = text.Fit(s, v)
		}
		line := strings.TrimRight(strings.Join(cells, "  "), " ")
		if i == 0 {
			out = append(out, line, d.meta(strings.Repeat("─", need)))
		} else {
			out = append(out, line)
		}
	}
	return out
}

func (d *doc) codeSource(n ast.Node) []string {
	var rows []string
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		rows = append(rows, text.SafeText(strings.TrimSuffix(string(seg.Value(d.src)), "\n")))
	}
	return rows
}

func frameWidth(w, widest int) int { return min(w, max(40, ((widest+13)/10)*10)) }

func (d *doc) frameCode(lang string, width int, copyable, closed bool) (top, bottom string, runStart, runEnd int) {
	title := "── " + text.OneLine(lang)
	if lang != "" {
		title += " "
	}
	runnable := copyable && closed && d.r.CanRun && IsRunnableLang(lang) && width >= 20
	action := ""
	runOffset := 0
	if runnable {
		action = "─ copy · run "
		runOffset = text.Width("─ copy · ")
	} else if copyable && width >= 14 {
		action = "─ copy "
	}
	actionWidth := text.Width(action)
	title = text.Cut(title, max(0, width-actionWidth-1))
	titleWidth := text.Width(title)
	if runnable {
		runStart = titleWidth + runOffset
		runEnd = runStart + text.Width("run")
	}
	top = d.meta(title + action + strings.Repeat("─", max(0, width-titleWidth-actionWidth)))
	bottom = d.meta(strings.Repeat("─", width))
	return top, bottom, runStart, runEnd
}

func (d *doc) codeAnnotated(source []string, lang string, w int, copyable, closed bool) ([]string, *CodeRow) {
	if len(source) == 0 {
		source = []string{""}
	}
	widest := 0
	for _, s := range source {
		widest = max(widest, text.Width(s))
	}
	width := frameWidth(w, widest)
	top, bottom, runStart, runEnd := d.frameCode(lang, width, copyable, closed)
	index := d.codes
	d.codes++

	var cr *CodeRow
	if copyable {
		cr = &CodeRow{
			Index:    index,
			Runnable: runEnd > runStart,
			RunStart: runStart,
			RunEnd:   runEnd,
		}
	}

	out := []string{top}
	var st syntax.State
	for _, s := range source {
		var rs []string
		rs, st = d.codeLine(s, lang, width, st)
		out = append(out, rs...)
	}
	return append(out, bottom), cr
}

func (d *doc) codeLine(s, lang string, w int, state syntax.State) ([]string, syntax.State) {
	indent := ""
	if w >= 4 {
		indent = "  "
	}
	w = max(1, w-len(indent))
	switch lang {
	case "diff", "patch":
		rs := d.diffRows(s, w)
		for i := range rs {
			rs[i] = indent + rs[i]
		}
		return rs, state
	}
	if sx := syntax.Lookup(lang); sx != nil && !d.quiet {
		var spans []syntax.Span
		spans, state = sx.Tokens(s, state)
		var b strings.Builder
		b.Grow(len(s) + len(spans)*16)
		for _, part := range spans {
			b.WriteString(d.ink(part.Role, part.Text))
		}
		s = b.String()
	}
	var out []string
	for i, r := range strings.Split(ansi.Hardwrap(s, w, true), "\n") {
		if i == 0 || indent == "" {
			out = append(out, indent+r)
		} else {
			out = append(out, d.meta("↪ ")+r)
		}
	}
	return out, state
}

func (d *doc) diffRows(s string, w int) []string {
	rows := strings.Split(ansi.Hardwrap(s, max(1, w), true), "\n")
	if d.quiet {
		return rows
	}
	role := theme.RoleQuiet
	switch {
	case strings.HasPrefix(s, "+") && !strings.HasPrefix(s, "+++"):
		role = theme.RoleSuccess
	case strings.HasPrefix(s, "-") && !strings.HasPrefix(s, "---"):
		role = theme.RoleNormal
	}
	for i, r := range rows {
		rows[i] = d.ink(role, r)
	}
	return rows
}

func (d *doc) linkify(s string) string {
	locs := bareRefs.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		i, j := loc[0], loc[1]
		if i > 0 {
			p, _ := utf8.DecodeLastRuneInString(s[:i])
			if unicode.IsLetter(p) || unicode.IsNumber(p) || p == '_' {
				continue
			}
		}
		match := trimURLTrailing(s[i:j])
		if match == "" {
			continue
		}
		var params, uri string
		isPath := false
		switch match[0] {
		case '@':
			raw := match[1:]
			if strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) && len(raw) >= 2 {
				raw = raw[1 : len(raw)-1]
			}
			// Require a path separator or extension so @mentions like @param don't link as files.
			if !strings.ContainsAny(raw, "/.") {
				continue
			}
			params, uri = d.fileLink(raw)
			isPath = uri != ""
		default:
			if strings.HasPrefix(match, "http://") || strings.HasPrefix(match, "https://") {
				uri = safeURL(match)
			} else if !ipv4Port.MatchString(match) && (i == 0 || !strings.ContainsRune(":/", rune(s[i-1]))) {
				params, uri = d.fileLink(match)
				isPath = uri != ""
			}
		}
		if uri == "" {
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString(d.hyperlink(match, params, uri, isPath))
		last = i + len(match)
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// trimURLTrailing removes trailing prose punctuation while keeping balanced
// parentheses (e.g. Wikipedia links ending in "_(Go)").
func trimURLTrailing(s string) string {
	for s != "" {
		last := s[len(s)-1]
		switch last {
		case '.', ',', ';', ':', '!', '?', ']', '}':
			s = s[:len(s)-1]
		case ')':
			if strings.Count(s, ")") > strings.Count(s, "(") {
				s = s[:len(s)-1]
			} else {
				return s
			}
		default:
			return s
		}
	}
	return s
}

func (d *doc) hyperlink(label, params, uri string, isPath bool) string {
	if uri == "" || label == "" {
		return label
	}
	styled := label
	if !d.quiet {
		styled = d.ink(theme.RoleLink, styled)
		if d.r.Palette != nil && d.r.Palette.DottedLinkInk.Start != "" {
			styled = d.r.Palette.DottedLinkInk.Paint(styled)
		} else {
			styled = theme.PathUnderline.Paint(styled)
		}
	}
	return oscLinkStart + params + ";" + uri + oscST + styled + oscLinkEnd
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

func safeURL(raw string) string {
	if raw == "" || len(raw) > 8192 || hasControl(raw) || strings.Contains(raw, "\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https":
		if u.Hostname() == "" || u.Opaque != "" {
			return ""
		}
	case "mailto":
		if u.Opaque == "" && u.Path == "" {
			return ""
		}
	default:
		return ""
	}
	if hasControl(u.Path) || hasControl(u.Fragment) || hasControl(u.Opaque) {
		return ""
	}
	return u.String()
}

func (d *doc) workspaceFileExists(p string) bool {
	if d.fileExists != nil {
		if ok, seen := d.fileExists[p]; seen {
			return ok
		}
	}
	ok := false
	if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
		if !d.resolvedWSOK {
			if resolved, err := filepath.EvalSymlinks(d.r.Workspace); err == nil {
				d.resolvedWS = resolved
			} else {
				d.resolvedWS = filepath.Clean(d.r.Workspace)
			}
			d.resolvedWSOK = true
		}
		if resolvedTarget, err := filepath.EvalSymlinks(p); err == nil {
			if rel, err := filepath.Rel(d.resolvedWS, resolvedTarget); err == nil &&
				rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				ok = true
			}
		}
	}
	if d.fileExists == nil {
		d.fileExists = make(map[string]bool, 8)
	}
	d.fileExists[p] = ok
	return ok
}

func (d *doc) fileLink(raw string) (string, string) {
	workspace := d.r.Workspace
	if !filepath.IsAbs(workspace) || raw == "" || hasControl(raw) || len(raw) > 4096 || strings.Contains(raw, "://") {
		return "", ""
	}
	line := 0
	if idx := strings.LastIndexByte(raw, ':'); idx > 0 {
		if n, err := strconv.Atoi(raw[idx+1:]); err == nil && n > 0 {
			line = n
			raw = raw[:idx]
		}
	}
	p := raw
	if !filepath.IsAbs(p) {
		p = filepath.Join(workspace, p)
	}
	p = filepath.Clean(p)
	rel, err := filepath.Rel(workspace, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ""
	}
	if !d.workspaceFileExists(p) {
		return "", ""
	}
	u := (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String()
	params := ""
	if line > 0 {
		params = "line=" + strconv.Itoa(line)
	}
	return params, u
}

func (d *doc) markdownLink(dest string) (string, string, bool) {
	if u := safeURL(dest); u != "" {
		return "", u, false
	}
	if strings.ContainsAny(dest, "?\x00") {
		return "", "", false
	}
	if u, err := url.PathUnescape(dest); err == nil {
		dest = u
	}
	if idx := strings.IndexByte(dest, ':'); idx >= 0 {
		// Allow only a trailing ":<positive line number>" suffix on file paths;
		// reject all other schemes (javascript:, data:, etc.).
		if idx != strings.LastIndexByte(dest, ':') {
			return "", "", false
		}
		if n, err := strconv.Atoi(dest[idx+1:]); err != nil || n <= 0 {
			return "", "", false
		}
	}
	params, uri := d.fileLink(dest)
	return params, uri, uri != ""
}
