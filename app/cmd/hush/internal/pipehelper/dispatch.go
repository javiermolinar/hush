// Package pipehelper dispatches the Hush executable's private pipe modes.
// Import it only from cmd/hush, never from a library or another command.
package pipehelper

import (
	"io"
	"os"

	"github.com/javiermolinar/hush/app/internal/filelist"
	"github.com/javiermolinar/hush/app/internal/keyring"
)

// The backend starts a fresh process for each credential read. Dispatch in
// this small package rather than main so helpers can exit before unrelated
// SDK and UI initialization. Initialization order affects cost, not correctness.
func init() {
	if len(os.Args) != 2 {
		return
	}
	var run func(io.Reader, io.Writer) int
	switch os.Args[1] {
	case "--hush-internal-keyring-reads":
		run = keyring.RunReads
	case keyring.HelperArg:
		run = keyring.Run
	case filelist.HelperArg:
		run = filelist.Run
	default:
		return
	}
	if !privatePipe(os.Stdin) || !privatePipe(os.Stdout) {
		os.Exit(2)
	}
	os.Exit(run(os.Stdin, os.Stdout))
}

func privatePipe(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0
}
