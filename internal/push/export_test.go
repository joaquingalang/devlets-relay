package push

import (
	"context"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

// SetExecutable swaps the program StartDetached spawns for one test.
func SetExecutable(t *testing.T, f func() (string, error)) {
	old := executable
	executable = f
	t.Cleanup(func() { executable = old })
}

// SetProbeCodex swaps the Codex probe for one test, so no real codex runs.
func SetProbeCodex(t *testing.T, f func(ctx context.Context, path string, env []string) (contract.Tool, error)) {
	old := probeCodex
	probeCodex = f
	t.Cleanup(func() { probeCodex = old })
}

// SetProbeClaude swaps the Claude probe for one test, so no real claude runs.
func SetProbeClaude(t *testing.T, f func(ctx context.Context, path string, saved []string, timeout time.Duration) (usage.ClaudeResult, error)) {
	old := probeClaude
	probeClaude = f
	t.Cleanup(func() { probeClaude = old })
}
