package backendstart

import (
	"strings"
	"testing"
)

func TestResolveTargetValidatesSocketPathLength(t *testing.T) {
	limit := unixSocketPathLimit()
	valid := strings.Repeat("s", limit-1)
	if _, err := resolveTarget(Options{Socket: valid}); err != nil {
		t.Fatalf("maximum usable socket path rejected: %v", err)
	}
	for _, socket := range []string{strings.Repeat("s", limit), strings.Repeat("s", limit+1)} {
		if _, err := resolveTarget(Options{Socket: socket}); err == nil || !strings.Contains(err.Error(), "shorter HOME or --socket") {
			t.Fatalf("overlong socket path (%d bytes) error = %v", len(socket), err)
		}
	}
}

func TestResolveTargetRejectsOverlongDefaultHome(t *testing.T) {
	limit := unixSocketPathLimit()
	t.Setenv("HOME", "/"+strings.Repeat("h", limit))
	if _, err := resolveTarget(Options{}); err == nil || !strings.Contains(err.Error(), "unix socket path") {
		t.Fatalf("overlong default socket path error = %v", err)
	}
}
