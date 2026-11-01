package schedule

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

type call struct {
	name string
	args []string
}

// fake replaces Run with a recorder. onCall may inspect files mid-call.
func fake(t *testing.T, onCall func(c call) ([]byte, error)) *[]call {
	t.Helper()
	var calls []call
	old, oldSID, oldNow := Run, userSID, now
	t.Cleanup(func() { Run, userSID, now = old, oldSID, oldNow })
	Run = func(name string, args ...string) ([]byte, error) {
		c := call{name, args}
		calls = append(calls, c)
		if onCall != nil {
			return onCall(c)
		}
		return nil, nil
	}
	userSID = func() (string, error) { return "S-1-5-21-1", nil }
	now = func() time.Time { return time.Date(2026, 11, 2, 9, 30, 15, 0, time.Local) }
	return &calls
}

func decodeUTF16(t *testing.T, b []byte) string {
	t.Helper()
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("missing UTF-16 LE BOM")
	}
	b = b[2:]
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func setup(t *testing.T) (cfg, exe string) {
	t.Helper()
	cfg = t.TempDir()
	t.Setenv("DEVLETS_CONFIG_DIR", cfg)
	bin := t.TempDir()
	exe = filepath.Join(bin, "dev&lets", "devlets.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(exe), "devletsw.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return cfg, exe
}

func TestInstallWritesXMLAndCreates(t *testing.T) {
	cfg, exe := setup(t)
	var xml, file string
	calls := fake(t, func(c call) ([]byte, error) {
		for i, a := range c.args {
			if a == "/XML" {
				file = c.args[i+1]
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				xml = decodeUTF16(t, b)
			}
		}
		return nil, nil
	})
	if err := Install(exe); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].name != "schtasks" {
		t.Fatalf("calls = %v", *calls)
	}
	want := []string{"/Create", "/XML", filepath.Join(cfg, "task.xml"), "/TN", "Devlets Relay S-1-5-21-1", "/F"}
	if strings.Join((*calls)[0].args, "|") != strings.Join(want, "|") {
		t.Fatalf("args = %v, want %v", (*calls)[0].args, want)
	}
	for _, s := range []string{
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<TimeTrigger>",
		"<StartBoundary>2026-11-02T09:30:15</StartBoundary>",
		"<Interval>PT15M</Interval>",
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
		"<StartWhenAvailable>true</StartWhenAvailable>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<ExecutionTimeLimit>PT2M</ExecutionTimeLimit>",
		"<Hidden>true</Hidden>",
		"<Exec>",
		"<Command>" + strings.ReplaceAll(filepath.Join(filepath.Dir(exe), "devletsw.exe"), "&", "&amp;") + "</Command>",
		"<Arguments>tick</Arguments>",
	} {
		if !strings.Contains(xml, s) {
			t.Errorf("xml missing %q\n%s", s, xml)
		}
	}
	if strings.Contains(xml, "<Duration>") {
		t.Error("repetition must have no duration")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("task.xml should be deleted, stat err = %v", err)
	}
}

func TestRemoveDeletesByName(t *testing.T) {
	calls := fake(t, nil)
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if got.name != "schtasks" || strings.Join(got.args, "|") != "/Delete|/TN|Devlets Relay S-1-5-21-1|/F" {
		t.Fatalf("call = %v", got)
	}
}

func TestRemoveMissingIsOK(t *testing.T) {
	fake(t, func(call) ([]byte, error) {
		return []byte("ERROR: The system cannot find the file specified."), errors.New("exit status 1")
	})
	if err := Remove(); err != nil {
		t.Fatalf("missing task should be OK, got %v", err)
	}
}

// A failed delete of a task that is still there is a real failure.
func TestRemoveRealFailure(t *testing.T) {
	fake(t, func(c call) ([]byte, error) {
		if c.args[0] == "/Query" {
			return nil, nil // still registered
		}
		return []byte("ERROR: Access is denied."), errors.New("exit status 1")
	})
	if err := Remove(); err == nil {
		t.Fatal("want error")
	}
}

// schtasks speaks the system language: a missing task on Spanish Windows must
// still count as removed, found out with /Query rather than the message text.
func TestRemoveMissingOnLocalisedWindows(t *testing.T) {
	fake(t, func(c call) ([]byte, error) {
		if c.args[0] == "/Query" {
			return []byte("ERROR: El sistema no puede encontrar el archivo especificado."), errors.New("exit status 1")
		}
		return []byte("ERROR: El sistema no puede encontrar el archivo especificado."), errors.New("exit status 1")
	})
	if err := Remove(); err != nil {
		t.Fatalf("missing task should be OK, got %v", err)
	}
}

func TestInstalled(t *testing.T) {
	calls := fake(t, nil)
	if !Installed() {
		t.Fatal("exit 0 means installed")
	}
	if strings.Join((*calls)[0].args, "|") != "/Query|/TN|Devlets Relay S-1-5-21-1" {
		t.Fatalf("args = %v", (*calls)[0].args)
	}
	fake(t, func(call) ([]byte, error) { return []byte("ERROR"), errors.New("exit status 1") })
	if Installed() {
		t.Fatal("non-zero means not installed")
	}
}

func TestInstallNeedsWindowlessBinary(t *testing.T) {
	_, exe := setup(t)
	if err := os.Remove(filepath.Join(filepath.Dir(exe), "devletsw.exe")); err != nil {
		t.Fatal(err)
	}
	calls := fake(t, nil)
	err := Install(exe)
	if err == nil || !strings.Contains(err.Error(), "devletsw.exe") {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("must not call schtasks: %v", *calls)
	}
}
