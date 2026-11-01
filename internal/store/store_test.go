package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
)

func useTemp(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("DEVLETS_CONFIG_DIR", d)
	return d
}

func TestConfigRoundTrip(t *testing.T) {
	useTemp(t)
	if _, err := LoadConfig(); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("want ErrNotLinked, got %v", err)
	}
	prev := `{"a":1}`
	c := &Config{APIBase: "https://x", BoxID: "b", WriteToken: "w", Key: "k", Computer: "pc",
		Claude: Hook{Hooked: true, Previous: &prev}, Codex: Hook{Hooked: true}}
	if err := SaveConfig(c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.BoxID != "b" || got.Key != "k" || got.Claude.Previous == nil || *got.Claude.Previous != prev || got.Codex.Previous != nil || !got.Codex.Hooked {
		t.Fatalf("round trip differs: %+v", got)
	}
}

func TestStateRoundTripAndRemove(t *testing.T) {
	dir := useTemp(t)
	s, err := LoadState()
	if err != nil || s == nil {
		t.Fatalf("missing state should be empty, got %v %v", s, err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	s.Reading = contract.Reading{V: 1, Computer: "pc"}
	s.LastPush = Pushed{At: now, Reading: s.Reading}
	s.NextAllowed = now.Add(time.Minute)
	if err := SaveState(s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastPush.At.Equal(now) || got.LastPush.At.Location() != time.UTC || got.NextAllowed.Location() != time.UTC {
		t.Fatalf("times not UTC/equal: %+v", got)
	}
	_ = SaveConfig(&Config{BoxID: "b"})
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("dir should be gone: %v", err)
	}
	if err := Remove(); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

func TestConfigPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits are not enforced on Windows; the user profile ACL applies")
	}
	dir := useTemp(t)
	if err := SaveConfig(&Config{BoxID: "b"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
}

func TestDirPerOS(t *testing.T) {
	t.Setenv("DEVLETS_CONFIG_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	app := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("APPDATA", app)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	var want string
	switch runtime.GOOS {
	case "windows":
		want = filepath.Join(app, "Devlets")
	case "darwin":
		want = filepath.Join(home, "Library", "Application Support", "Devlets")
	default:
		want = filepath.Join(xdg, "devlets")
	}
	got, err := Dir()
	if err != nil || got != want {
		t.Fatalf("Dir() = %q, %v; want %q", got, err, want)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Setenv("XDG_CONFIG_HOME", "")
		got, _ := Dir()
		if got != filepath.Join(home, ".config", "devlets") {
			t.Fatalf("fallback = %q", got)
		}
	}
	t.Setenv("DEVLETS_CONFIG_DIR", "/override")
	if got, _ := Dir(); got != "/override" {
		t.Fatalf("override = %q", got)
	}
}

func TestRemoveDespiteHeldPushLog(t *testing.T) {
	d := useTemp(t)
	if err := SaveConfig(&Config{BoxID: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveState(&State{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"push.started", "push.lock"} {
		_ = os.WriteFile(filepath.Join(d, n), nil, 0o600)
	}
	// a running push holds push.log open (Windows then refuses to delete it)
	lf, err := os.OpenFile(filepath.Join(d, "push.log"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := Remove(); err != nil {
		t.Fatalf("Remove failed over a held push.log: %v", err)
	}
	for _, n := range []string{"config.json", "state.json", "push.started", "push.lock"} {
		if _, err := os.Stat(filepath.Join(d, n)); !os.IsNotExist(err) {
			t.Errorf("%s left behind", n)
		}
	}
}

func TestNewFieldsRoundTrip(t *testing.T) {
	useTemp(t)
	c := &Config{APIBase: "https://x", BoxID: "b", WriteToken: "w", Key: "k", Computer: "pc",
		ClaudePath: "/bin/claude", CodexPath: "/bin/codex", ProbeEnv: []string{"A=1", "B=2"}, ClaudeProbeOff: true,
		Background: Background{Timer: true, StopHook: true, Declined: true, CreatedHooks: true, CreatedStop: true}}
	if err := SaveConfig(c); err != nil {
		t.Fatal(err)
	}
	gc, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, gc) {
		t.Fatalf("config differs: %+v vs %+v", gc, c)
	}

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.FixedZone("x", 8*3600))
	s := &State{ClaudeAttemptAt: at, ClaudeCheck: Check{SeenAt: at, Same: 2, Probes: 5},
		CodexCheck: Check{SeenAt: at, Probes: 1}, LastTickAt: at, LatestVersion: "0.3.0", LatestCheckedAt: at}
	if err := SaveState(s); err != nil {
		t.Fatal(err)
	}
	gs, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	for name, tm := range map[string]time.Time{"ClaudeAttemptAt": gs.ClaudeAttemptAt, "ClaudeCheck.SeenAt": gs.ClaudeCheck.SeenAt,
		"CodexCheck.SeenAt": gs.CodexCheck.SeenAt, "LastTickAt": gs.LastTickAt, "LatestCheckedAt": gs.LatestCheckedAt} {
		if tm.Location() != time.UTC || !tm.Equal(at) {
			t.Fatalf("%s not UTC/equal: %v", name, tm)
		}
	}
	if gs.ClaudeCheck.Same != 2 || gs.ClaudeCheck.Probes != 5 || gs.CodexCheck.Probes != 1 || gs.LatestVersion != "0.3.0" {
		t.Fatalf("state differs: %+v", gs)
	}
	if gs.Check("claude") != &gs.ClaudeCheck || gs.Check("codex") != &gs.CodexCheck || gs.Check("x") != nil {
		t.Fatal("Check lookup wrong")
	}
}

func TestOldFilesStillLoad(t *testing.T) {
	d := useTemp(t)
	cfg := `{"apiBase":"https://x","boxId":"b","writeToken":"w","key":"k","computer":"pc","claude":{"hooked":true},"codex":{"hooked":false}}`
	st := `{"reading":{},"lastPush":{"at":"2026-10-01T00:00:00Z","reading":{}},"nextAllowed":"0001-01-01T00:00:00Z","codexAttemptAt":"0001-01-01T00:00:00Z","updateCheckedAt":"0001-01-01T00:00:00Z"}`
	os.WriteFile(filepath.Join(d, "config.json"), []byte(cfg), 0o600)
	os.WriteFile(filepath.Join(d, "state.json"), []byte(st), 0o600)
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.ClaudePath != "" || c.CodexPath != "" || c.ProbeEnv != nil || c.ClaudeProbeOff || c.Background != (Background{}) || !c.Claude.Hooked {
		t.Fatalf("config not zero: %+v", c)
	}
	s, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if !s.ClaudeAttemptAt.IsZero() || s.ClaudeCheck != (Check{}) || s.CodexCheck != (Check{}) || !s.LastTickAt.IsZero() || s.LatestVersion != "" || !s.LatestCheckedAt.IsZero() {
		t.Fatalf("state not zero: %+v", s)
	}
}
