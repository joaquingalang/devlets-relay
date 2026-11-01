package push

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

func probeRig(t *testing.T) *store.Config {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "devlets"))
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	cfg := &store.Config{BoxID: "b", ClaudePath: "/claude", CodexPath: "/codex"}
	cfg.Claude.Hooked, cfg.Codex.Hooked = true, true
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func claudeTool(pct float64) contract.Tool {
	return contract.Tool{ReadAt: t0, Windows: []contract.Window{{ID: "5h", UsedPercent: pct, ResetsAt: t0.Add(time.Hour)}}}
}

func setClaude(t *testing.T, f func() (usage.ClaudeResult, error)) {
	t.Helper()
	old := probeClaude
	probeClaude = func(context.Context, string, []string, time.Duration) (usage.ClaudeResult, error) { return f() }
	t.Cleanup(func() { probeClaude = old })
}

func TestProbeMergesBeforeLock(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) {
		return usage.ClaudeResult{Tool: claudeTool(40), HasReading: true}, nil
	})
	release, err := acquireLock(t0) // push.lock held
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Timer, t0); err != nil {
		t.Fatal(err)
	}
	st, _ := store.LoadState()
	if got := st.Reading.Tools["claude"].Windows[0].UsedPercent; got != 40 || !st.ClaudeCheck.SeenAt.Equal(t0) || st.ClaudeCheck.Probes != 1 {
		t.Fatalf("not merged: %+v", st)
	}
}

func TestProbeOncePerGap(t *testing.T) {
	cfg := probeRig(t)
	var calls int32
	wantAt := t0
	setClaude(t, func() (usage.ClaudeResult, error) {
		atomic.AddInt32(&calls, 1)
		st, _ := store.LoadState()
		if !st.ClaudeAttemptAt.Equal(wantAt) {
			t.Errorf("attempt time not saved before the probe: %v", st.ClaudeAttemptAt)
		}
		return usage.ClaudeResult{Tool: claudeTool(1), HasReading: true}, nil
	})
	for _, at := range []time.Time{t0, t0.Add(time.Second)} {
		wantAt = t0
		if err := Probe(context.Background(), cfg, Probes{Claude: true}, Timer, at); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("probe ran %d times", calls)
	}
	wantAt = t0.Add(5*time.Minute + time.Second)
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Timer, t0.Add(5*time.Minute+time.Second)); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("after the gap the probe must run: %d", calls)
	}
}

func TestConcurrentProbesRunOnce(t *testing.T) {
	cfg := probeRig(t)
	var calls int32
	setClaude(t, func() (usage.ClaudeResult, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(200 * time.Millisecond)
		return usage.ClaudeResult{Tool: claudeTool(1), HasReading: true}, nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = Probe(context.Background(), cfg, Probes{Claude: true}, Timer, time.Now()) // lock files carry real mtimes
		}()
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("probe ran %d times", calls)
	}
}

func TestSpentTripsGuardInConfig(t *testing.T) {
	cfg := probeRig(t)
	var calls int32
	setClaude(t, func() (usage.ClaudeResult, error) {
		atomic.AddInt32(&calls, 1)
		return usage.ClaudeResult{Tool: claudeTool(1), HasReading: true, Spent: true}, nil
	})
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Timer, t0); err != nil {
		t.Fatal(err)
	}
	saved, _ := store.LoadConfig()
	if !saved.ClaudeProbeOff {
		t.Fatal("config.json lacks claudeProbeOff")
	}
	_ = os.Remove(filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json"))
	fresh, _ := store.LoadConfig()
	if err := Probe(context.Background(), fresh, Probes{Claude: true}, Timer, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("probed again after the guard tripped: %d", calls)
	}
}

