//go:build darwin

package schedule

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const label = "dev.joaquingalang.devlets.relay"

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func plist(exe string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + escape(exe) + `</string>
		<string>tick</string>
	</array>
	<key>StartInterval</key>
	<integer>900</integer>
	<key>ProcessType</key>
	<string>Background</string>
	<key>RunAtLoad</key>
	<false/>
</dict>
</plist>
`
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// Install writes the LaunchAgent and loads it, replacing a loaded copy.
func Install(exe string) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(plist(exe)), 0o644); err != nil {
		return err
	}
	if _, err := Run("launchctl", "bootstrap", domain(), p); err == nil {
		return nil
	}
	// Probably already loaded: unload it and try once more.
	_, _ = Run("launchctl", "bootout", domain()+"/"+label)
	if o, err := Run("launchctl", "bootstrap", domain(), p); err != nil {
		return fmt.Errorf("launchctl bootstrap: %w: %s", err, strings.TrimSpace(string(o)))
	}
	return nil
}

// Remove unloads and deletes the LaunchAgent; a missing one is fine.
func Remove() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	// The file goes first: a tick that removes its own job is killed by the
	// bootout, and the plist must already be gone by then.
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	// "Not found" (or any bootout failure) is fine: the file removal is what matters.
	_, _ = Run("launchctl", "bootout", domain()+"/"+label)
	return nil
}

// Installed reports whether the LaunchAgent file exists.
func Installed() bool {
	p, err := plistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}
