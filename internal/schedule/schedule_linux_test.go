//go:build linux

package schedule

import (
	"errors"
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

type env struct {
	calls   []call
	systemd bool
	cron    bool   // pgrep -x cron succeeds
	crond   bool   // pgrep -x crond succeeds
	tab     string // current crontab
	hasTab  bool
}

func setup(t *testing.T, e *env) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	oldRun, oldIn := Run, RunInput
	t.Cleanup(func() { Run, RunInput = oldRun, oldIn })
	Run = func(name string, args ...string) ([]byte, error) {
		e.calls = append(e.calls, call{name, args})
		switch {
		case name == "systemctl" && args[1] == "show-environment":
			if e.systemd {
				return []byte("PATH=/usr/bin\n"), nil
			}
			return []byte("Failed to connect to bus"), errors.New("exit status 1")
		case name == "systemctl":
			if !e.systemd {
				return nil, errors.New("exit status 1")
			}
			return nil, nil
		case name == "pgrep" && args[1] == "cron":
			if e.cron {
				return []byte("123\n"), nil
			}
			return nil, errors.New("exit status 1")
		case name == "pgrep" && args[1] == "crond":
			if e.crond {
				return []byte("124\n"), nil
			}
			return nil, errors.New("exit status 1")
		case name == "crontab" && args[0] == "-l":
			if !e.hasTab {
				return []byte("no crontab for tester\n"), errors.New("exit status 1")
			}
			return []byte(e.tab), nil
		case name == "crontab" && args[0] == "-r":
			e.tab, e.hasTab = "", false
			return nil, nil
		}
		t.Errorf("unexpected call %s %v", name, args)
		return nil, errors.New("unexpected")
	}
	RunInput = func(input []byte, name string, args ...string) ([]byte, error) {
		e.calls = append(e.calls, call{name, args})
		if name != "crontab" || len(args) != 1 || args[0] != "-" {
			t.Errorf("unexpected input call %s %v", name, args)
			return nil, errors.New("unexpected")
		}
		e.tab, e.hasTab = string(input), true
		return nil, nil
	}
}

func TestLinuxSystemd(t *testing.T) {
	e := &env{systemd: true}
	setup(t, e)
	home, _ := os.UserHomeDir()
	exe := "/opt/my tools/devlets"

	if err := Install(exe); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".config", "systemd", "user")
	svc, err := os.ReadFile(filepath.Join(dir, "devlets-relay.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Type=oneshot", `ExecStart="/opt/my tools/devlets" tick`, "TimeoutStartSec=120"} {
		if !strings.Contains(string(svc), want) {
			t.Errorf("service missing %q:\n%s", want, svc)
		}
	}
	tm, err := os.ReadFile(filepath.Join(dir, "devlets-relay.timer"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OnBootSec=5min", "OnUnitActiveSec=15min", "Unit=devlets-relay.service", "[Install]", "WantedBy=timers.target"} {
		if !strings.Contains(string(tm), want) {
			t.Errorf("timer missing %q:\n%s", want, tm)
		}
	}
	for _, f := range []string{"devlets-relay.service", "devlets-relay.timer"} {
		if fi, _ := os.Stat(filepath.Join(dir, f)); fi.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %v", f, fi.Mode().Perm())
		}
	}
	want := []call{
		{"systemctl", []string{"--user", "show-environment"}},
		{"systemctl", []string{"--user", "daemon-reload"}},
		{"systemctl", []string{"--user", "enable", "--now", "devlets-relay.timer"}},
	}
	if !reflect.DeepEqual(e.calls, want) {
		t.Fatalf("install calls = %v, want %v", e.calls, want)
	}
	if !Installed() {
		t.Error("Installed() = false")
	}

	e.calls = nil
	e.hasTab = false
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if len(e.calls) < 3 ||
		!reflect.DeepEqual(e.calls[0], call{"systemctl", []string{"--user", "disable", "--now", "devlets-relay.timer"}}) ||
		!reflect.DeepEqual(e.calls[1], call{"systemctl", []string{"--user", "daemon-reload"}}) {
		t.Fatalf("remove calls = %v", e.calls)
	}
	for _, f := range []string{"devlets-relay.service", "devlets-relay.timer"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s still there: %v", f, err)
		}
	}
	if Installed() {
		t.Error("Installed() = true after Remove")
	}
	if err := Remove(); err != nil {
		t.Errorf("second Remove: %v", err)
	}
}

func TestLinuxCronFallback(t *testing.T) {
	for _, daemon := range []string{"cron", "crond"} {
		t.Run(daemon, func(t *testing.T) {
			e := &env{cron: daemon == "cron", crond: daemon == "crond", hasTab: true, tab: "0 1 * * * backup\n"}
			setup(t, e)
			exe := "/home/o'brien/bin/devlets"
			if err := Install(exe); err != nil {
				t.Fatal(err)
			}
			wantTab := "0 1 * * * backup\n*/15 * * * * '/home/o'\\''brien/bin/devlets' tick # devlets\n"
			if e.tab != wantTab {
				t.Fatalf("crontab = %q, want %q", e.tab, wantTab)
			}
			if !Installed() {
				t.Error("Installed() = false")
			}
			// Installing again replaces our line, not duplicates it.
			if err := Install(exe); err != nil {
				t.Fatal(err)
			}
			if e.tab != wantTab {
				t.Fatalf("crontab after reinstall = %q", e.tab)
			}
			if err := Remove(); err != nil {
				t.Fatal(err)
			}
			if e.tab != "0 1 * * * backup\n" {
				t.Fatalf("crontab after Remove = %q", e.tab)
			}
			if Installed() {
				t.Error("Installed() = true after Remove")
			}
		})
	}
}

func TestLinuxCronKeepsUnterminatedAndOdd(t *testing.T) {
	orig := "MAILTO=me\n\n0 1 * * * backup  # not ours\n  \n5 5 * * * last"
	e := &env{cron: true, hasTab: true, tab: orig}
	setup(t, e)
	if err := Install("/x/devlets"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.tab, orig+"\n*/15") {
		t.Fatalf("crontab = %q", e.tab)
	}
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if e.tab != orig+"\n" {
		t.Fatalf("crontab after Remove = %q", e.tab)
	}
}

func TestLinuxCronNoExistingCrontab(t *testing.T) {
	e := &env{cron: true}
	setup(t, e)
	if err := Install("/x/devlets"); err != nil {
		t.Fatal(err)
	}
	if e.tab != "*/15 * * * * '/x/devlets' tick # devlets\n" {
		t.Fatalf("crontab = %q", e.tab)
	}
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if e.hasTab {
		t.Errorf("crontab left behind: %q", e.tab)
	}
}

func TestLinuxNoScheduler(t *testing.T) {
	e := &env{}
	setup(t, e)
	if err := Install("/x/devlets"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if Installed() {
		t.Error("Installed() = true")
	}
	if err := Remove(); err != nil {
		t.Errorf("Remove: %v", err)
	}
}