func TestTimerSameCountsAndResets(t *testing.T) {
	cfg := probeRig(t)
	pct := 10.0
	setClaude(t, func() (usage.ClaudeResult, error) {
		return usage.ClaudeResult{Tool: claudeTool(pct), HasReading: true}, nil
	})
	at := t0
	probe := func(why Trigger) *store.Check {
		at = at.Add(6 * time.Minute)
		if err := Probe(context.Background(), cfg, Probes{Claude: true}, why, at); err != nil {
			t.Fatal(err)
		}
		st, _ := store.LoadState()
		return &st.ClaudeCheck
	}
	probe(Timer) // first sight: nothing to compare with
	for want := 1; want <= 3; want++ {
		if c := probe(Timer); c.Same != want {
			t.Fatalf("Same = %d want %d", c.Same, want)
		}
	}
	pct = 25
	if c := probe(Timer); c.Same != 0 {
		t.Fatalf("a moved number must reset Same: %d", c.Same)
	}
	probe(Timer)
	if c := probe(Timer); c.Same != 2 {
		t.Fatalf("Same = %d want 2", c.Same)
	}
	if c := probe(Stop); c.Same != 0 {
		t.Fatalf("a Stop probe must reset Same: %d", c.Same)
	}
}

func TestCodexFailureKeepsReading(t *testing.T) {
	cfg := probeRig(t)
	old := probeCodex
	probeCodex = func(context.Context, string, []string) (contract.Tool, error) {
		return contract.Tool{}, errors.New("no")
	}
	t.Cleanup(func() { probeCodex = old })
	prev := contract.Tool{ReadAt: ago(time.Hour), Windows: []contract.Window{{ID: "primary", UsedPercent: 5}}}
	_ = store.SaveState(&store.State{Reading: contract.Reading{V: 1, Tools: map[string]contract.Tool{"codex": prev}}})
	if err := Probe(context.Background(), cfg, Probes{Codex: true}, Notify, t0); err != nil {
		t.Fatal(err)
	}
	st, _ := store.LoadState()
	if st.Reading.Tools["codex"].Windows[0].UsedPercent != 5 || !st.CodexCheck.SeenAt.IsZero() || !st.CodexAttemptAt.Equal(t0) || st.CodexCheck.Probes != 0 {
		t.Fatalf("failure changed more than the attempt: %+v", st)
	}
}

func TestClaudeNoReadingKeepsReading(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) { return usage.ClaudeResult{}, nil })
	_ = store.SaveState(&store.State{Reading: contract.Reading{V: 1, Tools: map[string]contract.Tool{"claude": claudeTool(7)}}})
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0); err != nil {
		t.Fatal(err)
	}
	st, _ := store.LoadState()
	if st.Reading.Tools["claude"].Windows[0].UsedPercent != 7 || !st.ClaudeCheck.SeenAt.IsZero() || !st.ClaudeAttemptAt.Equal(t0) {
		t.Fatalf("no-reading result changed more than the attempt: %+v", st)
	}
}

func TestCodexEmptyPathFallsBackToName(t *testing.T) {
	cfg := probeRig(t)
	cfg.CodexPath = ""
	var got string
	old := probeCodex
	probeCodex = func(_ context.Context, path string, _ []string) (contract.Tool, error) {
		got = path
		return contract.Tool{}, errors.New("no")
	}
	t.Cleanup(func() { probeCodex = old })
	_ = Probe(context.Background(), cfg, Probes{Codex: true}, Notify, t0)
	if got != "codex" {
		t.Fatalf("path = %q", got)
	}
}

