package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/javiermolinar/hush/app/internal/filelist"
	"github.com/javiermolinar/hush/app/internal/keyring"
)

// Re-exec this command's test binary: private modes must dispatch before
// test main, just as they dispatch before normal CLI startup. Empty input
// is malformed for keyring (no platform lookup) but normal EOF for filelist.
func TestPrivatePipeDispatch(t *testing.T) {
	if os.Getenv("HUSH_TEST_PIPE_CHILD") == "1" {
		t.Fatal("private helper fell through to main")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, arg     string
		stdin, stdout bool
		want          int
	}{
		{"keyring-empty", keyring.HelperArg, true, true, 2},
		{"filelist-eof", filelist.HelperArg, true, true, 0},
		{"non-pipe-input", filelist.HelperArg, false, true, 2},
		{"non-pipe-output", filelist.HelperArg, true, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, tc.arg)
			cmd.Env = []string{"HUSH_TEST_PIPE_CHILD=1"}
			// Nil streams use the null device; buffers force pipes.
			var stdout, stderr bytes.Buffer
			if tc.stdin {
				cmd.Stdin = bytes.NewReader(nil)
			}
			if tc.stdout {
				cmd.Stdout = &stdout
			}
			cmd.Stderr = &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.want || stdout.Len()+stderr.Len() != 0 {
				t.Fatalf("expected silent exit %d, got %v (%d stdout, %d stderr bytes)", tc.want, err, stdout.Len(), stderr.Len())
			}
		})
	}
}
