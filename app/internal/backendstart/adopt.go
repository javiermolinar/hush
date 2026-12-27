package backendstart

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/javiermolinar/hush/sdk"
)

// adoptTimeout bounds the whole stop handshake (request, acknowledgement and
// confirmation that the old epoch is gone) when an install adopts a running
// standalone backend. It is a protocol stop only; nothing is signalled.
var adoptTimeout = 30 * time.Second

// standaloneAt reports whether the default profile socket answers hello. A
// socket that is absent or refuses connections is not a running backend; any
// other failure is returned so callers never guess about an unknown listener.
// Explicit sockets are never considered: adoption is scoped to the default
// profile that a login service would own.
func standaloneAt(ctx context.Context, socket string) (bool, error) {
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return false, fmt.Errorf("backend path is not a Unix socket: %s", socket)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	t := target{socket: socket}
	probe, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	client := sdk.NewClient(socket, t.clientOptions(sdk.ClientOptions{}))
	defer client.Close()
	if _, err := client.Hello(probe); err != nil {
		if unavailable(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// adoptStandalone stops the managed standalone backend this profile would
// adopt, if one is running, so the login service can claim it. It asks only
// through the runtime stop handshake and waits for the old epoch to
// disappear (target.stop); a backend that does not stop in time is left
// alone and reported. It never signals a process, and it never touches a
// profile locked by a store operation or cutover: those refusals come from
// the claim itself, which runs after this.
func (s loginService) adoptStandalone(ctx context.Context, stderr io.Writer) (bool, error) {
	socket := profileSocket(s.agent)
	running, err := standaloneAt(ctx, socket)
	if err != nil {
		return false, fmt.Errorf("the default profile socket is not answering as a Hush backend: %s: %w", socket, err)
	}
	if !running {
		return false, nil
	}
	// The stop handshake has its own bound so a stalled backend cannot starve
	// the install deadline that also covers the claim and the launch.
	bounded, cancel := context.WithTimeout(ctx, adoptTimeout)
	defer cancel()
	_, err = target{socket: socket, agent: s.agent}.stop(bounded)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// stop has its own bound (startTimeout) below ours; either deadline
		// expiring means the backend never let go of the profile.
		if bounded.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return false, errors.New("a Hush-managed backend is still holding this profile; let active runs finish, then run 'hush service install' again")
		}
		return false, fmt.Errorf("stop the managed backend before installing the service: %w", err)
	}
	if stderr != nil {
		fmt.Fprintln(stderr, "Hush: stopped the managed backend that held this profile; installing the login service.")
	}
	return true, nil
}
