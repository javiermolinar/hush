package pane

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/javiermolinar/hush/sdk"
)

// ViewLaunch builds the same attach-only argv for direct and model pane actions.
// The executable and backend attachment must come from the interactive client.
func ViewLaunch(exe string, attachment sdk.PaneAttachment, view sdk.PaneLaunch) (Launch, error) {
	if !filepath.IsAbs(exe) || !filepath.IsAbs(attachment.Socket) || attachment.Epoch == "" {
		return Launch{}, sdk.ErrProtocol
	}
	var args []string
	switch view.Mode {
	case "hush":
		args = []string{"--local"}
	case "thread":
		if !view.ThreadID.Valid() {
			return Launch{}, sdk.ErrProtocol
		}
		args = []string{"--local", "--thread", string(view.ThreadID)}
	default:
		return Launch{}, sdk.ErrProtocol
	}
	return Launch{Mode: LaunchArgv, Program: exe, Args: append(args, "--socket", attachment.Socket, "--pane-epoch", attachment.Epoch)}, nil
}

func resolveUserShell() string {
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		return "/bin/sh"
	}
	if _, err := exec.LookPath(shell); err != nil {
		return "/bin/sh"
	}
	return shell
}

func isPOSIXShell(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "mksh":
		return true
	default:
		return false
	}
}

// TerminalLaunch starts a local interactive shell, optionally executing an
// initial command before returning control to the interactive prompt. Use argv
// so even adapters without a native cwd parameter honor the pinned cwd.
func TerminalLaunch(text string) Launch {
	shell := resolveUserShell()
	if text == "" {
		return Launch{Mode: LaunchArgv, Program: shell, Args: []string{"-i"}}
	}
	// A leading space protects eval from option-like text without relying on
	// support for eval -- (absent in dash).
	switch filepath.Base(shell) {
	case "fish":
		return Launch{Mode: LaunchArgv, Program: shell, Args: []string{"-i", "--init-command=" + text}}
	case "bash", "zsh", "sh", "dash", "ash", "ksh", "mksh":
		return Launch{Mode: LaunchArgv, Program: shell, Args: []string{"-i", "-c", `eval " $1"; exec "$0" -i`, shell, text}}
	default:
		return Launch{Mode: LaunchArgv, Program: "/bin/sh", Args: []string{"-i", "-c", `eval " $1"; exec "$2" -i`, "hush-pane", text, shell}}
	}
}

func lookPathAbs(name string) (string, bool) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil && filepath.IsAbs(path) {
			return path, true
		}
	}
	return "", false
}

// CommandTerminalLaunch builds an interactive pane launch for a code-block
// command tagged with lang. When lang names a specific shell dialect that
// differs from $SHELL (for example a bash block on a fish user, or a fish
// block on a zsh user), it runs the command with that shell rather than
// feeding incompatible syntax to $SHELL.
func CommandTerminalLaunch(text, lang string) (Launch, error) {
	userShell := resolveUserShell()
	userBase := filepath.Base(userShell)
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" || lang == "shell" || lang == userBase || (lang == "sh" && isPOSIXShell(userBase)) {
		return TerminalLaunch(text), nil
	}
	switch {
	case lang == "fish":
		fishPath, ok := lookPathAbs("fish")
		if !ok {
			return Launch{}, fmt.Errorf("shell %q is not installed", lang)
		}
		return Launch{Mode: LaunchArgv, Program: fishPath, Args: []string{"-i", "--init-command=" + text}}, nil
	case isPOSIXShell(lang):
		targetPath, ok := lookPathAbs(lang)
		if !ok {
			if lang == "sh" {
				targetPath = "/bin/sh"
			} else {
				return Launch{}, fmt.Errorf("shell %q is not installed", lang)
			}
		}
		return Launch{Mode: LaunchArgv, Program: targetPath, Args: []string{"-i", "-c", `eval " $1"; exec "$2" -i`, targetPath, text, userShell}}, nil
	default:
		return Launch{}, fmt.Errorf("unsupported command shell %q", lang)
	}
}
