package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// planTimeout bounds a login-shell PATH probe (fish -l -c, or a shell startup).
var planTimeout = 8 * time.Second

// shellPlan is the edit that would make dir resolvable in one shell.
type shellPlan struct {
	shell     string
	shellPath string
	file      string
	change    string // exact text to show: the line or block appended
	dir       string
}

// probeInPath asks the login shell whether dir is already on PATH. It never
// writes anything; a shell that cannot answer is reported, not guessed about.
// shellPath is the login shell's absolute path (from dscl), so the probe does
// not depend on the caller's PATH containing it.
func probeInPath(ctx context.Context, shell, shellPath, dir, home string) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()
	binary := shellPath
	if binary == "" {
		binary = shell
	}
	var cmd *exec.Cmd
	switch shell {
	case "fish":
		// `contains -i` exits 0 only when the exact dir is an element of $PATH.
		cmd = exec.CommandContext(probe, binary, "-l", "-c", "contains -i -- "+fishQuote(dir)+" $PATH")
	case "zsh", "bash":
		// The file we edit is read by interactive shells: zsh by ~/.zshrc,
		// bash by ~/.bashrc. Probe the way the user's terminal starts so the
		// answer matches what they get; bash reads ~/.bashrc only when
		// interactive, and zsh always reads ~/.zshrc.
		cmd = exec.CommandContext(probe, binary, "-l", "-i", "-c", `case ":$PATH:" in *":"`+strings.ReplaceAll(dir, `"`, `\"`)+`":*) exit 0;; esac; exit 1`)
	default:
		return false, failure(CodeUnsupportedShell, "%s is not a supported login shell", shell)
	}
	cmd.Dir = home
	// Keep the user's PATH so resolution order matches their terminal: a
	// directory later in a sanitized PATH would look absent when it is not.
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TERM=dumb"}
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Run(); err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) && exited.ExitCode() == 1 {
			return false, nil
		}
		return false, failure(CodeShellProbeFailed, "could not check PATH in %s: %v", shell, err)
	}
	return true, nil
}

// guardStart is the marker that opens the guarded block. A file already
// containing it was written by us; appending again would duplicate it.
const guardStart = "# Added by hush setup: put the hush command on PATH"

// planShellPath computes (without writing) the exact guarded edit for shell.
func planShellPath(ctx context.Context, shell, shellPath, dir, home string) (shellPlan, bool, error) {
	inPath, err := probeInPath(ctx, shell, shellPath, dir, home)
	if err != nil {
		return shellPlan{}, false, err
	}
	if inPath {
		return shellPlan{shell: shell, shellPath: shellPath, dir: dir}, true, nil
	}
	file := shellFile(shell, home)
	plan := shellPlan{shell: shell, shellPath: shellPath, file: file, dir: dir}
	plan.change = guardedBlock(shell, dir)
	return plan, false, nil
}

// shellFile is the startup file the wizard edits for shell.
func shellFile(shell, home string) string {
	switch shell {
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish")
	case "zsh":
		return filepath.Join(home, ".zshrc")
	case "bash":
		return filepath.Join(home, ".bashrc")
	}
	return ""
}

// guardedBlock is the edit appended to a startup file. The directory is added
// only if it exists and is not already on PATH, so repeating it is harmless.
func guardedBlock(shell, dir string) string {
	q := fishQuote(dir)
	switch shell {
	case "fish":
		// fish_add_path is idempotent, but only available on fish 3.2+; the
		// guarded line works on every version and is what the wizard shows.
		return guardStart + "\n" +
			"# It only adds ~/.local/bin when it exists and is not already on PATH.\n" +
			"if test -d " + q + "; and not contains -- " + q + " $PATH\n" +
			"    set -gx PATH " + q + " $PATH\n" +
			"end\n"
	case "zsh", "bash":
		return guardStart + "\n" +
			"# It only adds the directory when it exists and is not already on PATH.\n" +
			"if [ -d \"" + dir + "\" ]; then\n" +
			"  case \":$PATH:\" in\n" +
			"    *:\"" + dir + "\":*) ;;\n" +
			"    *) PATH=\"" + dir + ":$PATH\"; export PATH ;;\n" +
			"  esac\n" +
			"fi\n"
	}
	return ""
}

