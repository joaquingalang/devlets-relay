package push

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/codex"
	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

const (
	probeLockStale = 90 * time.Second
	claudeTimeout  = 60 * time.Second
)

// The probes; tests replace them so no real binary runs.
var (
	probeClaude = func(ctx context.Context, path string, saved []string, timeout time.Duration) (usage.ClaudeResult, error) {
		if !usage.ClaudeVersionOK(ctx, path) {
			return usage.ClaudeResult{}, errors.New("claude version not supported")
		}
		return usage.ReadClaude(ctx, path, saved, timeout)
	}
	probeCodex = func(ctx context.Context, path string, env []string) (contract.Tool, error) {
		return codex.ReadRateLimits(ctx, path, env)
	}
)

// Probe reads the selected tools' rate limits and merges them into state.json.
// It never takes push.lock; each tool has its own lock file, so two probes of
// one tool never overlap. The attempt time is saved before the probe runs, and
// a tool attempted within the last five minutes is skipped whatever the
// trigger. Whether a probe is wanted at all is ShouldProbe's call.
func Probe(ctx context.Context, cfg *store.Config, p Probes, why Trigger, now time.Time) error {
	now = now.UTC()
	var first error
	for _, tool := range []string{"claude", "codex"} {
		if (tool == "claude" && !p.Claude) || (tool == "codex" && !p.Codex) {
			continue
		}
		if err := probeTool(ctx, cfg, tool, why, now); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func probeTool(ctx context.Context, cfg *store.Config, tool string, why Trigger, now time.Time) error {
	if tool == "claude" && (cfg.ClaudeProbeOff || cfg.ClaudePath == "") {
		return nil
	}
	release, err := acquireLockFile("probe-"+tool+".lock", probeLockStale, now)
	if errors.Is(err, ErrLocked) {
		return nil
	}
	if err != nil {
		logf("probe: cannot take the %s lock", tool)
		return err
	}
	defer release()

	// An unreadable state.json is replaced by a fresh state holding only this
	// attempt; when the attempt cannot be saved, the probe does not run, so
	// the five-minute gap always holds.
	st, lerr := store.LoadState()
	if lerr != nil || st == nil {
		st = &store.State{}
	}
	attempt := &st.CodexAttemptAt
	if tool == "claude" {
		attempt = &st.ClaudeAttemptAt
	}
	// Codex's notify hook owns its own gap (RunNotify); every other trigger
	// is held to five minutes here.
	if why != Notify {
		if age := now.Sub(*attempt); age < attemptGap && age > -attemptGap {
			return nil
		}
	}
	*attempt = now
	if store.SaveState(st) != nil {
		logf("probe: cannot save state; %s probe skipped", tool)
		return nil
	}

	var got *contract.Tool
	spent, ran, failed := false, false, false
	if tool == "claude" {
		res, err := probeClaude(ctx, cfg.ClaudePath, cfg.ProbeEnv, claudeTimeout)
		if err != nil {
			logf("claude probe failed")
		} else {
			ran = true
			if res.HasReading {
				t := res.Tool
				got = &t
			}
			spent = res.Spent
		}
	} else {
		path := cfg.CodexPath
		if path == "" {
			path = "codex"
		}
		var dirs []string
		if d := filepath.Dir(path); d != "." {
			dirs = append(dirs, d)
		}
		t, err := probeCodex(ctx, path, usage.ProbeEnv(os.Environ(), cfg.ProbeEnv, dirs...))
		if err != nil {
			logf("codex read failed")
			failed = true
		} else {
			ran = true
			got = &t
		}
	}

	cur, lerr := store.LoadState()
	if lerr != nil || cur == nil {
		cur = &store.State{}
	}
	curAttempt := &cur.CodexAttemptAt
	if tool == "claude" {
		curAttempt = &cur.ClaudeAttemptAt
	}
	if now.After(*curAttempt) {
		*curAttempt = now
	}
	check := cur.Check(tool)
	if ran {
		check.Probes++
	}
	if why != Timer {
		check.Same = 0 // any hook firing returns to 15-minute probing
	} else if failed || (ran && got == nil && !spent) {
		// a signed-out tool or a failing read has nothing to change: back off
		// like an unchanged reading
		check.Same++
	}
	if got != nil {
		if cur.Reading.Tools == nil {
			cur.Reading.Tools = map[string]contract.Tool{}
		}
		old, had := cur.Reading.Tools[tool]
		cur.Reading.Tools[tool] = *got
		check.SeenAt = now
		if why == Timer && had && unchanged(old, *got) {
			check.Same++
		} else {
			check.Same = 0
		}
	}
	if _, cerr := store.LoadConfig(); !errors.Is(cerr, store.ErrNotLinked) {
		_ = store.SaveState(cur) // an unlink that ran meanwhile must not get its state.json back
	}

	if spent {
		cfg.ClaudeProbeOff = true
		if fresh, err := store.LoadConfig(); err == nil {
			fresh.ClaudeProbeOff = true
			_ = store.SaveConfig(fresh)
		}
		logf("claude probe spent tokens; probes are off until devlets update or a new devlets link")
	}
	return nil
}
