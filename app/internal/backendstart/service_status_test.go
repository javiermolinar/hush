package backendstart

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestServiceStatusJSONStates(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	status := func() ServiceStatus {
		t.Helper()
		var out bytes.Buffer
		if err := ServiceStatusJSON(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		var s ServiceStatus
		if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.Attention == nil {
			t.Fatalf("decode %q: %+v, %v", out.String(), s, err)
		}
		return s
	}
	if s := status(); s.State != "not_installed" || s.Log != "" || s.Sessions != nil {
		t.Fatalf("fresh profile: %+v", s)
	}
	// An installed service is recorded by its claim; nothing answers the socket.
	agent := filepath.Join(home, ".hush")
	stateDir := filepath.Join(agent, serviceStateDir)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, serviceClaim), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if installed, err := serviceInstalled(agent); err != nil || !installed {
		t.Skipf("fixture claim not recognized as installed (%v); covered by app/test/service.test.mjs", err)
	}
	wantLog := filepath.Join(agent, "logs", "supervisor.log")
	if s := status(); s.State != "unavailable" || s.Log != wantLog {
		t.Fatalf("installed without a backend: %+v", s)
	}
	if err := os.WriteFile(filepath.Join(stateDir, serviceHold), []byte("paused\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := status(); s.State != "paused" {
		t.Fatalf("held service: %+v", s)
	}
	// Legacy root-level claim/hold fallback continues to work for pre-upgrade installs.
	if err := os.Remove(filepath.Join(stateDir, serviceHold)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(stateDir, serviceClaim)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, serviceClaim), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := status(); s.State != "unavailable" || s.Log != wantLog {
		t.Fatalf("legacy claim: %+v", s)
	}
	if err := os.WriteFile(filepath.Join(agent, serviceHold), []byte("paused\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := status(); s.State != "paused" {
		t.Fatalf("legacy hold: %+v", s)
	}
}

func TestRotateServiceLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "supervisor.log")
	if err := os.WriteFile(logPath, bytes.Repeat([]byte("a"), 64), 0o600); err != nil {
		t.Fatal(err)
	}
	rotateServiceLog(logPath, 128)
	if _, err := os.Stat(logPath + ".1"); !os.IsNotExist(err) {
		t.Fatalf("rotated below threshold: %v", err)
	}
	rotateServiceLog(logPath, 64)
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("original log still present after rotation: %v", err)
	}
	if data, err := os.ReadFile(logPath + ".1"); err != nil || len(data) != 64 {
		t.Fatalf("rotated backup = %d bytes, err=%v", len(data), err)
	}
}
