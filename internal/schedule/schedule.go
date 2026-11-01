// Package schedule installs a per-user timer that runs the CLI's background
// check (`tick`) every 15 minutes: Task Scheduler on Windows (this file's
// Windows sibling), launchd on macOS and systemd or cron on Linux. The
// per-OS files provide Install(exe string) error, Remove() error (a missing
// timer is not an error) and Installed() bool.
package schedule

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/proc"
)

// ErrUnavailable means this machine has no usable scheduler.
var ErrUnavailable = errors.New("no scheduler")

// Run runs a command hidden with a 30 s timeout and returns its combined
// output. Tests replace it so they never touch the real scheduler.
var Run = func(name string, args ...string) ([]byte, error) {
	return runWith(nil, name, args...)
}

// RunInput is Run with input piped to the command's stdin (`crontab -`).
var RunInput = func(input []byte, name string, args ...string) ([]byte, error) {
	return runWith(input, name, args...)
}

func runWith(input []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	proc.Prepare(cmd)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}
