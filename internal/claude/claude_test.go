package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

var helperBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "devlets-helper")
	if err != nil {
		panic(err)
	}
	helperBin = filepath.Join(dir, "helper")
	if os.PathSeparator == '\\' {
		helperBin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", helperBin, "./testdata/helper").CombinedOutput(); err != nil {
		panic(string(out))
	}
	// First run of a fresh exe can take over a second under antivirus scans.
	_ = exec.Command(helperBin, "warm").Run()
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "claude", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseGolden(t *testing.T) {
	tool, ok := ParseStatusLine(golden(t, "claude-statusline-with-rate-limits.json"))
	if !ok || len(tool.Windows) != 2 {
		t.Fatalf("ok=%v tool=%+v", ok, tool)
	}
	w := tool.Windows
	if w[0].ID != "five_hour" || w[0].UsedPercent != 4 || !w[0].ResetsAt.Equal(time.Unix(1792273200, 0)) || w[0].ResetsAt.Location() != time.UTC {
		t.Fatalf("five_hour %+v", w[0])
	}
	if w[1].ID != "seven_day" || w[1].UsedPercent != 53 || !w[1].ResetsAt.Equal(time.Unix(1792378800, 0)) {
		t.Fatalf("seven_day %+v", w[1])
	}
}

func TestOnlyFiveHour(t *testing.T) {
	tool, ok := ParseStatusLine(golden(t, "claude-statusline-only-five-hour.json"))
	if !ok || len(tool.Windows) != 1 || tool.Windows[0].ID != "five_hour" {
		t.Fatalf("ok=%v tool=%+v", ok, tool)
	}
}

func TestClampsUsedPercent(t *testing.T) {
	in := `{"rate_limits":{"five_hour":{"used_percentage":104.2,"resets_at":1792273200},"seven_day":{"used_percentage":-1,"resets_at":1792378800}}}`
	tool, ok := ParseStatusLine([]byte(in))
	if !ok || tool.Windows[0].UsedPercent != 100 || tool.Windows[1].UsedPercent != 0 {
		t.Fatalf("%v %+v", ok, tool)
	}
}

type env struct {
	cfg    *store.Config
	pushes [][]string
}

func setup(t *testing.T, previous *string) *env {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", t.TempDir())
	e := &env{cfg: &store.Config{Computer: "PC", Claude: store.Hook{Hooked: true, Previous: previous}}}
	StartPush = func(args ...string) error { e.pushes = append(e.pushes, args); return nil }
	t.Cleanup(func() { StartPush = nil })
	return e
}

var now = time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)

func prevCmd(args string) *string {
	raw, _ := json.Marshal(map[string]any{"type": "command", "command": `"` + filepath.ToSlash(helperBin) + `"` + args, "padding": 0})
	s := string(raw)
	return &s
}

func TestStatusLineWithoutRateLimits(t *testing.T) {
	e := setup(t, prevCmd(""))
	var out bytes.Buffer
	if err := RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-without-rate-limits.json")), &out, e.cfg, now); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "PREV[") {
		t.Fatalf("chained output missing: %q", out.String())
	}
	st, _ := store.LoadState()
	if len(st.Reading.Tools) != 0 || len(e.pushes) != 0 {
		t.Fatalf("wrote reading or pushed: %+v %v", st, e.pushes)
	}
}

func TestChainPassesStdinAndPrintsOutput(t *testing.T) {
	e := setup(t, prevCmd(""))
	var out bytes.Buffer
	if err := RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &out, e.cfg, now); err != nil {
		t.Fatal(err)
	}
	if out.String() != "PREV[Opus 5.5]" {
		t.Fatalf("got %q", out.String())
	}
	st, _ := store.LoadState()
	c, ok := st.Reading.Tools["claude"]
	if !ok || len(c.Windows) != 2 || !c.ReadAt.Equal(now) || st.Reading.Computer != "PC" || !reflect.DeepEqual(st.Reading.Hooked, []string{"claude"}) {
		t.Fatalf("state %+v", st.Reading)
	}
	if len(e.pushes) != 1 || e.pushes[0][0] != "push" {
		t.Fatalf("pushes %v", e.pushes)
	}
}

