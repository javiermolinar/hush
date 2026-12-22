package pane

import (
	"os"
	"os/exec"
	"path/filepath"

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

// Start a local interactive shell, optionally executing an initial command
// before returning control to the interactive prompt. Use argv so even
// adapters without a native cwd parameter honor the pinned cwd.
func terminalLaunch(text string) Launch {
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		shell = "/bin/sh"
	} else if _, err := exec.LookPath(shell); err != nil {
		shell = "/bin/sh"
	}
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