// fishQuote single-quotes a literal for fish, where a backslash only escapes
// \ and ' inside single quotes.
func fishQuote(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

// applyPlan appends the guarded block to the file, backing it up first. It is
// idempotent: a file that already contains the guard is left untouched. A
// file that exists but cannot be read as text is refused, never rewritten.
func applyPlan(plan shellPlan) (changed bool, backup string, err error) {
	if plan.file == "" || plan.change == "" {
		return false, "", nil
	}
	data, readErr := os.ReadFile(plan.file)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, "", failure(CodeShellFileUnreadable, "could not read %s: %v", plan.file, readErr)
	}
	if exists && containsGuard(data) {
		return false, "", nil // already applied
	}
	if exists && !looksLikeText(data) {
		return false, "", failure(CodeShellFileUnparsable, "%s is not a text file; it was not modified", plan.file)
	}
	if exists && !completeShellFile(plan.shell, data) {
		return false, "", failure(CodeShellFileUnparsable, "%s could not be parsed safely; it was not modified", plan.file)
	}
	if backup, err = backupFile(plan.file, exists, data); err != nil {
		return false, "", err
	}
	body := append([]byte{}, data...)
	if len(body) > 0 && body[len(body)-1] != '\n' {
		body = append(body, '\n')
	}
	if len(body) > 0 {
		body = append(body, '\n') // separate the block from existing content
	}
	body = append(body, plan.change...)
	if err := writeFile(plan.file, body); err != nil {
		return false, backup, err
	}
	return true, backup, nil
}

func containsGuard(data []byte) bool {
	return strings.Contains(string(data), guardStart)
}

// looksLikeText rejects binary content. A shell startup file is UTF-8 text;
// a NUL byte or invalid UTF-8 is a sign we misread the path.
func looksLikeText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	return strings.ToValidUTF8(string(data), "") == string(data)
}

// completeShellFile is a cheap structural check: the file must not end inside
// an unterminated heredoc or a trailing backslash line continuation, which
// appending to would silently change the meaning of the existing file.
func completeShellFile(shell string, data []byte) bool {
	text := string(data)
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 0 && strings.HasSuffix(lines[len(lines)-1], "\\") &&
		!shellCommentLine(lines[len(lines)-1]) {
		return false
	}
	if terminator := heredocTerminator(lines, shell == "fish"); terminator != "" {
		// The delimiter is still open: the last heredoc was never closed.
		return false
	}
	return true
}

func shellCommentLine(line string) bool {
	trim := strings.TrimSpace(line)
	return strings.HasPrefix(trim, "#")
}

// heredocTerminator returns the delimiter of a heredoc still open at the end
// of lines, or "". A false positive only refuses the edit, while a false
// negative could corrupt the file, so this errs toward refusing.
func heredocTerminator(lines []string, fish bool) string {
	if fish {
		return "" // fish has no << heredocs
	}
	open := ""
	for _, line := range lines {
		if open != "" {
			if strings.TrimSpace(line) == open {
				open = ""
			}
			continue
		}
		if shellCommentLine(line) {
			continue
		}
		fields := strings.Fields(line)
		for i, token := range fields {
			idx := strings.Index(token, "<<")
			if idx < 0 {
				continue
			}
			rest := token[idx+2:]
			if strings.HasPrefix(rest, "<") {
				continue // here-string (bash), not a heredoc
			}
			rest = strings.TrimLeft(rest, "-")
			rest = strings.Trim(rest, `'"`)
			if rest == "" && i+1 < len(fields) {
				rest = strings.Trim(fields[i+1], `'"`)
			}
			if rest != "" {
				open = rest
			}
		}
	}
	return open
}

// backupFile copies an existing file beside itself before it is changed. A
// missing file needs no backup: there is nothing to restore.
func backupFile(path string, exists bool, data []byte) (string, error) {
	if !exists {
		return "", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", failure(CodeShellFileUnreadable, "could not inspect %s: %v", path, err)
	}
	backup := path + ".hush-backup"
	// Never overwrite the first backup: that is the file to restore by hand.
	if _, err := os.Lstat(backup); err == nil {
		backup = path + ".hush-backup-" + fmt.Sprint(time.Now().UnixNano())
	}
	if err := os.WriteFile(backup, data, info.Mode().Perm()); err != nil {
		return "", failure(CodeShellFileUnwritable, "could not back up %s: %v", path, err)
	}
	return backup, nil
}

// writeFile replaces path atomically with the same permissions it had, or 0600
// for a new file. The directory must already exist or be creatable.
func writeFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return failure(CodeShellFileUnwritable, "could not create %s: %v", dir, err)
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".hush-setup-*")
	if err != nil {
		return failure(CodeShellFileUnwritable, "could not write %s: %v", path, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return failure(CodeShellFileUnwritable, "could not write %s: %v", path, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return failure(CodeShellFileUnwritable, "could not write %s: %v", path, err)
	}
	if err := tmp.Close(); err != nil {
		return failure(CodeShellFileUnwritable, "could not write %s: %v", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return failure(CodeShellFileUnwritable, "could not replace %s: %v", path, err)
	}
	return nil
}