func TestNoPreviousPrintsNothing(t *testing.T) {
	e := setup(t, nil)
	var out bytes.Buffer
	_ = RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &out, e.cfg, now)
	if out.Len() != 0 {
		t.Fatalf("got %q", out.String())
	}
}

func TestNotDueDoesNotPush(t *testing.T) {
	e := setup(t, nil)
	in := golden(t, "claude-statusline-with-rate-limits.json")
	_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now)
	st, _ := store.LoadState()
	st.LastPush = store.Pushed{At: now, Reading: st.Reading}
	_ = store.SaveState(st)
	e.pushes = nil
	_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now.Add(time.Minute))
	if len(e.pushes) != 0 {
		t.Fatalf("pushed %v", e.pushes)
	}
}

func TestChainTimeout(t *testing.T) {
	e := setup(t, prevCmd(" sleep"))
	var out bytes.Buffer
	start := time.Now()
	if err := RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &out, e.cfg, now); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	if strings.Contains(out.String(), "late") {
		t.Fatalf("got %q", out.String())
	}
	if st, _ := store.LoadState(); len(st.Reading.Tools) != 1 {
		t.Fatal("reading not recorded after timeout")
	}
}

func tempSettings(t *testing.T) string {
	d := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", d)
	return filepath.Join(d, "settings.json")
}

func TestHookUnhookRestoresBytes(t *testing.T) {
	cases := map[string]string{
		"previous with padding": "{\r\n\t\"model\":   \"opus\",\r\n\t\"statusLine\" :  {\"type\": \"command\",   \"command\":\"node x.js\", \"padding\":0},\r\n  \"env\": {\"A\":\"1\"}\r\n}\r\n",
		"previous last key":     "{\n  \"a\": [1,2,   3],\n  \"statusLine\": {\"type\":\"command\",\"command\":\"echo hi\"}\n}",
		"previous string":       "{ \"statusLine\":   \"weird\"  , \"b\":2 }\n",
	}
	for name, orig := range cases {
		t.Run(name, func(t *testing.T) {
			p := tempSettings(t)
			os.WriteFile(p, []byte(orig), 0o600)
			prev, err := Hook("/usr/local/bin/devlets")
			if err != nil || prev == nil {
				t.Fatalf("prev=%s err=%v", prev, err)
			}
			hooked, _ := os.ReadFile(p)
			if !strings.Contains(string(hooked), "/usr/local/bin/devlets claude-statusline") {
				t.Fatalf("not hooked: %s", hooked)
			}
			if err := Unhook(prev); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(p)
			if string(got) != orig {
				t.Fatalf("bytes differ:\n%q\n%q", got, orig)
			}
		})
	}
}

func TestHookUnhookAbsent(t *testing.T) {
	for name, orig := range map[string]string{
		"keys":    "{\n  \"model\": \"opus\",\n  \"env\": {\"A\": \"1\"}\n}\n",
		"empty":   "{}",
		"missing": "",
	} {
		t.Run(name, func(t *testing.T) {
			p := tempSettings(t)
			if orig != "" {
				os.WriteFile(p, []byte(orig), 0o600)
			}
			prev, err := Hook("/opt/devlets")
			if err != nil || prev != nil {
				t.Fatalf("prev=%s err=%v", prev, err)
			}
			if err := Unhook(prev); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(p)
			if orig == "" {
				orig = "{}"
			}
			var a, b any
			if json.Unmarshal(got, &a) != nil || json.Unmarshal([]byte(orig), &b) != nil || !reflect.DeepEqual(a, b) {
				t.Fatalf("not JSON-equal: %s vs %s", got, orig)
			}
		})
	}
}

