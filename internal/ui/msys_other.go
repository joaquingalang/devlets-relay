//go:build !windows

package ui

import "os"

func IsMsysPty(*os.File) bool { return false }
