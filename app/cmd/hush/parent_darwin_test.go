package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestParentCommand(t *testing.T) {
	// Keep a known shell alive while reading its command name.
	cmd := exec.CommandContext(t.Context(), "/bin/zsh", "-f", "-c", "read line")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer in.Close()
	if got := parentCommand(t.Context(), cmd.Process.Pid); shellFact(strings.TrimSpace(got)) != "zsh" {
		t.Fatalf("expected zsh, got %q", got)
	}
}
