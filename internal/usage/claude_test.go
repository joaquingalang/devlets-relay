package usage

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

var fakeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "devlets-usage")
	if err != nil {
		panic(err)
	}
	fakeBin = filepath.Join(dir, "fakeclaude")
	if runtime.GOOS == "windows" {
		fakeBin += ".exe"
	}
	if b, err := exec.Command("go", "build", "-o", fakeBin, "./testdata/fakeclaude").CombinedOutput(); err != nil {
		panic(string(b))
	}
	_ = exec.Command(fakeBin, "--version").Run() // first run of a fresh exe can be slow under antivirus
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// useFake points the fake at a fixture and isolates every user path.
func useFake(t *testing.T, fixture string) (record string, cfg string) {
	t.Helper()
	home := t.TempDir()
	cfg = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DEVLETS_CONFIG_DIR", cfg)
	abs, _ := filepath.Abs(filepath.Join("testdata", fixture))
	t.Setenv("FAKECLAUDE_FIXTURE", abs)
	record = filepath.Join(t.TempDir(), "rec.json")
	t.Setenv("FAKECLAUDE_RECORD", record)
	return record, cfg
}

func TestReadClaudeOK(t *testing.T) {
	record, cfg := useFake(t, "usage-ok.jsonl")
	res, err := ReadClaude(context.Background(), fakeBin, nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasReading || res.Spent {
		t.Fatalf("%+v", res)
	}
	w := res.Tool.Windows
	if len(w) != 2 || w[0].ID != "five_hour" || w[0].UsedPercent != 9 || w[1].ID != "seven_day" || w[1].UsedPercent != 41 {
		t.Fatalf("windows %+v", w)
	}
	want := time.Date(2026, 11, 1, 20, 20, 0, 868320000, time.UTC)
	if !w[0].ResetsAt.Equal(want) || w[0].ResetsAt.Location() != time.UTC {
		t.Fatalf("resets %v", w[0].ResetsAt)
	}
	if res.Tool.ReadAt.IsZero() {
		t.Fatal("ReadAt unset")
	}
	var rec struct {
		Args []string
		Cwd  string
	}
	b, _ := os.ReadFile(record)
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"--safe-mode", "-p", "/usage", "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
	if !reflect.DeepEqual(rec.Args, wantArgs) {
		t.Fatalf("argv %v", rec.Args)
	}
	if got, _ := filepath.EvalSymlinks(rec.Cwd); got != func() string { p, _ := filepath.EvalSymlinks(cfg); return p }() {
		t.Fatalf("cwd %q want %q", rec.Cwd, cfg)
	}
}

func TestReadClaudeSpent(t *testing.T) {
	useFake(t, "usage-spent.jsonl")
	res, err := ReadClaude(context.Background(), fakeBin, nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Spent || res.HasReading {
		t.Fatalf("%+v", res)
	}
}

func TestReadClaudeTimeoutTripsGuard(t *testing.T) {
	useFake(t, "usage-spent.jsonl")
	t.Setenv("FAKECLAUDE_SLEEP", "1")
	start := time.Now()
	res, _ := ReadClaude(context.Background(), fakeBin, nil, 500*time.Millisecond)
	if !res.Spent || res.HasReading {
		t.Fatalf("%+v", res)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

// A caller's own cancellation (Ctrl-C, the tick's overall limit) is not the
// probe's timeout: it must not trip the guard, which would turn probes off.
func TestReadClaudeParentCancelIsNotSpent(t *testing.T) {
	useFake(t, "usage-spent.jsonl")
	t.Setenv("FAKECLAUDE_SLEEP", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	res, err := ReadClaude(ctx, fakeBin, nil, 10*time.Second)
	if err == nil || res.Spent || res.HasReading {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestReadClaudeNoReport(t *testing.T) {
	useFake(t, "usage-none.jsonl")
	res, err := ReadClaude(context.Background(), fakeBin, nil, 10*time.Second)
	if err != nil || res.HasReading || res.Spent {
		t.Fatalf("%v %+v", err, res)
	}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func TestProbeEnvDropsSessionVarsOnly(t *testing.T) {
	pathKey := "PATH"
	sep := string(os.PathListSeparator)
	if runtime.GOOS == "windows" {
		pathKey = "Path"
	}
	base := []string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_CODE_GIT_BASH_PATH=/g", "HTTPS_PROXY=orig", pathKey + "=/usr/bin"}
	saved := []string{"HTTPS_PROXY=p", "NO_PROXY=n", "DEVLETS_NODE_DIR=/node"}
	got := envMap(ProbeEnv(base, saved, "/bin1"))
	if _, ok := got["CLAUDECODE"]; ok {
		t.Fatal("CLAUDECODE kept")
	}
	if _, ok := got["CLAUDE_CODE_SESSION_ID"]; ok {
		t.Fatal("session id kept")
	}
	if got["CLAUDE_CONFIG_DIR"] != "/c" || got["CLAUDE_CODE_GIT_BASH_PATH"] != "/g" {
		t.Fatalf("kept vars lost: %v", got)
	}
	if got["HTTPS_PROXY"] != "orig" || got["NO_PROXY"] != "n" {
		t.Fatalf("saved merge: %v", got)
	}
	if _, ok := got["DEVLETS_NODE_DIR"]; ok {
		t.Fatal("DEVLETS_NODE_DIR passed on")
	}
	if want := "/bin1" + sep + "/node" + sep + "/usr/bin"; got[pathKey] != want {
		t.Fatalf("PATH %q want %q", got[pathKey], want)
	}
}

func TestClaudeVersionOK(t *testing.T) {
	cases := map[string]bool{"2.1.316 (Claude Code)": true, "2.1.400": true, "2.2.0": true, "3.0.0": true, "2.1.315": false, "2.0.999": false, "garbage": false}
	for out, want := range cases {
		t.Setenv("FAKECLAUDE_VERSION", out)
		if got := ClaudeVersionOK(context.Background(), fakeBin); got != want {
			t.Errorf("%q: got %v want %v", out, got, want)
		}
	}
}

// A claude that dies before printing anything spent nothing: an error, so the
// guard does not trip forever on a missing node or a signed-out login.
func TestReadClaudeExitWithoutOutputIsError(t *testing.T) {
	useFake(t, "usage-none.jsonl")
	empty := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_FIXTURE", empty)
	t.Setenv("FAKECLAUDE_EXIT", "1")
	res, err := ReadClaude(context.Background(), fakeBin, nil, 10*time.Second)
	if err == nil || res.Spent || res.HasReading {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestReadClaudeExitAfterRealModelIsSpent(t *testing.T) {
	useFake(t, "usage-spent.jsonl")
	t.Setenv("FAKECLAUDE_EXIT", "1")
	res, err := ReadClaude(context.Background(), fakeBin, nil, 10*time.Second)
	if err != nil || !res.Spent {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestParseUsageModelAbsentWithoutTokensIsNotSpent(t *testing.T) {
	out := []byte(`{"type":"assistant","message":{"usage":{"input_tokens":0}}}` + "\n" + `{"type":"result","num_turns":0,"total_cost_usd":0}` + "\n")
	if res, _ := parseUsage(out); res.Spent {
		t.Fatal("spent")
	}
}
