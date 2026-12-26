package v2

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/markdown"
)

const (
	oscLinkPrefix = "\x1b]8;"
	oscST         = "\x1b\\"
)

type linkTarget struct {
	url  string
	path string
	line int
}

// linkAt inspects a rendered ANSI line and returns the active OSC 8 link
// payload ("params;uri") covering visual cell x, or "" if none.
func linkAt(line string, x int) string {
	if x < 0 || !strings.Contains(line, oscLinkPrefix) {
		return ""
	}
	var state byte
	col, link := 0, ""
	for line != "" {
		seq, w, n, next := ansi.DecodeSequence(line, state, nil)
		if n <= 0 {
			break
		}
		if body, ok := strings.CutPrefix(seq, oscLinkPrefix); ok {
			link = strings.TrimSuffix(strings.TrimSuffix(body, "\x07"), oscST)
			if link == ";" {
				link = ""
			}
		} else if w > 0 {
			if x >= col && x < col+w {
				return link
			}
			col += w
		}
		state, line = next, line[n:]
	}
	return ""
}

func decodeLink(link string) linkTarget {
	params, uri, ok := strings.Cut(link, ";")
	if !ok || uri == "" {
		return linkTarget{}
	}
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" && u.Host == "" && u.User == nil && filepath.IsAbs(u.Path) && strings.IndexFunc(u.Path, unicode.IsControl) < 0 {
		line, _ := strconv.Atoi(strings.TrimPrefix(params, "line="))
		return linkTarget{path: u.Path, line: line}
	}
	if u, err := url.Parse(uri); err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "mailto") && u.User == nil {
		return linkTarget{url: uri}
	}
	return linkTarget{}
}

func browserOpenerCmd(ctx context.Context, rawURL string) *exec.Cmd {
	if runtime.GOOS == "darwin" {
		return exec.CommandContext(ctx, "open", rawURL)
	}
	return exec.CommandContext(ctx, "xdg-open", rawURL)
}

// parseCommandArgs splits a shell-style $VISUAL/$EDITOR command while honoring
// single/double quotes and backslash escapes so paths with spaces work.
func parseCommandArgs(value string) []string {
	var args []string
	var word strings.Builder
	var quote rune
	present, escaped := false, false
	for _, c := range value {
		switch {
		case escaped:
			word.WriteRune(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped, present = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote, present = c, true
		case unicode.IsSpace(c):
			if present {
				args = append(args, word.String())
				word.Reset()
				present = false
			}
		default:
			word.WriteRune(c)
			present = true
		}
	}
	if present {
		args = append(args, word.String())
	}
	return args
}

func configuredEditorArgs() []string {
	v := os.Getenv("VISUAL")
	if v == "" {
		v = os.Getenv("EDITOR")
	}
	if v == "" {
		return nil
	}
	return parseCommandArgs(v)
}

// editorExecCmd builds an editor command. Known GUI editors run detached;
// unknown editors default to terminal=true (tea.ExecProcess) so they never hang
// headless without a TTY.
func editorExecCmd(ctx context.Context, args []string, path string, line int) (*exec.Cmd, bool) {
	argv := append([]string(nil), args[1:]...)
	name := strings.ToLower(filepath.Base(args[0]))
	switch name {
	case "code", "code-insiders", "codium", "cursor":
		if line > 0 {
			return exec.CommandContext(ctx, args[0], append(argv, "--goto", fmt.Sprintf("%s:%d", path, line))...), false
		}
		return exec.CommandContext(ctx, args[0], append(argv, path)...), false
	case "subl", "sublime_text", "zed", "mate", "bbedit", "nova":
		if line > 0 && (name == "subl" || name == "sublime_text" || name == "zed") {
			path = fmt.Sprintf("%s:%d", path, line)
		}
		return exec.CommandContext(ctx, args[0], append(argv, path)...), false
	case "hx", "helix":
		if line > 0 {
			path = fmt.Sprintf("%s:%d", path, line)
		}
		return exec.CommandContext(ctx, args[0], append(argv, path)...), true
	case "vi", "vim", "nvim", "lvim", "nano", "emacs", "micro", "kak", "ne", "joe", "vis", "mg", "mcedit":
		if line > 0 {
			argv = append(argv, fmt.Sprintf("+%d", line))
		}
		return exec.CommandContext(ctx, args[0], append(argv, path)...), true
	default:
		return exec.CommandContext(ctx, args[0], append(argv, path)...), true
	}
}

// validateRegularWorkspaceFile resolves symlinks and confirms target is an
// existing regular file strictly contained inside workDir.
func validateRegularWorkspaceFile(path, workDir string) (string, os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, fmt.Errorf("file not found: %s", filepath.Base(path))
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, errors.New("refusing to open non-regular file")
	}
	if workDir != "" {
		resolvedRoot, err := filepath.EvalSymlinks(workDir)
		if err != nil {
			resolvedRoot = filepath.Clean(workDir)
		}
		rel, err := filepath.Rel(resolvedRoot, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", nil, errors.New("symlink target escapes workspace")
		}
	}
	return resolved, info, nil
}

