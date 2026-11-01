package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/claude"
	"github.com/joaquingalang/devlets-relay/internal/codex"
	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/crypto"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/mailbox/mailboxtest"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

var now = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

type rig struct {
	srv    *mailboxtest.Server
	cfg    *store.Config
	key    []byte
	client *mailbox.Client
}

func setup(t *testing.T) *rig {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "devlets"))
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	srv := mailboxtest.New()
	t.Cleanup(srv.Close)
	key, _ := crypto.NewKey()
	client := &mailbox.Client{Base: srv.URL, Version: "test"}
	id, wt, err := client.Create(context.Background(), crypto.TokenHash(crypto.ReadToken(key)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &store.Config{APIBase: srv.URL, BoxID: id, WriteToken: wt, Key: crypto.B64(key), Computer: "PC"}
	return &rig{srv, cfg, key, client}
}

func (r *rig) state(t *testing.T) *store.State {
	t.Helper()
	st := &store.State{Reading: contract.Reading{V: 1, Tools: map[string]contract.Tool{
		"claude": {ReadAt: now, Windows: []contract.Window{{ID: "5h", UsedPercent: 12, ResetsAt: now.Add(time.Hour)}}},
	}}}
	if err := store.SaveConfig(r.cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPushSealsAndPuts(t *testing.T) {
	r := setup(t)
	r.cfg.Claude.Hooked, r.cfg.Codex.Hooked = true, true
	st := r.state(t)
	st.Reading.Tools["codex"] = contract.Tool{ReadAt: now, Windows: []contract.Window{{ID: "5h", UsedPercent: 3, ResetsAt: now.Add(time.Hour)}}}
	_ = store.SaveState(st)
	if err := store.SaveConfig(r.cfg); err != nil {
		t.Fatal(err)
	}

	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	env, code := r.srv.PhoneGet(r.cfg.BoxID, crypto.ReadToken(r.key))
	if code != 200 {
		t.Fatalf("phone get %d", code)
	}
	pt, err := crypto.Open(r.key, r.cfg.BoxID, *env)
	if err != nil {
		t.Fatal(err)
	}
	var got contract.Reading
	if err := json.Unmarshal(pt, &got); err != nil {
		t.Fatal(err)
	}
	if got.Computer != "PC" || !got.SentAt.Equal(now) || len(got.Tools) != 2 || len(got.Hooked) != 2 {
		t.Fatalf("bad reading %+v", got)
	}
	saved, _ := store.LoadState()
	if !saved.LastPush.At.Equal(now) || !saved.NextAllowed.IsZero() {
		t.Fatalf("state not updated: %+v", saved)
	}
}

func TestPush404Unlinks(t *testing.T) {
	r := setup(t)
	claudeFile := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	codexFile := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
	claudeBefore := []byte("{\n  \"model\": \"x\",\n  \"statusLine\": {\"type\": \"command\", \"command\": \"old\"}\n}\n")
	codexBefore := []byte("model = \"gpt\"\nnotify = [\"old\"]\n")
	if err := os.WriteFile(claudeFile, claudeBefore, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexFile, codexBefore, 0o600); err != nil {
		t.Fatal(err)
	}
	cp, err := claude.Hook("/opt/devlets")
	if err != nil {
		t.Fatal(err)
	}
	xp, err := codex.Hook("/opt/devlets")
	if err != nil {
		t.Fatal(err)
	}
	cps := string(cp)
	r.cfg.Claude = store.Hook{Hooked: true, Previous: &cps}
	r.cfg.Codex = store.Hook{Hooked: true, Previous: &xp}
	st := r.state(t)
	push.UnhookClaude = func(p *string) error {
		if p == nil {
			return claude.Unhook(nil)
		}
		return claude.Unhook(json.RawMessage(*p))
	}
	t.Cleanup(func() { push.UnhookClaude = nil })

	r.srv.DeleteBox(r.cfg.BoxID)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(claudeFile); string(b) != string(claudeBefore) {
		t.Fatalf("claude settings not restored: %q", b)
	}
	if b, _ := os.ReadFile(codexFile); string(b) != string(codexBefore) {
		t.Fatalf("codex config not restored: %q", b)
	}
	if _, err := store.LoadConfig(); !errors.Is(err, store.ErrNotLinked) {
		t.Fatalf("want ErrNotLinked, got %v", err)
	}
}

func TestPush404KeepsConfigWhenUnhookFails(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	st := r.state(t)
	push.UnhookClaude = func(*string) error { return errors.New("boom") }
	t.Cleanup(func() { push.UnhookClaude = nil })
	r.srv.DeleteBox(r.cfg.BoxID)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadConfig(); err != nil {
		t.Fatalf("config must stay: %v", err)
	}
}

func TestPush429SetsNextAllowed(t *testing.T) {
	r := setup(t)
	st := r.state(t)
	r.srv.ForceRateLimit(90)
	_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now)
	saved, _ := store.LoadState()
	if want := now.Add(90 * time.Second); !saved.NextAllowed.Equal(want) {
		t.Fatalf("NextAllowed %v want %v", saved.NextAllowed, want)
	}
	if !saved.LastPush.At.IsZero() {
		t.Fatal("LastPush must stay unset")
	}
}

func TestPushFailureBacksOffAndDoubles(t *testing.T) {
	r := setup(t)
	st := r.state(t)
	r.srv.ForceStatus(500)
	at := now
	for _, want := range []time.Duration{60 * time.Second, 120 * time.Second} {
		_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, at)
		saved, _ := store.LoadState()
		if !saved.NextAllowed.Equal(at.Add(want)) {
			t.Fatalf("NextAllowed %v want +%v", saved.NextAllowed, want)
		}
		at = saved.NextAllowed
	}
}

func TestPushKeepsStatusLineWrites(t *testing.T) {
	r := setup(t)
	st := r.state(t)
	// the status line writes a newer reading while the push is running
	newer := *st
	newer.Reading.Tools = map[string]contract.Tool{"claude": {ReadAt: now, Windows: []contract.Window{{ID: "5h", UsedPercent: 50}}}}
	_ = store.SaveState(&newer)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	saved, _ := store.LoadState()
	if saved.Reading.Tools["claude"].Windows[0].UsedPercent != 50 {
		t.Fatal("status line write lost")
	}
}

func TestLockPreventsConcurrentPush(t *testing.T) {
	r := setup(t)
	st := r.state(t)
	// another process holds a fresh lock: Run does nothing
	lock := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "push.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.srv.Requests()); n != 1 { // only the box creation in setup
		t.Fatalf("pushed while locked: %d requests", n)
	}
	// a stale lock is taken over
	old := time.Now().Add(-2 * time.Minute)
	_ = os.Chtimes(lock, old, old)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.srv.Requests()); n != 2 {
		t.Fatalf("stale lock blocked: %d requests", n)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("lock not released")
	}
}

