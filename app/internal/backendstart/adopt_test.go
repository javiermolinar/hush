package backendstart

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBackend is a minimal wire listener for a profile socket: it answers
// hello with an epoch and the store identity, and either acknowledges the
// runtime stop and drops off the socket, or never lets go.
type fakeBackend struct {
	stopped atomic.Int32 // ext.runtime.stop requests received
}

func (f *fakeBackend) serve(c net.Conn, epoch string, release func() bool) {
	defer c.Close()
	r := bufio.NewReader(c)
	hello, err := readWireRequest(r)
	if err != nil || hello.Method != "hello" {
		return
	}
	// Negotiate capabilities the client proposed, as the backend picks: the
	// default profile requires hushProfile and the SDK always probes storeIdentity.
	caps := map[string]uint64{}
	offered, _ := hello.Params["capabilities"].(map[string]any)
	for name, versions := range offered {
		if list, ok := versions.([]any); ok && len(list) > 0 {
			caps[name] = 1
		}
	}
	writeWireReply(c, hello, map[string]any{"version": 1, "epoch": epoch, "capabilities": caps})
	for {
		q, err := readWireRequest(r)
		if err != nil {
			return
		}
		switch q.Method {
		case "ext.storeIdentity.get":
			writeWireReply(c, q, map[string]string{"storeId": "50585983-c167-459d-9c4b-492d3da95284", "generation": "50585983-c167-459d-9c4b-492d3da95285"})
		case "ext.runtime.stop":
			f.stopped.Add(1)
			writeWireReply(c, q, struct{}{})
			if release != nil && release() {
				return
			}
		default:
			return
		}
	}
}

type wireRequest struct {
	ID     string         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func readWireRequest(r *bufio.Reader) (wireRequest, error) {
	var q wireRequest
	line, err := r.ReadBytes('\n')
	if err != nil {
		return q, err
	}
	return q, json.Unmarshal(line, &q)
}

func writeWireReply(c net.Conn, q wireRequest, result any) {
	_ = json.NewEncoder(c).Encode(map[string]any{"type": "response", "id": q.ID, "method": q.Method, "ok": true, "result": result})
}

func startFakeBackend(t *testing.T, socket, epoch string, release func() bool) *fakeBackend {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeBackend{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c, epoch, release)
		}
	}()
	t.Cleanup(func() { _ = l.Close(); _ = os.Remove(socket) })
	return f
}

// shortHome returns an evaluated temporary HOME whose default socket path
// fits the Darwin unix-socket limit.
func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "hd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestAdoptStandaloneDecision(t *testing.T) {
	home := shortHome(t)
	agent := filepath.Join(home, ".hush")
	socket := profileSocket(agent)
	s := loginService{home: home, agent: agent}
	origTimeout := adoptTimeout
	t.Cleanup(func() { adoptTimeout = origTimeout })

	// Nothing listening: no adoption, no error, and the profile is untouched.
	if adopted, err := s.adoptStandalone(t.Context(), nil); err != nil || adopted {
		t.Fatalf("absent backend: adopted=%v, %v", adopted, err)
	}
	if _, err := os.Stat(agent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adoptStandalone touched the profile directory: %v", err)
	}

	// A running standalone backend is adopted through the runtime handshake.
	// The fake drops its listener after acknowledging, so the old epoch
	// cannot answer a probe again.
	f := startFakeBackend(t, socket, "old-epoch", func() bool {
		_ = os.Remove(socket)
		return true
	})
	if adopted, err := s.adoptStandalone(t.Context(), nil); err != nil || !adopted {
		t.Fatalf("adopting a stoppable backend: adopted=%v, %v", adopted, err)
	}
	if got := f.stopped.Load(); got != 1 {
		t.Fatalf("runtime stop requests = %d, want 1", got)
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backend still at %s after adoption: %v", socket, err)
	}
}

func TestServiceInstallPreflightKeepsStandaloneBackend(t *testing.T) {
	home := shortHome(t)
	t.Setenv("HOME", home)
	agent := filepath.Join(home, ".hush")
	socket := profileSocket(agent)
	f := startFakeBackend(t, socket, "healthy-epoch", func() bool {
		_ = os.Remove(socket)
		return true
	})
	missing := filepath.Join(home, "missing-backend.mjs")
	if err := Service(t.Context(), "install", missing, io.Discard, io.Discard); err == nil {
		t.Fatal("install with a missing backend bundle succeeded")
	}
	if got := f.stopped.Load(); got != 0 {
		t.Fatalf("preflight failure stopped the healthy backend %d times", got)
	}
	running, err := standaloneAt(t.Context(), socket)
	if err != nil || !running {
		t.Fatalf("healthy backend after preflight failure: running=%v, %v", running, err)
	}
}

