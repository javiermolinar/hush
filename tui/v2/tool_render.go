package v2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	maxToolInputBytes      = 32 << 10
	maxToolResultBytes     = 64 << 10
	maxToolInputLines      = 80
	maxLiveToolInputLines  = 30
	maxToolInputRows       = 80
	maxLiveToolInputRows   = 30
	maxToolOutputLines     = 40
	maxLiveToolOutputLines = 24
	maxToolOutputRows      = 48
	maxLiveToolOutputRows  = 24
	maxToggleEntries       = 512
)

var reSGR = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func toolToggleKey(callID string, ownerID sdk.ID, itemIdx int) string {
	if callID != "" {
		return "call:" + callID
	}
	return fmt.Sprintf("item:%s:%d", ownerID, itemIdx)
}

func messageHasText(msg sdk.Message) bool {
	for _, blk := range msg.Blocks {
		if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
			return true
		}
	}
	return false
}

func extractToolTarget(name, rawArgs string) string {
	if rawArgs == "" {
		return ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return ""
	}
	if name == "codemode" {
		if code, ok := args["code"].(string); ok {
			return firstCodePreviewLine(code)
		}
		return ""
	}
	for _, k := range []string{"path", "command", "query", "planId", "threadId", "prompt", "code"} {
		if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
			return text.OneLine(strings.TrimSpace(s))
		}
	}
	return ""
}

func firstCodePreviewLine(code string) string {
	firstNonEmpty := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(code, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if firstNonEmpty == "" {
			firstNonEmpty = trimmed
		}
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		return text.OneLine(trimmed)
	}
	if firstNonEmpty != "" {
		return text.OneLine(firstNonEmpty)
	}
	return ""
}

func extractToolResultText(msg sdk.Message) string {
	var b strings.Builder
	for _, blk := range msg.Blocks {
		if blk.Type != "text" || blk.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		rem := maxToolResultBytes - b.Len()
		if rem <= 0 {
			break
		}
		if len(blk.Text) > rem {
			b.WriteString(text.Limit(blk.Text, rem))
			break
		}
		b.WriteString(blk.Text)
	}
	return b.String()
}

func boundInput(s string) string {
	s = strings.TrimRight(s, "\r\n")
	if len(s) > maxToolInputBytes {
		return text.Limit(s, maxToolInputBytes)
	}
	return s
}

func extractToolInputCode(name, rawArgs string) (string, string) {
	if rawArgs == "" {
		return "", ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || len(args) == 0 {
		return "", ""
	}
	switch name {
	case "codemode":
		if code, ok := args["code"].(string); ok && strings.TrimSpace(code) != "" {
			return boundInput(code), "js"
		}
		return "", ""
	case "bash":
		if cmd, ok := args["command"].(string); ok && strings.TrimSpace(cmd) != "" {
			return boundInput(cmd), "sh"
		}
		return "", ""
	case "write":
		if content, ok := args["content"].(string); ok && content != "" {
			path, _ := args["path"].(string)
			return boundInput(content), langFromPath(path)
		}
		return "", ""
	case "edit":
		if diff := formatEditArgsDiff(args); diff != "" {
			return boundInput(diff), "diff"
		}
		return "", ""
	}
	if !hasRichToolArgs(args) {
		return "", ""
	}
	raw := rawArgs
	if len(raw) > maxToolInputBytes {
		return boundInput(raw), "json"
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(raw), "", "  "); err == nil && buf.Len() > 0 {
		return boundInput(buf.String()), "json"
	}
	return "", ""
}

func hasRichToolArgs(args map[string]any) bool {
	if len(args) > 1 {
		return true
	}
	for _, v := range args {
		switch x := v.(type) {
		case string:
			if strings.Contains(x, "\n") || len(x) > 80 {
				return true
			}
		case map[string]any, []any:
			return true
		}
	}
	return false
}

func formatEditArgsDiff(args map[string]any) string {
	var b strings.Builder
	writePair := func(oldText, newText string) {
		if oldText == "" && newText == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n---\n")
		}
		if oldText != "" {
			for line := range strings.SplitSeq(strings.ReplaceAll(oldText, "\r\n", "\n"), "\n") {
				b.WriteString("- ")
				b.WriteString(line)
				b.WriteByte('\n')
				if b.Len() > maxToolInputBytes {
					return
				}
			}
		}
		if newText != "" {
			for line := range strings.SplitSeq(strings.ReplaceAll(newText, "\r\n", "\n"), "\n") {
				b.WriteString("+ ")
				b.WriteString(line)
				b.WriteByte('\n')
				if b.Len() > maxToolInputBytes {
					return
				}
			}
		}
	}
	if edits, ok := args["edits"].([]any); ok {
		for _, item := range edits {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			oldStr, _ := m["oldText"].(string)
			newStr, _ := m["newText"].(string)
			writePair(oldStr, newStr)
			if b.Len() > maxToolInputBytes {
				break
			}
		}
	} else {
		oldStr, _ := args["oldText"].(string)
		newStr, _ := args["newText"].(string)
		writePair(oldStr, newStr)
	}
	return strings.TrimRight(b.String(), "\n")
}

