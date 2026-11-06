// Package background sets up and removes the 15-minute timer and the Claude
// Code Stop hook (RB4, RB6, RB8, RB9, RB12). Every way a link starts or ends
// goes through here, so unlinking always leaves the scheduler and
// settings.json as they were before linking.
package background

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/claude"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/schedule"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/tick"
	"github.com/joaquingalang/devlets-relay/internal/update"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

const (
	// Title is the heading of the rich switch; Question is the plain form (RL7).
	Title    = "Keep your phone current in the background?"
	Question = "Keep your phone current in the background?\n  Claude Code and Codex update your phone right after each reply. Everything else that uses your plan only shows up through a check every 15 minutes: OpenCode and other tools signed in with ChatGPT, the Claude and ChatGPT desktop apps and websites, and Codex on GitHub and in the cloud. Turn this on? [Y/n]"
	// OffNote is printed after an Off answer.
	OffNote = "Only Claude Code and Codex replies will update your phone."
	// MacNotice is printed before Question on macOS.
	MacNotice = "macOS will show a \"Background item added\" notice for devlets."

	msgNotPinned   = "The 15-minute check needs its helper, devletsw.exe, which is missing. Run devlets update, then devlets setup."
	msgNoScheduler = "Background checks are off on this computer: no scheduler was found. Everything else works."
	msgStopLeft    = "Your Claude Code Stop hook was changed after linking, so Devlets left it as it is."
)

// Body is the rich switch's text between the title and the On/Off row (RL7).
var Body = []string{
	"",
	"Claude Code and Codex update your phone right after each reply.",
	"Everything else that uses your plan only shows up through a check",
	"every 15 minutes:",
	"  · OpenCode and other tools signed in with ChatGPT",
	"  · the Claude and ChatGPT desktop apps and websites",
	"  · Codex on GitHub and in the cloud",
	"",
}

// Seams for tests.
var (
	installTimer   = schedule.Install
	removeTimer    = schedule.Remove
	hookStop       = claude.HookStop
	unhookStop     = claude.UnhookStop
	fetchCompanion = update.FetchCompanion
	healCompanion  = update.HealCompanion
	find           = usage.Find
	runTick        = tick.Run
)

// companionPath is the windowless binary the Windows task runs.
func companionPath(exe string) string {
	return filepath.Join(filepath.Dir(exe), "devletsw.exe")
}

// Setup turns the background checks on for a linked computer: it saves where
// the tools live, installs the timer, adds the Claude Stop hook and runs one
// check. cfg is saved after each step, so a failure midway leaves an accurate
// record. A step that cannot be done is reported and skipped; the rest still
// goes ahead.
func Setup(ctx context.Context, out io.Writer, cfg *store.Config, exe string, client *mailbox.Client) error {
	return SetupWith(ctx, out, cfg, exe, client, Options{})
}

// Options are the optional extras of SetupWith.
type Options struct {
	// Spin runs work while showing msg (a spinner). Nil prints msg on a line
	// and runs work, as Setup always has.
	Spin func(msg string, work func())
	// Note receives each message for the person (a step skipped, and why).
	// Nil prints it on its own line, as Setup always has.
	Note func(msg string)
}

