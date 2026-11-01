//go:build linux

package schedule

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	unitName   = "devlets-relay"
	cronMarker = "# devlets"
)

func unitDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

func execStart(exe string) string {
	q := strings.ReplaceAll(strings.ReplaceAll(exe, "%", "%%"), "$", "$$") // systemd expands both
	if strings.ContainsAny(q, " \t\"\\") {
		q = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(q) + `"`
	}
	return q + " tick"
}

func serviceUnit(exe string) string {
	return "[Unit]\nDescription=Devlets Relay background check\n\n" +
		"[Service]\nType=oneshot\nExecStart=" + execStart(exe) + "\nTimeoutStartSec=120\n"
}

const timerUnit = `[Unit]
Description=Run the Devlets Relay background check every 15 minutes

[Timer]
OnBootSec=5min
OnUnitActiveSec=15min
Unit=devlets-relay.service

[Install]
WantedBy=timers.target
`

func cronLine(exe string) string {
	q := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "'"
	return "*/15 * * * * " + q + " tick " + cronMarker
}

func isMarked(line string) bool {
	return strings.HasSuffix(strings.TrimSpace(line), cronMarker)
}

// readCrontab returns the current crontab; no crontab at all is empty.
func readCrontab() (string, error) {
	o, err := Run("crontab", "-l")
	if err != nil {
		if strings.Contains(strings.ToLower(string(o)), "no crontab") {
			return "", nil
		}
		return "", fmt.Errorf("crontab -l: %w: %s", err, strings.TrimSpace(string(o)))
	}
	return string(o), nil
}

// withoutMarked drops our lines and leaves every other byte alone.
func withoutMarked(tab string) (string, bool) {
	var b strings.Builder
	removed := false
	for _, l := range strings.SplitAfter(tab, "\n") {
		if l != "" && isMarked(l) {
			removed = true
			continue
		}
		b.WriteString(l)
	}
	return b.String(), removed
}

func writeCrontab(tab string) error {
	if strings.TrimSpace(tab) == "" {
		_, _ = Run("crontab", "-r")
		return nil
	}
	if o, err := RunInput([]byte(tab), "crontab", "-"); err != nil {
		return fmt.Errorf("crontab -: %w: %s", err, strings.TrimSpace(string(o)))
	}
	return nil
}

// Install prefers a systemd user timer and falls back to cron.
func Install(exe string) error {
	if _, err := Run("systemctl", "--user", "show-environment"); err == nil {
		return installSystemd(exe)
	}
	_, e1 := Run("pgrep", "-x", "cron")
	_, e2 := Run("pgrep", "-x", "crond")
	if e1 != nil && e2 != nil {
		return ErrUnavailable
	}
	tab, err := readCrontab()
	if err != nil {
		return err
	}
	tab, _ = withoutMarked(tab)
	if tab != "" && !strings.HasSuffix(tab, "\n") {
		tab += "\n"
	}
	return writeCrontab(tab + cronLine(exe) + "\n")
}

func installSystemd(exe string) error {
	dir, err := unitDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, unitName+".service"), []byte(serviceUnit(exe)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, unitName+".timer"), []byte(timerUnit), 0o644); err != nil {
		return err
	}
	if o, err := Run("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w: %s", err, strings.TrimSpace(string(o)))
	}
	if o, err := Run("systemctl", "--user", "enable", "--now", unitName+".timer"); err != nil {
		return fmt.Errorf("systemctl enable: %w: %s", err, strings.TrimSpace(string(o)))
	}
	return nil
}

// Remove undoes whichever of the systemd timer and the cron line exists.
func Remove() error {
	dir, err := unitDir()
	if err != nil {
		return err
	}
	timer := filepath.Join(dir, unitName+".timer")
	service := filepath.Join(dir, unitName+".service")
	_, errT := os.Stat(timer)
	_, errS := os.Stat(service)
	if errT == nil || errS == nil {
		_, _ = Run("systemctl", "--user", "disable", "--now", unitName+".timer")
		for _, f := range []string{timer, service} {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		_, _ = Run("systemctl", "--user", "daemon-reload")
	}
	// Cron: only touch the crontab when it holds our line.
	o, err := Run("crontab", "-l")
	if err != nil {
		return nil // no crontab (or no crontab command): nothing of ours
	}
	rest, removed := withoutMarked(string(o))
	if !removed {
		return nil
	}
	return writeCrontab(rest)
}

// Installed reports whether the timer unit or the cron line exists.
func Installed() bool {
	if dir, err := unitDir(); err == nil {
		if _, err := os.Stat(filepath.Join(dir, unitName+".timer")); err == nil {
			return true
		}
	}
	o, err := Run("crontab", "-l")
	if err != nil {
		return false
	}
	_, found := withoutMarked(string(o))
	return found
}
