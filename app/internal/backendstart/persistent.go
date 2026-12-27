// Package backendstart resolves the persistent backend shared by both frontends.
// It has no terminal dependencies and never starts or replaces an explicitly selected socket.
package backendstart

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/javiermolinar/hush/sdk"
)

const (
	helloTimeout = 500 * time.Millisecond
	startTimeout = 15 * time.Second
	pollInterval = 40 * time.Millisecond
)

type Options struct {
	Socket     string // requested external Unix socket, if any
	Bundle     string // trusted local Node entry point to use only on a cold start
	AttachOnly bool   // resolve the path without sending hello or starting a process (raw relay)
	// RequireWorkTrust keeps a new work-capable client off a running older
	// managed Hush daemon. Status, stop, and explicit attach stay compatible.
	RequireWorkTrust bool
}

type target struct {
	socket string
	agent  string // empty for an explicit socket
}

// unixSocketPathLimit includes the null terminator in sockaddr_un.sun_path.
// Darwin's 104-byte limit is smaller than Linux's 108-byte limit.
func unixSocketPathLimit() int {
	if runtime.GOOS == "darwin" {
		return 104
	}
	return 108
}

func validateSocketPath(path string) error {
	if limit := unixSocketPathLimit(); len(path) >= limit {
		return fmt.Errorf("unix socket path is %d bytes; maximum is %d bytes (%d including the terminator): use a shorter HOME or --socket path", len(path), limit-1, limit)
	}
	return nil
}

func resolveTarget(opts Options) (target, error) {
	socket := opts.Socket
	if socket == "" {
		socket = os.Getenv("HUSH_SOCKET")
	}
	if socket != "" {
		if opts.Bundle != "" {
			return target{}, errors.New("--backend selects a local bundle; it cannot be combined with --socket or HUSH_SOCKET")
		}
		if err := validateSocketPath(socket); err != nil {
			return target{}, err
		}
		return target{socket: socket}, nil
	}
	agent, err := hushDirectory()
	if err != nil {
		return target{}, fmt.Errorf("resolve default backend (or use --socket): %w", err)
	}
	socket = profileSocket(agent)
	if err := validateSocketPath(socket); err != nil {
		return target{}, err
	}
	return target{socket: socket, agent: agent}, nil
}

// profileSocket is the default profile's runtime socket. Both the managed
// launcher and the login service use it; it is never chosen by --socket or
// HUSH_SOCKET.
func profileSocket(agent string) string {
	return filepath.Join(agent, "runtime", "hush.sock")
}

func (t target) clientOptions(opts sdk.ClientOptions) sdk.ClientOptions {
	if t.agent != "" {
		opts.RequiredCapabilities = maps.Clone(opts.RequiredCapabilities)
		if opts.RequiredCapabilities == nil {
			opts.RequiredCapabilities = make(map[string]uint64, 1)
		}
		opts.RequiredCapabilities["hushProfile"] = 1
	}
	return opts
}

// Resolve returns the socket path. With default local configuration it waits
// for a compatible hello before returning. An explicit socket (including
// HUSH_SOCKET) is attach-only; its caller performs the application's handshake.
func Resolve(ctx context.Context, opts Options) (string, error) {
	t, err := resolve(ctx, opts)
	if err != nil {
		return "", err
	}
	return t.socket, nil
}

func resolve(ctx context.Context, opts Options) (target, error) {
	t, err := resolveTarget(opts)
	if err == nil && t.agent != "" && !opts.AttachOnly {
		err = t.ensure(ctx, opts.Bundle)
	}
	return t, err
}

// DialACP verifies the native capabilities, then returns an already connected
// stream to the same listener. Never restart or re-resolve after the probe.
func DialACP(ctx context.Context, opts Options) (*net.UnixConn, error) {
	t, err := resolve(ctx, opts)
	if err != nil {
		return nil, err
	}
	before, err := os.Stat(t.socket)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("backend path is not a Unix socket: %s", t.socket)
	}
	required := map[string]uint64{"acp": 1}
	if t.agent != "" {
		required["workspaceWorkTrust"] = 1
	}
	probe := sdk.NewClient(t.socket, t.clientOptions(sdk.ClientOptions{RequiredCapabilities: required}))
	defer probe.Close()
	// Cold start has its own budget. This deadline covers only the handshake
	// and handoff, never the lifetime of the relay.
	bounded, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	if _, err := probe.Hello(bounded); err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(bounded, "unix", t.socket)
	if err != nil {
		return nil, err
	}
	// Check after dialing, before sending any bytes, so a replacement between
	// hello and connect cannot receive the client's first ACP frame.
	after, err := os.Stat(t.socket)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		conn.Close()
		return nil, errors.New("backend socket changed during ACP negotiation")
	}
	return conn.(*net.UnixConn), nil
}

func (t target) needsStart(ctx context.Context) (bool, error) {
	socket := t.socket
	if err := t.hello(ctx); err == nil {
		return false, nil // Attaching doesn't require a bundle or Node.
	} else if errors.Is(err, syscall.ENOTSOCK) {
		return false, fmt.Errorf("backend path is not a Unix socket: %s", socket)
	} else if !unavailable(err) {
		return false, fmt.Errorf("backend at %s failed hello; not replacing it: %w", socket, err)
	}
	// Never remove even a stale socket ourselves. The backend checks ownership
	// and staleness under the same lock that guards its SQLite writer.
	if info, err := os.Lstat(socket); err == nil && info.Mode()&os.ModeSocket == 0 {
		return false, fmt.Errorf("backend path is not a Unix socket: %s", socket)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect backend socket: %w", err)
	}
	return true, nil
}

func (t target) ensure(ctx context.Context, bundlePath string) error {
	if needed, err := t.needsStart(ctx); err != nil || !needed {
		return err
	}
	startup, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if installed, err := serviceInstalled(t.agent); err != nil {
		return err
	} else if installed {
		return t.waitSupervisor(startup)
	}
	node, bundle, version, versionCached, err := localRuntimeForAgent(startup, bundlePath, t.agent)
	if err != nil {
		return err
	}
	err = launch(startup, node, bundle, version, versionCached, t)
	if errors.Is(err, errSupervised) { // An install raced the pre-launch probe.
		return t.waitSupervisor(startup)
	}
	if err != nil && !errors.Is(err, errContended) {
		return err
	}
	// A competing launcher can lose the data-directory lock long before the
	// winner starts listening. Wait for that winner, never respawn or kill it.
	if err := t.waitHello(startup); err != nil {
		return fmt.Errorf("wait for persistent backend at %s: %w", t.socket, err)
	}
	return nil
}

func hushDirectory() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("HOME must be an absolute path")
	}
	return filepath.Join(home, ".hush"), nil
}

func (t target) hello(ctx context.Context) error {
	probe, stop := context.WithTimeout(ctx, helloTimeout)
	defer stop()
	client := sdk.NewClient(t.socket, t.clientOptions(sdk.ClientOptions{}))
	defer client.Close()
	_, err := client.Hello(probe)
	return err
}

func unavailable(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

func (t target) waitHello(ctx context.Context) error {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		err := t.hello(ctx)
		if err == nil || !unavailable(err) {
			return err
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
