//go:build !windows

package ui

import "os"

// enableVT is a no-op off Windows. It is a var so tests can fake it.
var enableVT = func(*os.File) error { return nil }

// enableVTInput is a no-op off Windows.
func enableVTInput(*os.File) (func(), error) { return func() {}, nil }