func TestStartDetachedSkipsWhenRecentOrLocked(t *testing.T) {
	setup(t)
	// never spawn the test binary if the guard regresses
	push.SetExecutable(t, func() (string, error) { return filepath.Join(t.TempDir(), "no-such-binary"), nil })
	dir := os.Getenv("DEVLETS_CONFIG_DIR")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "push.lock"), nil, 0o600)
	if err := push.StartDetached("push"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "push.started")); !os.IsNotExist(err) {
		t.Fatal("spawned despite lock")
	}
	_ = os.Remove(filepath.Join(dir, "push.lock"))
	_ = os.WriteFile(filepath.Join(dir, "push.started"), nil, 0o600)
	if err := push.StartDetached("push"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "push.log")); !os.IsNotExist(err) {
		t.Fatal("spawned despite recent start")
	}
}

func TestPartialUnhookSavesRestoredTool(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	r.cfg.Codex = store.Hook{Hooked: true}
	st := r.state(t)
	calls := 0
	push.UnhookClaude = func(*string) error { calls++; return nil }
	t.Cleanup(func() { push.UnhookClaude = nil })
	// make the Codex restore fail: config.toml is a directory
	if err := os.Mkdir(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.srv.DeleteBox(r.cfg.BoxID)
	_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now)
	got, err := store.LoadConfig()
	if err != nil {
		t.Fatalf("config must stay: %v", err)
	}
	if got.Claude.Hooked || !got.Codex.Hooked {
		t.Fatalf("want claude restored and codex still hooked: %+v %+v", got.Claude, got.Codex)
	}
	// retry (past the backoff) must not touch Claude again
	_ = push.Run(context.Background(), got, st, r.client, push.Probes{}, push.Timer, now.Add(time.Hour))
	if calls != 1 {
		t.Fatalf("claude unhooked %d times", calls)
	}
}

