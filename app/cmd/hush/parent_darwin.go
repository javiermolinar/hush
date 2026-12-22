package main

import (
	"context"

	"golang.org/x/sys/unix"
)

func parentCommand(ctx context.Context, ppid int) string {
	// The kernel command name fits every shell we recognize. Avoid spawning
	// ps on the interactive startup path when the process is visible.
	if p, err := unix.SysctlKinfoProc("kern.proc.pid", ppid); err == nil {
		return unix.ByteSliceToString(p.Proc.P_comm[:])
	}
	return psCommand(ctx, ppid)
}
