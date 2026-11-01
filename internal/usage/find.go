package usage

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// MissingClaude and MissingCodex are shown when a program cannot be found.
const (
	MissingClaude = "Claude Code isn't installed on this computer, so usage from the Claude desktop app can't be read here. Install Claude Code and sign in once: https://code.claude.com/docs/en/setup"
	MissingCodex  = "Codex isn't installed on this computer, so usage from the ChatGPT app can't be read here. Install Codex and sign in once: https://developers.openai.com/codex/cli"
)

// lookPath is the test seam for exec.LookPath.
var lookPath = exec.LookPath

// Find locates a program: PATH first, then the places installers use that a
// scheduled run's PATH often lacks. The result is absolute.
func Find(name string) (string, bool) {
	if p, err := lookPath(name); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs, true
		}
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
		if runtime.GOOS != "windows" {
			dirs = append(dirs, filepath.Join(home, ".npm-global", "bin"))
		}
	}
	if runtime.GOOS == "windows" {
		if a := os.Getenv("APPDATA"); a != "" {
			dirs = append(dirs, filepath.Join(a, "npm"))
		}
	} else {
		dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{".exe", ".cmd", ".bat"}
	}
	for _, d := range dirs {
		for _, e := range exts {
			p := filepath.Join(d, name+e)
			if Usable(p) {
				if abs, err := filepath.Abs(p); err == nil {
					return abs, true
				}
			}
		}
	}
	return "", false
}

// Usable reports whether path is an existing file.
func Usable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

var captured = []string{"CLAUDE_CONFIG_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY"}

// CaptureEnv keeps the variables a scheduled run lacks, as KEY=VALUE, plus
// DEVLETS_NODE_DIR when nodePath is known. Everything else is dropped.
func CaptureEnv(environ []string, nodePath string) []string {
	var out []string
	for _, e := range environ {
		k, _, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		for _, c := range captured {
			if k == c || k == strings.ToLower(c) {
				out = append(out, e)
				break
			}
		}
	}
	if nodePath != "" {
		out = append(out, nodeDirKey+"="+filepath.Dir(nodePath))
	}
	return out
}