func (r *rig) putCount() int {
	n := 0
	for _, q := range r.srv.Requests() {
		if q.Method == "PUT" {
			n++
		}
	}
	return n
}

func TestReadCodexObeysDueRule(t *testing.T) {
	r := setup(t)
	r.cfg.Codex.Hooked = true
	st := r.state(t)
	used := 30.0
	push.SetProbeCodex(t, func(context.Context, string, []string) (contract.Tool, error) {
		return contract.Tool{ReadAt: now, Windows: []contract.Window{{ID: "primary", UsedPercent: used, ResetsAt: now.Add(time.Hour)}}}, nil
	})
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{Codex: true}, push.Notify, now); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 1 {
		t.Fatalf("first read must push, got %d PUTs", r.putCount())
	}
	// an unchanged Codex reading 6 minutes later is not worth a push (FR10)
	st, _ = store.LoadState()
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{Codex: true}, push.Notify, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 1 {
		t.Fatalf("unchanged reading pushed: %d PUTs", r.putCount())
	}
	// a 2-point move is
	used = 32
	st, _ = store.LoadState()
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{Codex: true}, push.Notify, now.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 2 {
		t.Fatalf("moved reading not pushed: %d PUTs", r.putCount())
	}
}

func TestPushOther404IsAFailure(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	st := r.state(t)
	calls := 0
	push.UnhookClaude = func(*string) error { calls++; return nil }
	t.Cleanup(func() { push.UnhookClaude = nil })
	r.srv.ForceStatus(404) // a 404 whose body is not {"error":"not_found"}
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err == nil {
		t.Fatal("want an error")
	}
	if calls != 0 {
		t.Fatal("unhooked on a foreign 404")
	}
	if _, err := store.LoadConfig(); err != nil {
		t.Fatalf("config must stay: %v", err)
	}
	if saved, _ := store.LoadState(); !saved.NextAllowed.Equal(now.Add(time.Minute)) {
		t.Fatalf("want backoff, NextAllowed %v", saved.NextAllowed)
	}
}

func TestPushGoneIgnoredAfterRelink(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	st := r.state(t)
	// another `devlets link` replaced the link while this push was running
	newer := *r.cfg
	newer.BoxID = "b_newerbox"
	if err := store.SaveConfig(&newer); err != nil {
		t.Fatal(err)
	}
	calls := 0
	push.UnhookClaude = func(*string) error { calls++; return nil }
	t.Cleanup(func() { push.UnhookClaude = nil })
	r.srv.DeleteBox(r.cfg.BoxID)
	_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now)
	got, err := store.LoadConfig()
	if err != nil || got.BoxID != "b_newerbox" || calls != 0 {
		t.Fatalf("acted on a stale 404: cfg=%+v err=%v unhooks=%d", got, err, calls)
	}
}

