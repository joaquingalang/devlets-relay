package ui

import (
	"os"
	"time"
	"unsafe"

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
//
// The console handle signals for any input record (key-up, focus, mouse,
// resize), and a read after such a record would block and swallow the next
// key. So each wake-up peeks the first record: a real key press means ready,
// anything else is consumed and the wait goes on until the deadline.
func waitInput(f *os.File, d time.Duration) (bool, error) {
	h := windows.Handle(f.Fd())
	deadline := time.Now().Add(d)
	for {
		left := time.Until(deadline)
		if left < 0 {
			left = 0
		}
		ev, err := windows.WaitForSingleObject(h, uint32(left/time.Millisecond))
		if err != nil {
			return false, err
		}
		if ev != windows.WAIT_OBJECT_0 {
			return false, nil
		}
		var rec inputRecord
		var n uint32
		r, _, _ := procPeekConsoleInput.Call(uintptr(h), uintptr(unsafe.Pointer(&rec)), 1, uintptr(unsafe.Pointer(&n)))
		if r == 0 {
			return true, nil // not a console (msys pty): let the caller read
		}
		if n == 0 {
			continue
		}
		if recordIsKeyPress(rec) {
			return true, nil
		}
		procReadConsoleInput.Call(uintptr(h), uintptr(unsafe.Pointer(&rec)), 1, uintptr(unsafe.Pointer(&n)))
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

var (
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procPeekConsoleInput = kernel32.NewProc("PeekConsoleInputW")
	procReadConsoleInput = kernel32.NewProc("ReadConsoleInputW")
)

// inputRecord is the Win32 INPUT_RECORD for a KEY_EVENT (20 bytes).
type inputRecord struct {
	EventType uint16
	_         uint16
	KeyDown   int32
	Repeat    uint16
	VKey      uint16
	ScanCode  uint16
	Char      uint16
	Control   uint32
}

const keyEventType = 1

// recordIsKeyPress says whether rec is a key press the reader will turn into
// input: a key-down with a character, or a non-modifier key (arrows have no
// character but still produce an escape sequence). Key-up, focus, mouse,
// resize and bare modifier presses are not.
func recordIsKeyPress(rec inputRecord) bool {
	if rec.EventType != keyEventType || rec.KeyDown == 0 {
		return false
	}
	if rec.Char != 0 {
		return true
	}
	switch rec.VKey {
	case 0x10, 0x11, 0x12, 0x14, 0x5B, 0x5C, 0x90, 0x91, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5:
		return false // shift, ctrl, alt, caps, win, num/scroll lock, left/right variants
	}
	return true
}