// SetupWith is Setup with options.
func SetupWith(ctx context.Context, out io.Writer, cfg *store.Config, exe string, client *mailbox.Client, opts Options) error {
	note := opts.Note
	if note == nil {
		note = func(msg string) { fmt.Fprintln(out, msg) }
	}
	if cfg.Claude.Hooked {
		if p, ok := find("claude"); ok {
			cfg.ClaudePath = p
		} else {
			note(usage.MissingClaude)
		}
	}
	if cfg.Codex.Hooked {
		if p, ok := find("codex"); ok {
			cfg.CodexPath = p
		} else {
			note(usage.MissingCodex)
		}
	}
	node, _ := find("node")
	cfg.ProbeEnv = usage.CaptureEnv(os.Environ(), node)
	if err := store.SaveConfig(cfg); err != nil {
		return fmt.Errorf("could not save the background settings: %w", err)
	}

	timerOK := true
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(companionPath(exe)); err == nil {
			// Present: make sure it is the main binary's version. The timer
			// is installed either way; a stale helper only runs older code.
			if healed, herr := healCompanion(ctx); herr != nil {
				note(fmt.Sprintf("Could not refresh the background helper (devletsw.exe), which is out of date: %v", herr))
			} else if healed {
				note("Refreshed the background helper (devletsw.exe).")
			}
		} else {
			if ferr := fetchCompanion(ctx); ferr != nil {
				timerOK = false
				if errors.Is(ferr, update.ErrNotPinned) {
					note(msgNotPinned)
					// not done: the question returns after the update
					cfg.Background.Offered = false
					_ = store.SaveConfig(cfg)
				} else {
					note(fmt.Sprintf("Could not download the background helper: %v", ferr))
				}
			}
		}
	}
	if timerOK {
		switch err := installTimer(exe); {
		case err == nil:
			cfg.Background.Timer = true
			cfg.Background.Declined = false
			if err := store.SaveConfig(cfg); err != nil {
				// the flag would be lost: take the timer away again now
				_ = removeTimer()
				cfg.Background.Timer = false
				return fmt.Errorf("could not save the background settings: %w", err)
			}
		case errors.Is(err, schedule.ErrUnavailable):
			note(msgNoScheduler)
		default:
			note(fmt.Sprintf("Could not set up the 15-minute timer: %v", err))
		}
	}

	if cfg.Claude.Hooked && cfg.ClaudePath != "" {
		carried := claude.StopCreated{Hooks: cfg.Background.CreatedHooks, Stop: cfg.Background.CreatedStop}
		created, err := hookStop(exe, carried)
		if err != nil {
			note(fmt.Sprintf("Could not add the Claude Code reply hook: %v", err))
		} else {
			cfg.Background.StopHook = true
			cfg.Background.Declined = false
			cfg.Background.CreatedHooks, cfg.Background.CreatedStop = created.Hooks, created.Stop
			if err := store.SaveConfig(cfg); err != nil {
				// the flags would be lost: put settings.json back now
				_ = unhookStop(created)
				cfg.Background.StopHook = false
				cfg.Background.CreatedHooks, cfg.Background.CreatedStop = false, false
				return fmt.Errorf("could not save the background settings: %w", err)
			}
		}
	}

	if cfg.Background.Timer || cfg.Background.StopHook {
		spin := opts.Spin
		if spin == nil {
			spin = func(msg string, work func()) {
				fmt.Fprintln(out, msg)
				work()
			}
		}
		// Spin may return early (Ctrl-C) while the tick still writes cfg and
		// state; wait for it. runTick takes ctx, so it ends promptly.
		done := make(chan struct{})
		spin("Checking your limits once…", func() {
			defer close(done)
			_ = runTick(ctx, cfg, client, push.Force, time.Now())
		})
		<-done
	}
	return nil
}

// Remove turns the background checks off: the timer and the Stop hook. A step
// that fails is reported by the returned error and its flag is kept, so
// config.json still holds what is left to undo.
func Remove(out io.Writer, cfg *store.Config) error {
	var failed error
	if cfg.Background.Timer {
		if err := removeTimer(); err != nil {
			failed = fmt.Errorf("could not remove the 15-minute timer: %w", err)
			fmt.Fprintf(out, "Could not remove the 15-minute timer: %v\n", err)
		} else {
			cfg.Background.Timer = false
			_ = store.SaveConfig(cfg)
		}
	}
	if cfg.Background.StopHook {
		err := unhookStop(claude.StopCreated{Hooks: cfg.Background.CreatedHooks, Stop: cfg.Background.CreatedStop})
		if errors.Is(err, claude.ErrStopChanged) {
			fmt.Fprintln(out, msgStopLeft)
			err = nil
		}
		if err != nil {
			failed = fmt.Errorf("could not remove the Claude Code reply hook: %w", err)
			fmt.Fprintf(out, "Could not remove the Claude Code reply hook: %v\n", err)
		} else {
			cfg.Background.StopHook = false
			cfg.Background.CreatedHooks, cfg.Background.CreatedStop = false, false
			_ = store.SaveConfig(cfg)
		}
	}
	return failed
}