func TestCorruptStateHealsWithCodexReading(t *testing.T) {
	r := setup(t)
	r.cfg.Codex.Hooked = true
	if err := store.SaveConfig(r.cfg); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")
	if err := os.WriteFile(bad, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	push.SetProbeCodex(t, func(context.Context, string, []string) (contract.Tool, error) {
		return contract.Tool{ReadAt: now, Windows: []contract.Window{{ID: "primary", UsedPercent: 9, ResetsAt: now.Add(time.Hour)}}}, nil
	})
	if err := push.Run(context.Background(), r.cfg, &store.State{}, r.client, push.Probes{Codex: true}, push.Notify, now); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 1 {
		t.Fatalf("want one PUT, got %d", r.putCount())
	}
	st, err := store.LoadState()
	if err != nil || st.Reading.Tools["codex"].Windows == nil || !st.LastPush.At.Equal(now) {
		t.Fatalf("state not healed: %+v %v", st, err)
	}
}

func TestCorruptStateIsReplacedByTheAttemptOnly(t *testing.T) {
	r := setup(t)
	if err := store.SaveConfig(r.cfg); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")
	_ = os.WriteFile(bad, []byte("{broken"), 0o600)
	push.SetProbeCodex(t, func(context.Context, string, []string) (contract.Tool, error) {
		return contract.Tool{}, errors.New("no codex")
	})
	_ = push.Run(context.Background(), r.cfg, &store.State{}, r.client, push.Probes{Codex: true}, push.Notify, now)
	st, err := store.LoadState()
	if err != nil || len(st.Reading.Tools) != 0 || !st.CodexAttemptAt.Equal(now) {
		t.Fatalf("want a fresh state holding only the attempt: %+v %v", st, err)
	}
	if r.putCount() != 0 {
		t.Fatalf("nothing to send, got %d PUTs", r.putCount())
	}
}

func TestPushStampsRelayVersionNotState(t *testing.T) {
	old := push.RelayVersion
	push.RelayVersion = "0.3.0"
	t.Cleanup(func() { push.RelayVersion = old })
	r := setup(t)
	r.cfg.Claude.Hooked = true
	st := r.state(t)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	env, code := r.srv.PhoneGet(r.cfg.BoxID, crypto.ReadToken(r.key))
	if code != 200 {
		t.Fatalf("phone get %d", code)
	}
	pt, err := crypto.Open(r.key, r.cfg.BoxID, *env)
	if err != nil {
		t.Fatal(err)
	}
	var got contract.Reading
	if err := json.Unmarshal(pt, &got); err != nil {
		t.Fatal(err)
	}
	if got.RelayVersion != "0.3.0" {
		t.Fatalf("envelope relayVersion = %q", got.RelayVersion)
	}
	saved, _ := store.LoadState()
	if saved.Reading.RelayVersion != "" {
		t.Fatalf("state reading stamped: %q", saved.Reading.RelayVersion)
	}
	if saved.LastPush.Reading.RelayVersion != "0.3.0" {
		t.Fatalf("lastPush reading = %q", saved.LastPush.Reading.RelayVersion)
	}
}

func TestRunAskedAloneAppliesDueRule(t *testing.T) {
	r := setup(t)
	r.cfg.Claude.Hooked = true
	st := r.state(t)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 1 {
		t.Fatalf("first push: %d PUTs", r.putCount())
	}
	// a vetoed probe flag, 6 minutes later, with nothing moved: not due
	st, _ = store.LoadState()
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{Asked: true}, push.Timer, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 1 {
		t.Fatalf("Asked must apply the due rule: %d PUTs", r.putCount())
	}
	// without it the push goes out unconditionally
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r.putCount() != 2 {
		t.Fatalf("plain push should send: %d PUTs", r.putCount())
	}
}

// The push after a probe keeps the caller's deadline and cancel (a tick's
// 2-minute cap): a caller that has given up sends nothing.
func TestPushAfterProbeHonoursCallerCancel(t *testing.T) {
	r := setup(t)
	r.cfg.Codex = store.Hook{Hooked: true}
	r.cfg.CodexPath = "/codex"
	_ = store.SaveConfig(r.cfg)
	ctx, cancel := context.WithCancel(context.Background())
	push.SetProbeCodex(t, func(context.Context, string, []string) (contract.Tool, error) {
		cancel() // the caller gives up while the probe runs
		return contract.Tool{Windows: []contract.Window{{ID: "primary", UsedPercent: 3, ResetsAt: now.Add(time.Hour)}}, ReadAt: now}, nil
	})
	_ = push.Run(ctx, r.cfg, r.state(t), r.client, push.Probes{Codex: true}, push.Timer, now)
	if r.putCount() != 0 {
		t.Fatalf("pushed after the caller cancelled: %d PUTs", r.putCount())
	}
}

func TestSelectAfterRunNotifyRunsTheCodexProbe(t *testing.T) {
	r := setup(t)
	r.cfg.Codex = store.Hook{Hooked: true}
	r.cfg.CodexPath = "/codex"
	_ = store.SaveConfig(r.cfg)
	var started [][]string
	old := codex.StartPush
	codex.StartPush = func(args ...string) error { started = append(started, args); return nil }
	t.Cleanup(func() { codex.StartPush = old })
	payload := `{"type":"agent-turn-complete"}`
	if err := codex.RunNotify([]string{payload}, r.cfg, now); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 {
		t.Fatalf("notify did not start a push: %v", started)
	}
	st, _ := store.LoadState()
	if !st.CodexAttemptAt.Equal(now) {
		t.Fatalf("RunNotify saved no attempt: %+v", st)
	}
	p, why := push.Select(r.cfg, st, true, false, now)
	if !p.Codex || why != push.Notify || !p.Asked {
		t.Fatalf("Select = %+v %v", p, why)
	}
	ran := 0
	push.SetProbeCodex(t, func(context.Context, string, []string) (contract.Tool, error) {
		ran++
		return contract.Tool{ReadAt: now, Windows: []contract.Window{{ID: "primary", UsedPercent: 4, ResetsAt: now.Add(time.Hour)}}}, nil
	})
	if err := push.Run(context.Background(), r.cfg, st, r.client, p, why, now); err != nil {
		t.Fatal(err)
	}
	if ran != 1 {
		t.Fatalf("codex probe ran %d times", ran)
	}
}

func TestSelectGatesEachFlag(t *testing.T) {
	cfg := &store.Config{ClaudePath: "/c", CodexPath: "/x"}
	cfg.Claude.Hooked, cfg.Codex.Hooked = true, true
	st := &store.State{}
	p, why := push.Select(cfg, st, false, true, now)
	if !p.Claude || p.Codex || why != push.Stop {
		t.Fatalf("%+v %v", p, why)
	}
	st.ClaudeAttemptAt = now.Add(-time.Minute)
	p, why = push.Select(cfg, st, false, true, now)
	if p.Claude || !p.Asked || why != push.Timer {
		t.Fatalf("vetoed flag must stay Asked only: %+v %v", p, why)
	}
	if p, _ = push.Select(cfg, st, false, false, now); p.Asked {
		t.Fatal("no flag, not asked")
	}
}

func TestPush404RemovesBackground(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	r.cfg.Background = store.Background{Timer: true, StopHook: true}
	st := r.state(t)
	push.UnhookClaude = func(*string) error { return nil }
	var removed, sawHookedClaude bool
	push.RemoveBackground = func(cfg *store.Config) error {
		removed = true
		sawHookedClaude = cfg.Claude.Hooked // background goes first, tools after
		return nil
	}
	t.Cleanup(func() { push.UnhookClaude, push.RemoveBackground = nil, nil })
	r.srv.DeleteBox(r.cfg.BoxID)
	if err := push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now); err != nil {
		t.Fatal(err)
	}
	if !removed || !sawHookedClaude {
		t.Fatalf("removed %v, hooked at the time %v", removed, sawHookedClaude)
	}
	if _, err := store.LoadConfig(); !errors.Is(err, store.ErrNotLinked) {
		t.Fatalf("want ErrNotLinked, got %v", err)
	}
}

