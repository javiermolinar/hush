package setup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuardedBlockIsSafeAndIdempotentForEachShell(t *testing.T) {
	dir := "/Users/me/.local/bin"
	for _, shell := range []string{"fish", "zsh", "bash"} {
		block := guardedBlock(shell, dir)
		if !strings.Contains(block, dir) {
			t.Errorf("%s block does not mention %s:\n%s", shell, dir, block)
		}
		if !strings.Contains(block, guardStart) {
			t.Errorf("%s block is not marked with the guard", shell)
		}
		// The block must gate on the directory existing and on PATH membership.
		if !strings.Contains(block, "-d") && !strings.Contains(block, "test -d") {
			t.Errorf("%s block does not check that the directory exists:\n%s", shell, block)
		}
		if !strings.Contains(block, "PATH") {
			t.Errorf("%s block never sets PATH", shell)
		}
	}
}

func TestApplyPlanAppendsOnceAndBacksUp(t *testing.T) {
	home := t.TempDir()
	rc := filepath.Join(home, ".zshrc")
	original := "export FOO=bar\n"
	if err := os.WriteFile(rc, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(rc)
	if err != nil {
		t.Fatal(err)
	}
	plan := shellPlan{shell: "zsh", file: rc, dir: filepath.Join(home, ".local", "bin"), change: guardedBlock("zsh", filepath.Join(home, ".local", "bin"))}

	changed, backup, err := applyPlan(plan)
	if err != nil || !changed {
		t.Fatalf("first apply = %v, %v", changed, err)
	}
	if backup == "" {
		t.Fatal("no backup was made")
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != original {
		t.Fatalf("backup = %q, %v", data, err)
	}
	after, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), original) || !strings.Contains(string(after), guardStart) {
		t.Fatalf("appended file = %q", after)
	}
	info, err := os.Stat(rc)
	if err != nil || info.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("file mode changed from %v to %v", before.Mode(), info.Mode())
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		t.Fatalf("file mode gained special bits: %v", info.Mode())
	}
	// A second run changes nothing and makes no second backup.
	again, _, err := applyPlan(plan)
	if err != nil || again {
		t.Fatalf("second apply = %v, %v", again, err)
	}
	final, _ := os.ReadFile(rc)
	if string(final) != string(after) {
		t.Fatal("second apply duplicated the block")
	}
}

func TestApplyPlanCreatesMissingFile(t *testing.T) {
	home := t.TempDir()
	rc := filepath.Join(home, ".zshrc")
	plan := shellPlan{shell: "zsh", file: rc, dir: filepath.Join(home, ".local", "bin"), change: guardedBlock("zsh", filepath.Join(home, ".local", "bin"))}
	changed, backup, err := applyPlan(plan)
	if err != nil || !changed || backup != "" {
		t.Fatalf("apply of a missing file = %v, %q, %v", changed, backup, err)
	}
	if data, err := os.ReadFile(rc); err != nil || string(data) != plan.change {
		t.Fatalf("new file = %q, %v", data, err)
	}
}

func TestApplyPlanRefusesUnparsableFile(t *testing.T) {
	home := t.TempDir()
	for name, content := range map[string]string{
		"binary":       "abc\x00def",
		"unterminated": "echo hi \\\n",
		"openheredoc":  "cat <<EOF\nhello\n",
	} {
		t.Run(name, func(t *testing.T) {
			rc := filepath.Join(home, name+".sh")
			if err := os.WriteFile(rc, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			plan := shellPlan{shell: "bash", file: rc, dir: "/d", change: guardedBlock("bash", "/d")}
			_, _, err := applyPlan(plan)
			var setupErr *Error
			if !errors.As(err, &setupErr) || setupErr.Code != CodeShellFileUnparsable {
				t.Fatalf("unparsable %s = %v", name, err)
			}
			got, _ := os.ReadFile(rc)
			if string(got) != content {
				t.Fatalf("file was modified: %q", got)
			}
			if _, statErr := os.Stat(rc + ".hush-backup"); statErr == nil {
				t.Fatal("backup made for a refused file")
			}
		})
	}
}

func TestGuardedBlockQuotesTrickyDirectories(t *testing.T) {
	dir := "/Users/me/it's a dir/bin"
	block := guardedBlock("fish", dir)
	if !strings.Contains(block, `'/Users/me/it\'s a dir/bin'`) {
		t.Fatalf("fish quoting is wrong:\n%s", block)
	}
	if quoted := fishQuote(dir); quoted != `'/Users/me/it\'s a dir/bin'` {
		t.Fatalf("fishQuote = %s", quoted)
	}
}

func TestCompleteShellFile(t *testing.T) {
	for _, tc := range []struct {
		shell string
		text  string
		ok    bool
	}{
		{"bash", "export A=1\n", true},
		{"bash", "", true},
		{"bash", "cat <<EOF\nhi\n", false},
		{"bash", "cat <<EOF\nhi\nEOF\n", true},
		{"bash", "cat <<< text\n", true},
		{"bash", "echo hi \\\n", false},
		{"bash", "# comment \\\n", true},
		{"fish", "cat <<EOF\nhi\n", true}, // fish has no heredocs
		{"zsh", "cat <<'END'\nhi\nEND\n", true},
	} {
		if got := completeShellFile(tc.shell, []byte(tc.text)); got != tc.ok {
			t.Errorf("completeShellFile(%s, %q) = %v, want %v", tc.shell, tc.text, got, tc.ok)
		}
	}
}

func TestShellFilePaths(t *testing.T) {
	home := "/Users/me"
	if got := shellFile("fish", home); got != "/Users/me/.config/fish/config.fish" {
		t.Errorf("fish file = %s", got)
	}
	if got := shellFile("zsh", home); got != "/Users/me/.zshrc" {
		t.Errorf("zsh file = %s", got)
	}
	if got := shellFile("bash", home); got != "/Users/me/.bashrc" {
		t.Errorf("bash file = %s", got)
	}
}

func TestProbeInPathUsesLoginShell(t *testing.T) {
	home := t.TempDir()
	fish, err := exec.LookPath("fish")
	if err != nil {
		if _, statErr := os.Stat("/usr/local/bin/fish"); statErr == nil {
			fish = "/usr/local/bin/fish"
		} else {
			t.Skip("fish is not installed")
		}
	}
	dir := "/it/is/there"
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	if present, err := probeInPath(t.Context(), "fish", fish, dir, home); err != nil || !present {
		t.Fatalf("present dir: %v, %v", present, err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	if present, err := probeInPath(t.Context(), "fish", fish, dir, home); err != nil || present {
		t.Fatalf("absent dir: %v, %v", present, err)
	}
}

func TestProbeInPathTimeoutIsAnError(t *testing.T) {
	home := t.TempDir()
	hanging := filepath.Join(home, "hang")
	if err := os.WriteFile(hanging, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	orig := planTimeout
	planTimeout = 200 * time.Millisecond
	t.Cleanup(func() { planTimeout = orig })
	start := time.Now()
	if _, err := probeInPath(t.Context(), "fish", hanging, "/d", home); err == nil {
		t.Fatal("expected a probe error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("probe did not respect its timeout: %v", elapsed)
	}
}

func TestShellName(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string
		ok   bool
	}{
		{"/opt/homebrew/bin/fish", "fish", true},
		{"/bin/zsh", "zsh", true},
		{"/bin/bash", "bash", true},
		{"/bin/sh", "", false},
		{"", "", false},
	} {
		if got, ok := shellName(tc.path); got != tc.want || ok != tc.ok {
			t.Errorf("shellName(%q) = %q, %v", tc.path, got, ok)
		}
	}
}
