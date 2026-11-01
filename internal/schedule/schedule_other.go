//go:build !windows && !darwin && !linux

package schedule

// Install reports that this OS has no supported scheduler.
func Install(exe string) error { return ErrUnavailable }

// Remove has nothing to remove here.
func Remove() error { return nil }

// Installed is always false here.
func Installed() bool { return false }
