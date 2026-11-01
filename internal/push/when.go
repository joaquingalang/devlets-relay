package push

import (
	"math"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

// Trigger is why a probe is being considered.
type Trigger int

const (
	// Timer is the scheduled background check.
	Timer Trigger = iota
	// Stop is Claude's Stop hook.
	Stop
	// Force is link/setup's first tick.
	Force
	// Notify is Codex's notify hook.
	Notify
)

// Probes selects which tools Probe should read.
type Probes struct {
	Claude, Codex bool
	// Due makes Run apply the due rule even when no probe is selected (a
	// probe was asked for but ShouldProbe said not now).
	Due bool
}

const (
	attemptGap    = 5 * time.Minute
	timerStale    = 10 * time.Minute
	timerIdle     = 60 * time.Minute
	idleAfterSame = 3
	stopFresh     = 2 * time.Minute
)

// ShouldProbe decides whether tool ("claude" or "codex") may be probed now.
// It is pure: it only reads cfg and st.
func ShouldProbe(tool string, why Trigger, cfg *store.Config, st *store.State, now time.Time) bool {
	var hooked bool
	var path string
	var attempt time.Time
	switch tool {
	case "claude":
		if cfg.ClaudeProbeOff {
			return false
		}
		hooked, path, attempt = cfg.Claude.Hooked, cfg.ClaudePath, st.ClaudeAttemptAt
	case "codex":
		hooked, path, attempt = cfg.Codex.Hooked, cfg.CodexPath, st.CodexAttemptAt
	default:
		return false
	}
	if !hooked {
		return false
	}
	// Codex's notify runs the plain name "codex" when nothing was saved.
	if path == "" && (tool == "claude" || why == Timer || why == Force) {
		return false
	}
	if age := now.Sub(attempt); age < attemptGap && age > -attemptGap {
		return false
	}
	check := st.Check(tool)
	seen := check.SeenAt
	if t, ok := st.Reading.Tools[tool]; ok && t.ReadAt.After(seen) {
		seen = t.ReadAt
	}
	age := now.Sub(seen)
	switch why {
	case Timer:
		if check.Same >= idleAfterSame {
			return age > timerIdle
		}
		return age > timerStale
	case Stop:
		return tool == "claude" && age >= stopFresh
	case Notify:
		return tool == "codex"
	case Force:
		return true
	}
	return false
}

// unchanged reports whether two readings of one tool say the same thing: the
// same windows, none moved by minMove points, every reset within the jitter
// tolerance.
func unchanged(old, next contract.Tool) bool {
	if len(old.Windows) != len(next.Windows) {
		return false
	}
	for _, w := range next.Windows {
		ow, ok := findWindow(old.Windows, w.ID)
		if !ok {
			return false
		}
		if math.Abs(w.UsedPercent-ow.UsedPercent) >= minMove || w.ResetsAt.Sub(ow.ResetsAt).Abs() > resetTolerance {
			return false
		}
	}
	return true
}