func TestCorruptStateKeepsTheGap(t *testing.T) {
	cfg := probeRig(t)
	var calls int32
	setClaude(t, func() (usage.ClaudeResult, error) { atomic.AddInt32(&calls, 1); return usage.ClaudeResult{}, nil })
	bad := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")
	if err := os.WriteFile(bad, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{t0, t0.Add(time.Minute)} {
		if err := Probe(context.Background(), cfg, Probes{Claude: true}, Stop, at); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("probe ran %d times", calls)
	}
}

func TestNonTimerProbeResetsSameEvenOnFailure(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) { return usage.ClaudeResult{}, errors.New("no") })
	_ = store.SaveState(&store.State{ClaudeCheck: store.Check{Same: 4}})
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0); err != nil {
		t.Fatal(err)
	}
	st, _ := store.LoadState()
	if st.ClaudeCheck.Same != 0 {
		t.Fatalf("Same = %d", st.ClaudeCheck.Same)
	}
	// a failed Timer probe leaves it alone
	_ = store.SaveState(&store.State{ClaudeCheck: store.Check{Same: 4}})
	if err := Probe(context.Background(), cfg, Probes{Claude: true}, Timer, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	st, _ = store.LoadState()
	if st.ClaudeCheck.Same != 4 {
		t.Fatalf("Same = %d", st.ClaudeCheck.Same)
	}
}

func TestMergeKeepsALaterAttempt(t *testing.T) {
	cfg := probeRig(t)
	later := t0.Add(2 * time.Minute)
	setClaude(t, func() (usage.ClaudeResult, error) {
		st, _ := store.LoadState()
		st.ClaudeAttemptAt = later // another writer re-stamped meanwhile
		_ = store.SaveState(st)
		return usage.ClaudeResult{}, nil
	})
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0)
	st, _ := store.LoadState()
	if !st.ClaudeAttemptAt.Equal(later) {
		t.Fatalf("attempt = %v", st.ClaudeAttemptAt)
	}
	setClaude(t, func() (usage.ClaudeResult, error) {
		_ = os.Remove(filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")) // merge reload finds nothing
		return usage.ClaudeResult{}, nil
	})
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0.Add(time.Hour))
	st, _ = store.LoadState()
	if !st.ClaudeAttemptAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("merge lost the attempt: %v", st.ClaudeAttemptAt)
	}
}

func TestProbeCountsOnlyProbesThatRan(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) { return usage.ClaudeResult{}, errors.New("version") })
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0)
	if st, _ := store.LoadState(); st.ClaudeCheck.Probes != 0 {
		t.Fatalf("an error counted as a probe: %+v", st.ClaudeCheck)
	}
	setClaude(t, func() (usage.ClaudeResult, error) { return usage.ClaudeResult{}, nil })
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0.Add(10*time.Minute))
	if st, _ := store.LoadState(); st.ClaudeCheck.Probes != 1 {
		t.Fatalf("a clean no-reading probe did not count: %+v", st.ClaudeCheck)
	}
}

func TestTimerNoReadingBacksOff(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) { return usage.ClaudeResult{}, nil })
	old := probeCodex
	probeCodex = func(context.Context, string, []string) (contract.Tool, error) {
		return contract.Tool{}, errors.New("signed out")
	}
	t.Cleanup(func() { probeCodex = old })
	_ = Probe(context.Background(), cfg, Probes{Claude: true, Codex: true}, Timer, t0)
	st, _ := store.LoadState()
	if st.ClaudeCheck.Same != 1 || st.CodexCheck.Same != 1 || st.CodexCheck.Probes != 0 {
		t.Fatalf("claude %+v codex %+v", st.ClaudeCheck, st.CodexCheck)
	}
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Stop, t0.Add(10*time.Minute))
	if st, _ := store.LoadState(); st.ClaudeCheck.Same != 0 {
		t.Fatalf("a hook must reset Same: %+v", st.ClaudeCheck)
	}
}

func TestProbeDoesNotRecreateStateAfterUnlink(t *testing.T) {
	cfg := probeRig(t)
	setClaude(t, func() (usage.ClaudeResult, error) {
		_ = store.Remove() // the user unlinks while the probe runs
		return usage.ClaudeResult{Tool: claudeTool(40), HasReading: true}, nil
	})
	_ = Probe(context.Background(), cfg, Probes{Claude: true}, Timer, t0)
	if _, err := os.Stat(filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")); err == nil {
		t.Fatal("state.json was recreated after the unlink")
	}
}
