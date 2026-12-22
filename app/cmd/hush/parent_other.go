//go:build !darwin

package main

import "context"

func parentCommand(ctx context.Context, ppid int) string {
	return psCommand(ctx, ppid)
}