// Edge messages for transcript link clicks.
type CopyCodeBlockMsg struct {
	EntryID sdk.ID
	MsgIdx  int
	Index   int
}
type RunCodeBlockMsg struct {
	ThreadID sdk.ID
	EntryID  sdk.ID
	MsgIdx   int
	Index    int
}
type OpenFileLinkMsg struct {
	Path string
	Line int
}
type OpenURLLinkMsg struct {
	URL string
}
type linkOpenResultMsg struct {
	label          string
	returnedFromUI bool
	err            error
}
type paneRunResultMsg struct {
	threadID sdk.ID
	err      error
}

func openURLCmd(ctx context.Context, rawURL string, hook func(context.Context, string) error) tea.Cmd {
	return func() tea.Msg {
		if hook != nil {
			return linkOpenResultMsg{label: rawURL, err: hook(ctx, rawURL)}
		}
		return linkOpenResultMsg{label: rawURL, err: browserOpenerCmd(ctx, rawURL).Run()}
	}
}

func openFileCmd(ctx context.Context, path string, line int, workDir string, hook func(context.Context, string, int) error) tea.Cmd {
	if hook != nil {
		return func() tea.Msg {
			return linkOpenResultMsg{label: filepath.Base(path), err: hook(ctx, path, line)}
		}
	}
	// Resolve symlinks and verify regular file inside workspace before launching anything.
	resolved, info, err := validateRegularWorkspaceFile(path, workDir)
	if err != nil {
		return func() tea.Msg {
			return linkOpenResultMsg{label: filepath.Base(path), err: err}
		}
	}
	args := configuredEditorArgs()
	if len(args) > 0 {
		cmd, terminal := editorExecCmd(ctx, args, resolved, line)
		if workDir != "" {
			if di, err := os.Stat(workDir); err == nil && di.IsDir() {
				cmd.Dir = workDir
			}
		}
		if terminal {
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return linkOpenResultMsg{label: filepath.Base(resolved), returnedFromUI: true, err: err}
			})
		}
		return func() tea.Msg {
			return linkOpenResultMsg{label: filepath.Base(resolved), err: cmd.Run()}
		}
	}
	// No $VISUAL/$EDITOR: never execute workspace files via bare `open`/`xdg-open`.
	if runtime.GOOS == "darwin" {
		return func() tea.Msg {
			// `open -t` opens in the default text editor instead of executing scripts/bundles.
			return linkOpenResultMsg{label: filepath.Base(resolved), err: exec.CommandContext(ctx, "open", "-t", resolved).Run()}
		}
	}
	if info.Mode()&0o111 != 0 || strings.EqualFold(filepath.Ext(resolved), ".desktop") {
		return func() tea.Msg {
			return linkOpenResultMsg{label: filepath.Base(resolved), err: errors.New("set $EDITOR to open executable or desktop files safely")}
		}
	}
	return func() tea.Msg {
		return linkOpenResultMsg{label: filepath.Base(resolved), err: exec.CommandContext(ctx, "xdg-open", resolved).Run()}
	}
}

// CodeBlockByRef extracts the index-th fenced code block from a specific assistant
// message in an entry, matching the exact message index & SafeText parsing used during render.
func CodeBlockByRef(store *Store, entryID sdk.ID, msgIdx, index int) string {
	blk, ok := CodeBlockWithLangByRef(store, entryID, msgIdx, index)
	if !ok {
		return ""
	}
	return blk.Code
}

// CodeBlockWithLangByRef extracts the index-th code block and its normalized
// lowercase language tag from a specific assistant message in an entry.
func CodeBlockWithLangByRef(store *Store, entryID sdk.ID, msgIdx, index int) (markdown.CodeBlock, bool) {
	for _, e := range store.Entries() {
		if e.ID != entryID {
			continue
		}
		if msgIdx < 0 || msgIdx >= len(e.Messages) {
			return markdown.CodeBlock{}, false
		}
		msg := e.Messages[msgIdx]
		if msg.Role != "assistant" {
			return markdown.CodeBlock{}, false
		}
		var textParts []string
		for _, blk := range msg.Blocks {
			if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
				textParts = append(textParts, blk.Text)
			}
		}
		if len(textParts) == 0 {
			return markdown.CodeBlock{}, false
		}
		blocks := markdown.ExtractCodeBlocksWithLang(strings.Join(textParts, "\n\n"))
		if index >= 0 && index < len(blocks) {
			return blocks[index], true
		}
	}
	return markdown.CodeBlock{}, false
}
