package backendstart

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRunSupervisedPATH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/parent-bin")

	const token = "00000000-0000-0000-0000-000000000000"
	agent := filepath.Join(home, ".hush")
	if err := os.Mkdir(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, serviceClaim), []byte(`{"token":"`+token+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(home, "node")
	if err := os.WriteFile(node, []byte("#!/bin/sh\nprintf '%s' \"$PATH\" > backend-path\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{token, node, filepath.Join(home, "bundle.mjs"), filepath.Join(home, "keyring-helper")}
	if code := RunSupervised(t.Context(), args, io.Discard); code != 0 {
		t.Fatalf("RunSupervised exit code = %d", code)
	}
	got, err := os.ReadFile(filepath.Join(home, "backend-path"))
	if err != nil {
		t.Fatal(err)
	}
	want := "/usr/bin:/bin"
	if runtime.GOOS == "darwin" {
		want = "/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin"
	}
	if string(got) != want {
		t.Errorf("backend PATH = %q, want %q", got, want)
	}
}
