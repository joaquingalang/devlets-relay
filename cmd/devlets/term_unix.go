//go:build !windows

package main

import (
	"os/signal"
	"syscall"
)

// ignoreTerm keeps launchd's bootout from killing a tick that is removing its
// own job (the OS still ends it for good after its grace period).
func ignoreTerm() { signal.Ignore(syscall.SIGTERM) }