func langFromPath(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts":
		return "ts"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".sh", ".bash", ".zsh", ".fish":
		return "sh"
	case ".py":
		return "py"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".md":
		return "md"
	case ".sql":
		return "sql"
	case ".rs":
		return "rs"
	case ".diff", ".patch":
		return "diff"
	default:
		return ""
	}
}

func hasExpandableToolContent(name, rawArgs string, hasResult bool) bool {
	if hasResult {
		return true
	}
	src, _ := extractToolInputCode(name, rawArgs)
	return src != ""
}

func capLines(source string, limit int, tail bool) (capped string, omitted int) {
	lines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	if len(lines) <= limit || limit <= 0 {
		return strings.Join(lines, "\n"), 0
	}
	omitted = len(lines) - limit
	if tail {
		return strings.Join(lines[omitted:], "\n"), omitted
	}
	return strings.Join(lines[:limit], "\n"), omitted
}

// cleanToolOutputLine strips harmless SGR color codes and resolves carriage-return
// progress overwrites while preserving non-SGR escapes for SafeText visualization.
func cleanToolOutputLine(line string) string {
	if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
		line = line[idx+1:]
	}
	if strings.Contains(line, "\x1b[") {
		line = reSGR.ReplaceAllString(line, "")
	}
	return text.SafeText(line)
}

func capScreenRows(rows []string, maxRows int, tail bool) ([]string, int) {
	if len(rows) <= maxRows || maxRows <= 0 {
		return rows, 0
	}
	omitted := len(rows) - maxRows
	if tail {
		return rows[omitted:], omitted
	}
	return rows[:maxRows], omitted
}

// renderToolDetailLines renders the expanded input code/command and output for
// one tool call, indented by 2 spaces and bounded to availW cells and fixed
// screen-row budgets.
func renderToolDetailLines(md markdown.Renderer, pal *theme.Palette, availW int, name, rawArgs, resultText string, failed, live bool) []string {
	innerW := max(8, availW-2)
	var out []string

	if src, lang := extractToolInputCode(name, rawArgs); src != "" {
		lineLimit := maxToolInputLines
		rowLimit := maxToolInputRows
		if live {
			lineLimit = maxLiveToolInputLines
			rowLimit = maxLiveToolInputRows
		}
		body, omittedLines := capLines(src, lineLimit, live)
		codeMD := md
		codeMD.CanRun = false
		var codeRows []string
		if innerW >= 16 {
			for _, line := range codeMD.RenderCode(body, lang, innerW, false) {
				codeRows = append(codeRows, "  "+text.Cut(line, innerW))
			}
		} else {
			for _, line := range text.Wrap(pal.Ink(theme.RoleSecondary, text.SafeText(body)), innerW) {
				codeRows = append(codeRows, "  "+line)
			}
		}
		codeRows, omittedRows := capScreenRows(codeRows, rowLimit, live)
		if live && (omittedLines > 0 || omittedRows > 0) {
			out = append(out, "  "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("… %d earlier lines", omittedLines+omittedRows)))
		}
		out = append(out, codeRows...)
		if !live && (omittedLines > 0 || omittedRows > 0) {
			out = append(out, "  "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("… +%d more lines", omittedLines+omittedRows)))
		}
	}

	trimmedOut := strings.TrimRight(resultText, "\r\n")
	if trimmedOut != "" {
		lineLimit := maxToolOutputLines
		rowLimit := maxToolOutputRows
		if live {
			lineLimit = maxLiveToolOutputLines
			rowLimit = maxLiveToolOutputRows
		}
		body, omittedLines := capLines(trimmedOut, lineLimit, live)
		label, labelRole, textRole := "output", theme.RoleQuiet, theme.RoleQuiet
		if failed {
			label, labelRole, textRole = "error", theme.RoleError, theme.RoleError
		} else if live {
			label, labelRole, textRole = "live output", theme.RoleLive, theme.RoleSecondary
		}
		out = append(out, "  "+pal.Ink(labelRole, label))
		var outRows []string
		if name == "edit" && innerW >= 16 && (strings.HasPrefix(body, "@@") || strings.HasPrefix(body, "diff ")) {
			codeMD := md
			codeMD.CanRun = false
			for _, line := range codeMD.RenderCode(body, "diff", innerW, false) {
				outRows = append(outRows, "  "+text.Cut(line, innerW))
			}
		} else {
			for rawLine := range strings.SplitSeq(body, "\n") {
				safe := cleanToolOutputLine(rawLine)
				if safe == "" {
					outRows = append(outRows, "")
					continue
				}
				for _, wrapped := range text.Wrap(pal.Ink(textRole, safe), innerW) {
					outRows = append(outRows, "  "+wrapped)
				}
			}
		}
		outRows, omittedRows := capScreenRows(outRows, rowLimit, live)
		if live && (omittedLines > 0 || omittedRows > 0) {
			out = append(out, "  "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("… %d earlier lines", omittedLines+omittedRows)))
		}
		out = append(out, outRows...)
		if !live && (omittedLines > 0 || omittedRows > 0) {
			out = append(out, "  "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("… +%d more lines", omittedLines+omittedRows)))
		}
	}
	return out
}