func TestServiceInstallFailureRestoresStandaloneBackend(t *testing.T) {
	realBundle := os.Getenv("HUSH_TEST_BACKEND")
	if realBundle == "" {
		t.Skip("HUSH_TEST_BACKEND is required for managed rollback")
	}
	home := shortHome(t)
	t.Setenv("HOME", home)
	agent := filepath.Join(home, ".hush")
	socket := profileSocket(agent)
	startFakeBackend(t, socket, "previous-epoch", func() bool {
		_ = os.Remove(socket)
		return true
	})
	source, err := os.ReadFile(realBundle)
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(home, "claim-failure.mjs")
	prefix := "if (process.argv.includes('--hush-internal-service-claim')) process.exit(1);\n"
	if err := os.WriteFile(bundle, append([]byte(prefix), source...), 0o600); err != nil {
		t.Fatal(err)
	}
	pack, err := os.ReadFile(realBundle + ".wasm-pack")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle+".wasm-pack", pack, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = target{socket: socket, agent: agent}.stop(ctx)
	})

	if err := Service(t.Context(), "install", bundle, io.Discard, io.Discard); err == nil {
		t.Fatal("the fixture claim failure was not reported")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		running, err := standaloneAt(t.Context(), socket)
		if err == nil && running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed backend was not restored: running=%v, %v", running, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	s, err := servicePaths()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, err := findServiceClaim(agent); err != nil || exists {
		t.Fatalf("failed installation left a service claim: exists=%v, %v", exists, err)
	}
	if _, err := os.Lstat(s.definition); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed installation left a service definition: %v", err)
	}
}

func TestAdoptStandaloneTimesOutWithoutStoppingIt(t *testing.T) {
	home := shortHome(t)
	agent := filepath.Join(home, ".hush")
	socket := profileSocket(agent)
	s := loginService{home: home, agent: agent}
	origTimeout := adoptTimeout
	adoptTimeout = 250 * time.Millisecond
	t.Cleanup(func() { adoptTimeout = origTimeout })

	// The backend acknowledges stop but never lets go of the profile.
	f := startFakeBackend(t, socket, "stuck-epoch", func() bool { return false })
	adopted, err := s.adoptStandalone(t.Context(), nil)
	if err == nil {
		t.Fatal("expected an adoption timeout")
	}
	if !strings.Contains(err.Error(), "let active runs finish") || !strings.Contains(err.Error(), "hush service install") {
		t.Fatalf("timeout message = %q", err)
	}
	if adopted {
		t.Fatal("a timed-out adoption reported the backend stopped")
	}
	if got := f.stopped.Load(); got != 1 {
		t.Fatalf("runtime stop requests = %d, want 1", got)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("a timed-out adoption removed the listener: %v", err)
	}
}

func TestAdoptStandaloneTimeoutFromStopBoundStillAsksToRetry(t *testing.T) {
	// stop has its own, shorter bound. When that deadline fires the adopt
	// message must be the "let active runs finish" one, not a raw error.
	home := shortHome(t)
	agent := filepath.Join(home, ".hush")
	socket := profileSocket(agent)
	startFakeBackend(t, socket, "stuck-epoch", func() bool { return false })
	target := target{socket: socket, agent: agent}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := target.stop(ctx)
	if err == nil {
		t.Fatal("expected stop to time out")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop timeout error = %v", err)
	}
}

func TestAdoptStandaloneLeavesExplicitSocketsAlone(t *testing.T) {
	// Adoption is scoped to the default profile socket. A HUSH_SOCKET or
	// --socket listener is never a target, even when it answers hello.
	home := shortHome(t)
	agent := filepath.Join(home, ".hush")
	external := filepath.Join(home, "other.sock")
	f := startFakeBackend(t, external, "external-epoch", func() bool { return false })
	t.Setenv("HUSH_SOCKET", external)
	s := loginService{home: home, agent: agent}
	if adopted, err := s.adoptStandalone(t.Context(), nil); err != nil || adopted {
		t.Fatalf("explicit socket affected adoption: adopted=%v, %v", adopted, err)
	}
	if got := f.stopped.Load(); got != 0 {
		t.Fatalf("runtime stop sent to an explicit socket")
	}
	if _, err := os.Stat(profileSocket(agent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default socket appeared: %v", err)
	}
}

func TestStandaloneAtReportsForeignListener(t *testing.T) {
	home := shortHome(t)
	socket := profileSocket(filepath.Join(home, ".hush"))
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	// A plain file at the socket path is not a listener. That is neither
	// "absent" nor "adoptable", so it must be reported, not guessed about.
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if running, err := standaloneAt(t.Context(), socket); err == nil || running {
		t.Fatalf("standaloneAt on a regular file = %t, %v", running, err)
	}
}
