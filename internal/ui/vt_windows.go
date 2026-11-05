package ui

import (
	"os"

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
