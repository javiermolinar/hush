package backendstart

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDialACPHandoff(t *testing.T) {
	for _, name := range []string{"silent listener", "replaced listener"} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "hush-acp-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			path := filepath.Join(dir, "sock")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			listener.SetDeadline(deadline)
			result := make(chan error, 1)
			go func() {
				conn, err := DialACP(ctx, Options{Socket: path})
				if conn != nil {
					conn.Close()
				}
				result <- err
			}()
			probe, err := listener.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Close()
			probe.SetDeadline(deadline)
			var hello struct{ ID, Method string }
			if err := json.NewDecoder(probe).Decode(&hello); err != nil || hello.Method != "hello" {
				t.Fatalf("expected native probe, got %+v: %v", hello, err)
			}
			if name == "silent listener" {
				if err := <-result; !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
					t.Fatalf("expected a bounded probe before the caller deadline, got %v", err)
				}
				return
			}
			// Change the path while the original probe connection is still alive.
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			replacement, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Close()
			if err := json.NewEncoder(probe).Encode(map[string]any{
				"type": "response", "id": hello.ID, "method": "hello", "ok": true,
				"result": map[string]any{"version": 1, "epoch": "original", "capabilities": map[string]int{"acp": 1}},
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-result; err == nil || !strings.Contains(err.Error(), "socket changed") {
				t.Fatalf("expected to reject the replacement before relaying, got %v", err)
			}
		})
	}
}
