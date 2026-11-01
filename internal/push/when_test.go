package push

import (
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

func ago(d time.Duration) time.Time { return t0.Add(-d) }

// A signed-out tool never gets a reading, so once idle the hourly wait is
// measured from the last attempt: it backs off instead of probing every tick.
func TestTimerIdleBackoffWithoutReadings(t *testing.T) {
	cfg := &store.Config{Claude: store.Hook{Hooked: true}, ClaudePath: "/claude"}
	st := &store.State{ClaudeCheck: store.Check{Same: 3}, ClaudeAttemptAt: ago(30 * time.Minute)}
	if ShouldProbe("claude", Timer, cfg, st, t0) {
		t.Error("idle and attempted 30 min ago: should wait for the hour")
	}
	st.ClaudeAttemptAt = ago(61 * time.Minute)
	if !ShouldProbe("claude", Timer, cfg, st, t0) {
		t.Error("idle and attempted 61 min ago: should probe")
	}
	st.ClaudeCheck.Same, st.ClaudeAttemptAt = 0, ago(11*time.Minute)
	if !ShouldProbe("claude", Timer, cfg, st, t0) {
		t.Error("not idle: the 10-minute staleness still applies")
	}
}

func TestShouldProbe(t *testing.T) {
	min := time.Minute
	cases := []struct {
		name string
		tool string
		why  Trigger
		cfg  func(*store.Config)
		st   func(*store.State)
		want bool
	}{
		{"not hooked", "claude", Force, func(c *store.Config) { c.Claude.Hooked = false }, nil, false},
		{"claude no path", "claude", Force, func(c *store.Config) { c.ClaudePath = "" }, nil, false},
		{"claude probe off", "claude", Force, func(c *store.Config) { c.ClaudeProbeOff = true }, nil, false},
		{"codex no path timer", "codex", Timer, func(c *store.Config) { c.CodexPath = "" }, nil, false},
		{"codex no path force", "codex", Force, func(c *store.Config) { c.CodexPath = "" }, nil, false},
		{"codex no path notify falls back to PATH", "codex", Notify, func(c *store.Config) { c.CodexPath = "" }, nil, true},
		{"claude no path stop still false", "claude", Stop, func(c *store.Config) { c.ClaudePath = "" }, nil, false},
		{"attempt 4 min ago", "claude", Timer, nil, func(s *store.State) { s.ClaudeAttemptAt = ago(4 * min) }, false},
		{"attempt 6 min ago, stale", "claude", Timer, nil, func(s *store.State) { s.ClaudeAttemptAt = ago(6 * min); s.ClaudeCheck.SeenAt = ago(11 * min) }, true},
		{"force respects the gap", "claude", Force, nil, func(s *store.State) { s.ClaudeAttemptAt = ago(4 * min) }, false},
		{"force ignores staleness", "claude", Force, nil, func(s *store.State) { s.ClaudeCheck.SeenAt = ago(time.Second) }, true},
		{"timer seen 9 min", "claude", Timer, nil, func(s *store.State) { s.ClaudeCheck.SeenAt = ago(9 * min) }, false},
		{"timer seen 11 min", "claude", Timer, nil, func(s *store.State) { s.ClaudeCheck.SeenAt = ago(11 * min) }, true},
		{"timer idle seen 59 min", "claude", Timer, nil, func(s *store.State) { s.ClaudeCheck = store.Check{SeenAt: ago(59 * min), Same: 3} }, false},
		{"timer idle seen 61 min", "claude", Timer, nil, func(s *store.State) { s.ClaudeCheck = store.Check{SeenAt: ago(61 * min), Same: 3} }, true},
		{"timer same 2 still 10 min", "claude", Timer, nil, func(s *store.State) { s.ClaudeCheck = store.Check{SeenAt: ago(11 * min), Same: 2} }, true},
		{"seen is the later of check and reading", "claude", Timer, nil, func(s *store.State) {
			s.ClaudeCheck.SeenAt = ago(30 * min)
			s.Reading.Tools = map[string]contract.Tool{"claude": {ReadAt: ago(3 * min)}}
		}, false},
		{"stop seen 1 min", "claude", Stop, nil, func(s *store.State) { s.ClaudeCheck.SeenAt = ago(1 * min) }, false},
		{"stop seen 3 min", "claude", Stop, nil, func(s *store.State) { s.ClaudeCheck.SeenAt = ago(3 * min) }, true},
		{"stop is claude only", "codex", Stop, nil, nil, false},
		{"notify codex", "codex", Notify, nil, func(s *store.State) { s.CodexCheck.SeenAt = ago(time.Second) }, true},
		{"notify ignores the gap (RunNotify owns it)", "codex", Notify, nil, func(s *store.State) { s.CodexAttemptAt = ago(time.Second) }, true},
		{"codex timer respects the gap", "codex", Timer, nil, func(s *store.State) { s.CodexAttemptAt = ago(4 * min) }, false},
		{"notify is codex only", "claude", Notify, nil, nil, false},
		{"codex not hooked", "codex", Notify, func(c *store.Config) { c.Codex.Hooked = false }, nil, false},
		{"unknown tool", "other", Force, nil, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &store.Config{ClaudePath: "/c", CodexPath: "/x"}
			cfg.Claude.Hooked, cfg.Codex.Hooked = true, true
			st := &store.State{}
			if c.cfg != nil {
				c.cfg(cfg)
			}
			if c.st != nil {
				c.st(st)
			}
			if got := ShouldProbe(c.tool, c.why, cfg, st, t0); got != c.want {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

func TestUnchanged(t *testing.T) {
	w := func(id string, pct float64, reset time.Time) contract.Window {
		return contract.Window{ID: id, UsedPercent: pct, ResetsAt: reset}
	}
	base := contract.Tool{Windows: []contract.Window{w("5h", 10, t0), w("7d", 20, t0)}}
	same := contract.Tool{Windows: []contract.Window{w("7d", 20.5, t0.Add(60*time.Second)), w("5h", 10, t0)}}
	if !unchanged(base, same) {
		t.Fatal("jitter within tolerance must count as unchanged")
	}
	moved := contract.Tool{Windows: []contract.Window{w("5h", 11, t0), w("7d", 20, t0)}}
	if unchanged(base, moved) {
		t.Fatal("a 1-point move is a change")
	}
	reset := contract.Tool{Windows: []contract.Window{w("5h", 10, t0.Add(2*time.Minute)), w("7d", 20, t0)}}
	if unchanged(base, reset) {
		t.Fatal("a moved reset is a change")
	}
	if unchanged(base, contract.Tool{Windows: []contract.Window{w("5h", 10, t0)}}) {
		t.Fatal("a missing window is a change")
	}
	if unchanged(base, contract.Tool{Windows: []contract.Window{w("5h", 10, t0), w("x", 20, t0)}}) {
		t.Fatal("a different window id is a change")
	}
}
