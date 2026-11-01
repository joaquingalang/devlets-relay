package schedule

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/joaquingalang/devlets-relay/internal/store"
)

//go:embed task.xml.tmpl
var taskTmpl string

// Seams for tests.
var (
	now     = time.Now
	userSID = func() (string, error) {
		u, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return "", err
		}
		return u.User.Sid.String(), nil
	}
)

func taskName() (string, error) {
	sid, err := userSID()
	if err != nil {
		return "", err
	}
	return "Devlets Relay " + sid, nil
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Install creates (or replaces) the per-user task that runs the windowless
// devletsw.exe next to exe with `tick` every 15 minutes.
func Install(exe string) error {
	abs, err := filepath.Abs(exe) // Task Scheduler needs an absolute Command
	if err != nil {
		return err
	}
	w := filepath.Join(filepath.Dir(abs), "devletsw.exe")
	if _, err := os.Stat(w); err != nil {
		return fmt.Errorf("devletsw.exe not found next to %s: %w", exe, err)
	}
	name, err := taskName()
	if err != nil {
		return err
	}
	dir, err := store.Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	t, err := template.New("task").Parse(taskTmpl)
	if err != nil {
		return err
	}
	var doc bytes.Buffer
	if err := t.Execute(&doc, map[string]string{
		"Start":   now().Format("2006-01-02T15:04:05"),
		"Command": escape(w),
	}); err != nil {
		return err
	}
	u := utf16.Encode([]rune(doc.String()))
	out := make([]byte, 2, 2+2*len(u))
	out[0], out[1] = 0xFF, 0xFE
	for _, c := range u {
		out = binary.LittleEndian.AppendUint16(out, c)
	}
	file := filepath.Join(dir, "task.xml")
	defer os.Remove(file) // also after a partial write
	if err := os.WriteFile(file, out, 0o600); err != nil {
		return err
	}
	if o, err := Run("schtasks", "/Create", "/XML", file, "/TN", name, "/F"); err != nil {
		return fmt.Errorf("schtasks /Create: %w: %s", err, strings.TrimSpace(string(o)))
	}
	return nil
}

// Remove deletes the task; a task that does not exist is fine.
func Remove() error {
	name, err := taskName()
	if err != nil {
		return err
	}
	o, err := Run("schtasks", "/Delete", "/TN", name, "/F")
	if err == nil {
		return nil
	}
	low := strings.ToLower(string(o))
	if strings.Contains(low, "cannot find") || strings.Contains(low, "does not exist") {
		return nil
	}
	// schtasks's messages are localised: ask whether the task is still there.
	if !Installed() {
		return nil
	}
	return fmt.Errorf("schtasks /Delete: %w: %s", err, strings.TrimSpace(string(o)))
}

// Installed reports whether the task exists (/Query exits 0). Any failure,
// including exit code 1 for a missing task, counts as not installed.
func Installed() bool {
	name, err := taskName()
	if err != nil {
		return false
	}
	_, err = Run("schtasks", "/Query", "/TN", name)
	return err == nil
}
