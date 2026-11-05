package background

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/claude"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/schedule"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/update"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

type fakes struct {
	installs, removes, hooks, unhooks, ticks, fetches   int
	installErr, removeErr, hookErr, unhookErr, fetchErr error
	found                                               map[string]string
	tickWhy                                             push.Trigger
}

func use(t *testing.T) *fakes {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "d"))
	f := &fakes{found: map[string]string{"claude": "/bin/claude", "codex": "/bin/codex", "node": "/bin/node"}}
	oi, or, oh, ou, of, ofi, ot := installTimer, removeTimer, hookStop, unhookStop, fetchCompanion, find, runTick
	t.Cleanup(func() {
		installTimer, removeTimer, hookStop, unhookStop, fetchCompanion, find, runTick = oi, or, oh, ou, of, ofi, ot
	})
	installTimer = func(string) error { f.installs++; return f.installErr }
	removeTimer = func() error { f.removes++; return f.removeErr }
	hookStop = func(string, claude.StopCreated) (claude.StopCreated, error) {
		f.hooks++
		return claude.StopCreated{Hooks: true, Stop: true}, f.hookErr
	}
	unhookStop = func(claude.StopCreated) error { f.unhooks++; return f.unhookErr }
	fetchCompanion = func(context.Context) error { f.fetches++; return f.fetchErr }
	find = func(n string) (string, bool) { p, ok := f.found[n]; return p, ok }
	runTick = func(_ context.Context, _ *store.Config, _ *mailbox.Client, why push.Trigger, _ time.Time) error {
		f.ticks++
		f.tickWhy = why
		return nil
	}
	return f
}