func TestHookKeepsPadding(t *testing.T) {
	p := tempSettings(t)
	os.WriteFile(p, []byte(`{"statusLine":{"type":"command","command":"old","padding":2}}`), 0o600)
	abs, _ := filepath.Abs("/opt/my tools/devlets")
	wantCmd := `"` + filepath.ToSlash(abs) + `" claude-statusline`
	if _, err := Hook("/opt/my tools/devlets"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	var s struct {
		StatusLine struct {
			Type, Command string
			Padding       int
		}
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.StatusLine.Padding != 2 || s.StatusLine.Type != "command" || s.StatusLine.Command != wantCmd {
		t.Fatalf("%+v", s)
	}
}

func TestHookAdoptsOurOwnCommand(t *testing.T) {
	for name, cmd := range map[string]string{
		"plain":        "/old/place/devlets claude-statusline",
		"quoted exe":   `"C:/Program Files/Devlets/devlets.exe" claude-statusline`,
		"escaped path": `"/home/a b/\$x/devlets" claude-statusline`,
	} {
		t.Run(name, func(t *testing.T) {
			p := tempSettings(t)
			raw, _ := json.Marshal(map[string]any{"statusLine": map[string]any{"type": "command", "command": cmd}, "theme": "dark"})
			os.WriteFile(p, raw, 0o600)
			prev, err := Hook("/usr/local/bin/devlets")
			if err != nil {
				t.Fatal(err)
			}
			if prev != nil {
				t.Fatalf("our own command saved as previous: %s", prev)
			}
			got, _ := os.ReadFile(p)
			if !strings.Contains(string(got), "/usr/local/bin/devlets claude-statusline") || strings.Contains(string(got), "old/place") {
				t.Fatalf("not re-pointed at this binary: %s", got)
			}
		})
	}
}

func TestHookDoesNotAdoptOtherCommands(t *testing.T) {
	p := tempSettings(t)
	os.WriteFile(p, []byte(`{"statusLine":{"type":"command","command":"node devlets-like.js claude-statusline-ish"}}`), 0o600)
	prev, err := Hook("/usr/local/bin/devlets")
	if err != nil || prev == nil {
		t.Fatalf("prev=%s err=%v", prev, err)
	}
}

func TestChainedCommandSeesMarker(t *testing.T) {
	e := setup(t, prevCmd(" env"))
	var out bytes.Buffer
	_ = RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &out, e.cfg, now)
	if out.String() != "CHAINED[1]" {
		t.Fatalf("got %q", out.String())
	}
}

func TestChainedDevletsDoesNotChainAgain(t *testing.T) {
	e := setup(t, prevCmd(""))
	t.Setenv("DEVLETS_CHAINED", "1")
	var out bytes.Buffer
	if err := RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &out, e.cfg, now); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("a chained devlets chained again: %q", out.String())
	}
}

func TestUnhookLeavesUserEdit(t *testing.T) {
	prev := json.RawMessage(`{"type":"command","command":"old"}`)
	for name, c := range map[string]string{
		"changed": "{\n  \"statusLine\": {\"type\": \"command\", \"command\": \"theirs\"}\n}\n",
		"removed": "{\n  \"theme\": \"dark\"\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := tempSettings(t)
			os.WriteFile(p, []byte(c), 0o600)
			if err := Unhook(prev); !errors.Is(err, ErrUserChanged) {
				t.Fatalf("want ErrUserChanged, got %v", err)
			}
			if b, _ := os.ReadFile(p); string(b) != c {
				t.Fatalf("user's settings changed: %q", b)
			}
		})
	}
	// nothing there and nothing to put back: already as it was
	p := tempSettings(t)
	os.WriteFile(p, []byte(`{"theme":"dark"}`), 0o600)
	if err := Unhook(nil); err != nil {
		t.Fatal(err)
	}
}

func TestHookUnhookThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	real := filepath.Join(t.TempDir(), "dotfiles-settings.json")
	orig := `{"statusLine":{"type":"command","command":"old"}}`
	os.WriteFile(real, []byte(orig), 0o600)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	prev, err := Hook("/opt/devlets")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("settings.json is no longer a symlink")
	}
	if b, _ := os.ReadFile(real); !strings.Contains(string(b), "claude-statusline") {
		t.Fatalf("target not hooked: %s", b)
	}
	if err := Unhook(prev); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(real); string(b) != orig {
		t.Fatalf("not restored: %s", b)
	}
	if fi, _ := os.Stat(real); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestHookKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	p := tempSettings(t)
	os.WriteFile(p, []byte(`{}`), 0o600)
	if _, err := Hook("/opt/devlets"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestCorruptStateHealsWithClaudeReading(t *testing.T) {
	e := setup(t, nil)
	bad := filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "state.json")
	os.WriteFile(bad, []byte("{broken"), 0o600)
	_ = RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-without-rate-limits.json")), &bytes.Buffer{}, e.cfg, now)
	if b, _ := os.ReadFile(bad); string(b) != "{broken" {
		t.Fatal("replaced without a reading")
	}
	_ = RunStatusLine(bytes.NewReader(golden(t, "claude-statusline-with-rate-limits.json")), &bytes.Buffer{}, e.cfg, now)
	st, err := store.LoadState()
	if err != nil || len(st.Reading.Tools["claude"].Windows) != 2 || len(e.pushes) != 1 {
		t.Fatalf("not healed: %+v %v pushes=%v", st, err, e.pushes)
	}
}

func TestStatusLineRedrawDoesNotPushForVersion(t *testing.T) {
	old := push.RelayVersion
	push.RelayVersion = "0.3.0"
	t.Cleanup(func() { push.RelayVersion = old })
	e := setup(t, nil)
	in := golden(t, "claude-statusline-with-rate-limits.json")
	_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now)
	// a push that stamped the version, as push.Run records it
	st, _ := store.LoadState()
	stamped := st.Reading
	stamped.RelayVersion = "0.3.0"
	st.LastPush = store.Pushed{At: now, Reading: stamped}
	_ = store.SaveState(st)
	e.pushes = nil
	for i := 1; i <= 50; i++ {
		_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now.Add(time.Duration(i)*time.Second))
	}
	if len(e.pushes) != 0 {
		t.Fatalf("pushed %d times", len(e.pushes))
	}
}

func TestStatusLineSeenAtThrottled(t *testing.T) {
	e := setup(t, nil)
	in := golden(t, "claude-statusline-with-rate-limits.json")
	_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now)
	st, _ := store.LoadState()
	st.ClaudeCheck.Same = 2
	_ = store.SaveState(st)
	for i := 1; i <= 100; i++ {
		_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, now.Add(time.Duration(i)*300*time.Millisecond))
	}
	st, _ = store.LoadState()
	if !st.ClaudeCheck.SeenAt.Equal(now) || st.ClaudeCheck.Same != 2 {
		t.Fatalf("written within a minute: %+v", st.ClaudeCheck)
	}
	later := now.Add(61 * time.Second)
	_ = RunStatusLine(bytes.NewReader(in), &bytes.Buffer{}, e.cfg, later)
	st, _ = store.LoadState()
	if !st.ClaudeCheck.SeenAt.Equal(later) || st.ClaudeCheck.Same != 0 {
		t.Fatalf("not written after a minute: %+v", st.ClaudeCheck)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stopJSON is the JSON string HookStop writes for the Stop command.
func stopJSON(bin string) string {
	b, _ := json.Marshal(shellPath(bin) + " claude-stop")
	return string(b)
}

func TestHookStopFreshAndUndo(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "devlets")
	p := tempSettings(t)
	orig := `{"theme":"dark"}`
	os.WriteFile(p, []byte(orig), 0o644)
	created, err := HookStop(bin, StopCreated{})
	if err != nil || !created.Hooks || !created.Stop {
		t.Fatalf("%+v %v", created, err)
	}
	got := readFile(t, p)
	if !strings.Contains(got, `"command":`+stopJSON(bin)) || !strings.Contains(got, `"async":true`) || !strings.Contains(got, `"theme":"dark"`) {
		t.Fatalf("hooked: %s", got)
	}
	if err := UnhookStop(created); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != orig {
		t.Fatalf("not restored: %q", got)
	}
}