func TestPush404KeepsConfigWhenBackgroundRemovalFails(t *testing.T) {
	r := setup(t)
	r.cfg.Claude = store.Hook{Hooked: true}
	r.cfg.Background = store.Background{Timer: true}
	st := r.state(t)
	push.UnhookClaude = func(*string) error { return nil }
	push.RemoveBackground = func(*store.Config) error { return errors.New("denied") }
	t.Cleanup(func() { push.UnhookClaude, push.RemoveBackground = nil, nil })
	r.srv.DeleteBox(r.cfg.BoxID)
	_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now)
	cfg, err := store.LoadConfig()
	if err != nil || !cfg.Background.Timer {
		t.Fatalf("config must stay with the flag: %v %+v", err, cfg)
	}
}

func TestPush404KeepsConfigWhenBackgroundRemovalIsNotWired(t *testing.T) {
	r := setup(t)
	r.cfg.Background = store.Background{StopHook: true}
	st := r.state(t)
	push.RemoveBackground = nil
	r.srv.DeleteBox(r.cfg.BoxID)
	_ = push.Run(context.Background(), r.cfg, st, r.client, push.Probes{}, push.Timer, now)
	if cfg, err := store.LoadConfig(); err != nil || !cfg.Background.StopHook {
		t.Fatalf("config must stay: %v %+v", err, cfg)
	}
}
