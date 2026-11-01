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
	// Asked makes Run apply the due rule even when no probe is selected (a
	// probe was asked for but ShouldProbe said not now).
	Asked bool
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
	// Codex's notify hook keeps its own gap (RunNotify saves the attempt
	// before it starts the push), so the gap does not apply to it here.
	if !(tool == "codex" && why == Notify) {
		if age := now.Sub(attempt); age < attemptGap && age > -attemptGap {
			return false
		}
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
			// A signed-out or failing tool never gets a reading, so measure the
			// hourly wait from the later of the last reading and the last try.
			last := seen
			if attempt.After(last) {
				last = attempt
			}
			return now.Sub(last) > timerIdle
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

// Select turns `devlets push` flags into the probes to run and the trigger
// that explains them. Each flag becomes a probe only when ShouldProbe agrees;
// Asked records that a flag was given at all, so the due rule still applies.
func Select(cfg *store.Config, st *store.State, readCodex, probeClaude bool, now time.Time) (Probes, Trigger) {
	var p Probes
	why := Timer
	if readCodex && ShouldProbe("codex", Notify, cfg, st, now) {
		p.Codex, why = true, Notify
	}
	if probeClaude && ShouldProbe("claude", Stop, cfg, st, now) {
		p.Claude, why = true, Stop
	}
	p.Asked = readCodex || probeClaude
	return p, why
}