func TestHookStopKeepsUserHooks(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "devlets")
	p := tempSettings(t)
	for name, orig := range map[string]string{
		"compact": `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"a"}]}],"Stop":[{"hooks":[{"type":"command","command":"b"}]}]},"x":1}`,
		"pretty":  "{\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [{\"type\": \"command\", \"command\": \"b\"}]\n      }\n    ]\n  },\n  \"x\": 1\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			os.WriteFile(p, []byte(orig), 0o644)
			created, err := HookStop(bin, StopCreated{})
			if err != nil || created.Hooks || created.Stop {
				t.Fatalf("%+v %v", created, err)
			}
			got := readFile(t, p)
			if strings.Index(got, `"command":"b"`)+strings.Index(got, `"command": "b"`) < 0 || strings.Index(got, "claude-stop") < strings.Index(got, `"b"`) {
				t.Fatalf("ours not after theirs: %s", got)
			}
			if err := UnhookStop(created); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, p); got != orig {
				t.Fatalf("not restored:\nwant %q\ngot  %q", orig, got)
			}
		})
	}
}

func TestHookStopAdoptsExisting(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "devlets")
	p := tempSettings(t)
	orig := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/old/place/devlets claude-stop","async":true}]}]}}`
	os.WriteFile(p, []byte(orig), 0o644)
	carried := StopCreated{Hooks: true, Stop: true}
	created, err := HookStop(bin, carried)
	if err != nil || created != carried {
		t.Fatalf("%+v %v", created, err)
	}
	got := readFile(t, p)
	if strings.Count(got, "claude-stop") != 1 || strings.Contains(got, "/old/place") || !strings.Contains(got, stopJSON(bin)) {
		t.Fatalf("got %s", got)
	}
}

func TestUnhookStopUserChanged(t *testing.T) {
	p := tempSettings(t)
	orig := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done"}]}]}}`
	os.WriteFile(p, []byte(orig), 0o644)
	err := UnhookStop(StopCreated{Hooks: true, Stop: true})
	if !errors.Is(err, ErrStopChanged) || err.Error() != "Claude Code's Stop hook was changed after linking; left as it is" {
		t.Fatalf("err %v", err)
	}
	if got := readFile(t, p); got != orig {
		t.Fatalf("touched: %s", got)
	}
}

// A user's own hook that happens to end in " claude-stop" is not ours: it is
// neither adopted by HookStop nor removed by UnhookStop.
func TestStopHookLeavesForeignClaudeStop(t *testing.T) {
	p := tempSettings(t)
	orig := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-notifier claude-stop"}]}]}}`
	os.WriteFile(p, []byte(orig), 0o644)
	if err := UnhookStop(StopCreated{}); !errors.Is(err, ErrStopChanged) {
		t.Fatalf("unhook err %v", err)
	}
	if got := readFile(t, p); got != orig {
		t.Fatalf("unhook touched: %s", got)
	}
	exe := filepath.Join(t.TempDir(), "devlets")
	if _, err := HookStop(exe, StopCreated{}); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, p)
	if !strings.Contains(got, "my-notifier claude-stop") || strings.Count(got, "claude-stop") != 2 {
		t.Fatalf("foreign hook not kept beside ours: %s", got)
	}
	if err := UnhookStop(StopCreated{}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != orig {
		t.Fatalf("after unhook: %s", got)
	}
}

func TestUnhookStopRefusesUnexpectedShape(t *testing.T) {
	p := tempSettings(t)
	orig := `{"hooks":{"Stop":{"hooks":[{"type":"command","command":"/x/devlets claude-stop"}]}}}`
	os.WriteFile(p, []byte(orig), 0o644)
	if err := UnhookStop(StopCreated{Hooks: true, Stop: true}); err == nil || errors.Is(err, ErrStopChanged) {
		t.Fatalf("err %v", err)
	}
	if got := readFile(t, p); got != orig {
		t.Fatalf("touched: %s", got)
	}
}

func TestHookStopQuotesPath(t *testing.T) {
	spaced := filepath.Join(t.TempDir(), "my tools", "devlets")
	p := tempSettings(t)
	os.WriteFile(p, []byte("{}"), 0o644)
	if _, err := HookStop(spaced, StopCreated{}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); !strings.Contains(got, `\"`+filepath.ToSlash(spaced)+`\" claude-stop`) {
		t.Fatalf("got %s", got)
	}
}
