//go:build darwin

package schedule

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type call struct {
	name string
	args []string
}

func fake(t *testing.T, onCall func(c call, n int) ([]byte, error)) *[]call {
	t.Helper()
	var calls []call
	old := Run
	t.Cleanup(func() { Run = old })
	Run = func(name string, args ...string) ([]byte, error) {
		c := call{name, args}
		calls = append(calls, c)
		if onCall != nil {
			return onCall(c, len(calls))
		}
		return nil, nil
	}
	return &calls
}

func TestDarwinInstallRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	calls := fake(t, nil)
	exe := "/Applications/My Tools/devlets & co/devlets"

	if err := Install(exe); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, "Library", "LaunchAgents", "dev.joaquingalang.devlets.relay.plist")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{
		"<key>Label</key>\n\t<string>dev.joaquingalang.devlets.relay</string>",
		"<string>/Applications/My Tools/devlets &amp; co/devlets</string>",
		"<string>tick</string>",
		"<key>StartInterval</key>\n\t<integer>900</integer>",
		"<key>ProcessType</key>\n\t<string>Background</string>",
		"<key>RunAtLoad</key>\n\t<false/>",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("plist missing %q:\n%s", want, doc)
		}
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
		t.Errorf("plist mode = %v", fi.Mode().Perm())
	}
	uid := fmt.Sprintf("gui/%d", os.Getuid())
	want := []call{{"launchctl", []string{"bootstrap", uid, p}}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("install calls = %v, want %v", *calls, want)
	}
	if !Installed() {
		t.Error("Installed() = false after Install")
	}

	*calls = nil
	plistGoneAtBootout := false
	prev := Run
	Run = func(name string, args ...string) ([]byte, error) {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			plistGoneAtBootout = true
		}
		return prev(name, args...)
	}
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	Run = prev
	if !plistGoneAtBootout {
		t.Error("the plist must be deleted before bootout")
	}
	want = []call{{"launchctl", []string{"bootout", uid + "/dev.joaquingalang.devlets.relay"}}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("remove calls = %v, want %v", *calls, want)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("plist still there: %v", err)
	}
	if Installed() {
		t.Error("Installed() = true after Remove")
	}
	if err := Remove(); err != nil {
		t.Errorf("second Remove: %v", err)
	}
}

func TestDarwinAlreadyLoadedRetries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	calls := fake(t, func(c call, n int) ([]byte, error) {
		if n == 1 {
			return []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit status 5")
		}
		return nil, nil
	})
	if err := Install("/x/devlets"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 3 || (*calls)[0].args[0] != "bootstrap" || (*calls)[1].args[0] != "bootout" || (*calls)[2].args[0] != "bootstrap" {
		t.Fatalf("calls = %v", *calls)
	}
}

func TestDarwinBootstrapFailsTwice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fake(t, func(c call, n int) ([]byte, error) {
		if c.args[0] == "bootstrap" {
			return []byte("nope"), errors.New("exit status 5")
		}
		return nil, nil
	})
	if err := Install("/x/devlets"); err == nil {
		t.Fatal("expected error")
	}
}
