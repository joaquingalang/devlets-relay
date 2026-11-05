//go:build !windows

package ui

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// enableVT is a no-op off Windows. It is a var so tests can fake it.
var enableVT = func(*os.File) error { return nil }

// enableVTInput is a no-op off Windows.
func enableVTInput(*os.File) (func(), error) { return func() {}, nil }

// waitInput reports whether f has input ready within d, without reading it.
func waitInput(f *os.File, d time.Duration) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLIN}}
	for {
		n, err := unix.Poll(fds, int(d/time.Millisecond))
		if err == unix.EINTR {
			continue
		}
		return n > 0, err
	}
}
