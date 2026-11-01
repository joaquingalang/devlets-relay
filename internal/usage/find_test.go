package usage

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func noPath(t *testing.T) {
	t.Helper()
	old := lookPath
	lookPath = func(string) (string, error) { return "", errors.New("not found") }
	t.Cleanup(func() { lookPath = old })
}

func TestFindFallsBackToLocalBin(t *testing.T) {
	noPath(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, name)
	if err := os.WriteFile(want, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := Find("claude")
	if !ok || got != want || !filepath.IsAbs(got) {
		t.Fatalf("%q %v", got, ok)
	}
	if !Usable(got) || Usable(dir) || Usable(filepath.Join(dir, "nope")) {
		t.Fatal("Usable")
	}
}

func TestFindMissing(t *testing.T) {
	noPath(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	if p, ok := Find("devlets-no-such-tool"); ok {
		t.Fatalf("found %q", p)
	}
}

func TestCaptureEnvKeepsOnlyListed(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR=/c", "https_proxy=p", "NO_PROXY=n", "ANTHROPIC_API_KEY=secret", "HOME=/h", "GITHUB_TOKEN=t", "ALL_PROXY=a", "HTTP_PROXY=h"}
	nodePath := filepath.Join("opt", "node", "bin", "node")
	got := CaptureEnv(env, nodePath)
	want := []string{"CLAUDE_CONFIG_DIR=/c", "https_proxy=p", "NO_PROXY=n", "ALL_PROXY=a", "HTTP_PROXY=h", "DEVLETS_NODE_DIR=" + filepath.Join("opt", "node", "bin")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if g := CaptureEnv(env, ""); len(g) != 5 {
		t.Fatalf("%v", g)
	}
}
