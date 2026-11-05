package ui

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// enableVT turns on ANSI escape processing for a console output handle. A
// msys pipe (Git Bash) already speaks VT, so it needs nothing. It is a var so
// tests can fake it.
var enableVT = func(f *os.File) error {
	if IsMsysPty(f) {
		return nil
	}
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return err
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
}

// enableVTInput makes the console send arrows as ESC [ A-D, and returns a
// func that restores the previous input mode.
func enableVTInput(f *os.File) (func(), error) {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return func() {}, nil // not a console (msys pty): already VT
	}
	if err := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_INPUT); err != nil {
		return nil, err
	}
	return func() { windows.SetConsoleMode(h, mode) }, nil
}

// waitInput reports whether the console has input ready within d, without
// reading it. A non-console handle (msys pty) reports ready, so the caller
// reads and may block; Detect already treats those as unsupported for raw keys.
func waitInput(f *os.File, d time.Duration) (bool, error) {
	h := windows.Handle(f.Fd())
	ev, err := windows.WaitForSingleObject(h, uint32(d/time.Millisecond))
	if err != nil {
		return false, err
	}
	return ev == windows.WAIT_OBJECT_0, nil
}