func linked(t *testing.T) *store.Config {
	t.Helper()
	cfg := &store.Config{BoxID: "b", WriteToken: "w", Key: "k", Claude: store.Hook{Hooked: true}, Codex: store.Hook{Hooked: true}}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestSetupInstallsHooksAndTicks(t *testing.T) {
	f := use(t)
	cfg := linked(t)
	cfg.Background.Declined = true
	var out bytes.Buffer
	if err := Setup(context.Background(), &out, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	if f.installs != 1 || f.hooks != 1 || f.ticks != 1 || f.tickWhy != push.Force {
		t.Errorf("%+v", f)
	}
	got, _ := store.LoadConfig()
	b := got.Background
	if !b.Timer || !b.StopHook || b.Declined || !b.CreatedHooks || !b.CreatedStop {
		t.Errorf("background %+v", b)
	}
	if got.ClaudePath != "/bin/claude" || got.CodexPath != "/bin/codex" {
		t.Errorf("paths %q %q", got.ClaudePath, got.CodexPath)
	}
	if !strings.Contains(strings.Join(got.ProbeEnv, ","), "DEVLETS_NODE_DIR=") {
		t.Errorf("probe env %v", got.ProbeEnv)
	}
}

func TestSetupMissingClaudeSaysSo(t *testing.T) {
	f := use(t)
	delete(f.found, "claude")
	cfg := linked(t)
	var out bytes.Buffer
	if err := Setup(context.Background(), &out, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), usage.MissingClaude) {
		t.Errorf("output %q", out.String())
	}
	if f.installs != 1 {
		t.Error("timer must still be installed for Codex")
	}
}

func TestSetupNoSchedulerSaysSoAndKeepsHook(t *testing.T) {
	f := use(t)
	f.installErr = schedule.ErrUnavailable
	cfg := linked(t)
	var out bytes.Buffer
	if err := Setup(context.Background(), &out, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Background checks are off on this computer: no scheduler was found. Everything else works.") {
		t.Errorf("output %q", out.String())
	}
	got, _ := store.LoadConfig()
	if got.Background.Timer || !got.Background.StopHook {
		t.Errorf("%+v", got.Background)
	}
}

func TestSetupNotPinnedLeavesTimerOffOnWindows(t *testing.T) {
	f := use(t)
	f.fetchErr = update.ErrNotPinned
	cfg := linked(t)
	var out bytes.Buffer
	cfg.Background.Offered = true
	_ = Setup(context.Background(), &out, cfg, filepath.Join(t.TempDir(), "devlets.exe"), nil)
	got, _ := store.LoadConfig()
	if runtime.GOOS == "windows" {
		if got.Background.Offered {
			t.Error("Offered stayed set, so the question would never return")
		}
		if !strings.Contains(out.String(), "Run devlets update first, then devlets setup.") || f.installs != 0 || got.Background.Timer {
			t.Errorf("out %q installs %d %+v", out.String(), f.installs, got.Background)
		}
	} else if f.fetches != 0 {
		t.Error("companion is Windows only")
	}
}

func TestSetupHookFailureKeepsTimer(t *testing.T) {
	f := use(t)
	f.hookErr = errors.New("boom")
	cfg := linked(t)
	var out bytes.Buffer
	if err := Setup(context.Background(), &out, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	got, _ := store.LoadConfig()
	if !got.Background.Timer || got.Background.StopHook || !strings.Contains(out.String(), "boom") {
		t.Errorf("%+v %q", got.Background, out.String())
	}
}

func TestSetupCodexOnlyDoesNotHookStop(t *testing.T) {
	f := use(t)
	cfg := linked(t)
	cfg.Claude = store.Hook{}
	_ = store.SaveConfig(cfg)
	if err := Setup(context.Background(), &bytes.Buffer{}, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	if f.hooks != 0 || f.installs != 1 {
		t.Errorf("%+v", f)
	}
}

func TestRemoveUndoesBoth(t *testing.T) {
	f := use(t)
	cfg := linked(t)
	cfg.Background = store.Background{Timer: true, StopHook: true, CreatedHooks: true, CreatedStop: true}
	if err := Remove(&bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	got, _ := store.LoadConfig()
	if f.removes != 1 || f.unhooks != 1 || got.Background != (store.Background{}) {
		t.Errorf("%+v %+v", f, got.Background)
	}
}

func TestRemoveNothingOnDoesNothing(t *testing.T) {
	f := use(t)
	cfg := linked(t)
	if err := Remove(&bytes.Buffer{}, cfg); err != nil || f.removes != 0 || f.unhooks != 0 {
		t.Errorf("%v %+v", err, f)
	}
}

func TestRemoveChangedStopHookIsDoneWithANote(t *testing.T) {
	f := use(t)
	f.unhookErr = claude.ErrStopChanged
	cfg := linked(t)
	cfg.Background = store.Background{Timer: true, StopHook: true}
	var out bytes.Buffer
	if err := Remove(&out, cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Your Claude Code Stop hook was changed after linking, so Devlets left it as it is.") {
		t.Errorf("%q", out.String())
	}
	if cfg.Background.StopHook {
		t.Error("flag should be cleared")
	}
}

func TestRemoveFailureKeepsFlags(t *testing.T) {
	f := use(t)
	f.removeErr = errors.New("denied")
	cfg := linked(t)
	cfg.Background = store.Background{Timer: true, StopHook: true, CreatedStop: true}
	_ = store.SaveConfig(cfg)
	if err := Remove(&bytes.Buffer{}, cfg); err == nil {
		t.Fatal("want an error")
	}
	got, _ := store.LoadConfig()
	if !got.Background.Timer || got.Background.StopHook {
		t.Errorf("timer must stay, hook is gone: %+v", got.Background)
	}
	if f.unhooks != 1 {
		t.Error("the hook must still be removed")
	}
}

func TestSetupFailedSaveTakesTheTimerBack(t *testing.T) {
	f := use(t)
	cfg := linked(t)
	// make the second save (after the timer) fail: config.json becomes a directory
	installTimer = func(string) error {
		f.installs++
		p := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "config.json")
		_ = os.Remove(p)
		return os.MkdirAll(filepath.Join(p, "x"), 0o700)
	}
	err := Setup(context.Background(), &bytes.Buffer{}, cfg, "/x/devlets", nil)
	if err == nil {
		t.Fatal("want the save error")
	}
	if f.removes != 1 || cfg.Background.Timer {
		t.Errorf("removes %d, timer flag %v", f.removes, cfg.Background.Timer)
	}
}

func TestSetupNoStopHookWithoutClaudePath(t *testing.T) {
	f := use(t)
	f.found = map[string]string{"codex": "/bin/codex", "node": "/bin/node"}
	cfg := linked(t)
	var out bytes.Buffer
	if err := Setup(context.Background(), &out, cfg, "/x/devlets", nil); err != nil {
		t.Fatal(err)
	}
	if f.hooks != 0 {
		t.Error("Stop hook installed without a claude path")
	}
}

// An existing devletsw.exe is checked against the main binary on every setup;
// a stale one is refreshed, and a failed refresh still installs the timer.
func TestSetupHealsPresentCompanionOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	f := use(t)
	oh := healCompanion
	t.Cleanup(func() { healCompanion = oh })
	var heals int
	var healed bool
	var healErr error
	healCompanion = func(context.Context) (bool, error) { heals++; return healed, healErr }

	exe := filepath.Join(t.TempDir(), "devlets.exe")
	if err := os.WriteFile(companionPath(exe), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		var out bytes.Buffer
		if err := Setup(context.Background(), &out, linked(t), exe, nil); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := run(); heals != 1 || f.fetches != 0 || strings.Contains(s, "helper") {
		t.Errorf("current helper: heals %d, fetches %d, out %q", heals, f.fetches, s)
	}
	healed = true
	if s := run(); !strings.Contains(s, "Refreshed the background helper") {
		t.Errorf("out %q", s)
	}
	healed, healErr = false, errors.New("access denied")
	installs := f.installs
	if s := run(); !strings.Contains(s, "Could not refresh the background helper") || !strings.Contains(s, "access denied") {
		t.Errorf("out %q", s)
	}
	if f.installs != installs+1 {
		t.Error("a stale helper must not stop the timer from being installed")
	}
}

// A Spin that gives up early (Ctrl-C) must not let SetupWith return while the
// first check is still running.
func TestSetupWaitsForTheCheckAfterSpinReturnsEarly(t *testing.T) {
	f := use(t)
	_ = f
	cfg := linked(t)
	cfg.Background.Declined = true
	ctx, cancel := context.WithCancel(context.Background())
	var finished atomic.Bool
	started := make(chan struct{})
	runTick = func(c context.Context, _ *store.Config, _ *mailbox.Client, _ push.Trigger, _ time.Time) error {
		close(started)
		<-c.Done()
		time.Sleep(50 * time.Millisecond)
		finished.Store(true)
		return nil
	}
	spin := func(msg string, work func()) {
		go work()
		<-started
		cancel()
		// return at once, as ui.Spin does when its ctx ends
	}
	_ = SetupWith(ctx, &bytes.Buffer{}, cfg, "/x/devlets", nil, Options{Spin: spin})
	if !finished.Load() {
		t.Error("SetupWith returned while the check was still running")
	}
}
