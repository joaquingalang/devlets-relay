// Package store keeps the CLI's two local files: config.json (box id, write
// token, key, hooked settings) and state.json (last reading and push). Both are
// written atomically and readable by the user only. Contents are never put in
// error messages.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
)

// ErrNotLinked means there is no config.json: `devlets link` has not run.
var ErrNotLinked = errors.New("not linked: run `devlets link`")

// Hook records whether the relay hooked a tool's settings and what was there
// before. Previous is nil when the setting was absent (an empty string is a
// real previous value). Claude stores raw JSON, Codex the saved line or span.
type Hook struct {
	Hooked   bool    `json:"hooked"`
	Previous *string `json:"previous,omitempty"`
}

// Config is config.json. WriteToken and Key are secrets (Key is base64url).
type Config struct {
	APIBase    string `json:"apiBase"`
	BoxID      string `json:"boxId"`
	WriteToken string `json:"writeToken"`
	Key        string `json:"key"`
	Computer   string `json:"computer"`
	Claude     Hook   `json:"claude"`
	Codex      Hook   `json:"codex"`
	// ClaudePath and CodexPath are absolute paths resolved at link/setup.
	ClaudePath string `json:"claudePath,omitempty"`
	CodexPath  string `json:"codexPath,omitempty"`
	// ProbeEnv is KEY=VALUE pairs saved from the user's shell for the probe.
	ProbeEnv []string `json:"probeEnv,omitempty"`
	// ClaudeProbeOff is set when the cost guard tripped.
	ClaudeProbeOff bool       `json:"claudeProbeOff,omitempty"`
	Background     Background `json:"background"`
}

// Background records which background checks are on and what setup created.
type Background struct {
	Timer    bool `json:"timer"`
	StopHook bool `json:"stopHook"`
	Declined bool `json:"declined,omitempty"`
	// Offered is set once the user has answered the question (yes or no), so
	// it is asked only once even when a yes turned nothing on.
	Offered      bool `json:"offered,omitempty"`
	CreatedHooks bool `json:"createdHooks,omitempty"`
	CreatedStop  bool `json:"createdStop,omitempty"`
}

// Check is one tool's background-check bookkeeping.
type Check struct {
	// SeenAt is the last successful read from any source.
	SeenAt time.Time `json:"seenAt"`
	// Same counts timer probes in a row that saw no change.
	Same int `json:"same,omitempty"`
	// Probes counts probes run since link.
	Probes int `json:"probes,omitempty"`
}

// Pushed is what the last successful push sent, and when. The zero value means
// nothing was pushed yet.
type Pushed struct {
	At      time.Time        `json:"at"`
	Reading contract.Reading `json:"reading"`
}

// State is state.json. All times are stored in UTC.
type State struct {
	Reading     contract.Reading `json:"reading"`
	LastPush    Pushed           `json:"lastPush"`
	NextAllowed time.Time        `json:"nextAllowed"`
	// CodexAttemptAt is when a Codex rate-limit read was last started, so a
	// failing read is not retried on every turn.
	CodexAttemptAt time.Time `json:"codexAttemptAt"`
	// PushFailures counts failed pushes in a row, for the retry backoff.
	PushFailures int `json:"pushFailures,omitempty"`
	// UpdateCheckedAt is when status last asked GitHub for a newer version.
	UpdateCheckedAt time.Time `json:"updateCheckedAt"`
	// ClaudeAttemptAt is when a Claude read was last started.
	ClaudeAttemptAt time.Time `json:"claudeAttemptAt"`
	ClaudeCheck     Check     `json:"claudeCheck"`
	CodexCheck      Check     `json:"codexCheck"`
	LastTickAt      time.Time `json:"lastTickAt"`
	LatestVersion   string    `json:"latestVersion,omitempty"`
	LatestCheckedAt time.Time `json:"latestCheckedAt"`
}

// Check returns the bookkeeping for "claude" or "codex", else nil.
func (s *State) Check(tool string) *Check {
	switch tool {
	case "claude":
		return &s.ClaudeCheck
	case "codex":
		return &s.CodexCheck
	}
	return nil
}

// utc normalises every stored time to UTC.
func (s *State) utc() {
	s.LastPush.At = s.LastPush.At.UTC()
	s.NextAllowed = s.NextAllowed.UTC()
	s.CodexAttemptAt = s.CodexAttemptAt.UTC()
	s.UpdateCheckedAt = s.UpdateCheckedAt.UTC()
	s.ClaudeAttemptAt = s.ClaudeAttemptAt.UTC()
	s.ClaudeCheck.SeenAt = s.ClaudeCheck.SeenAt.UTC()
	s.CodexCheck.SeenAt = s.CodexCheck.SeenAt.UTC()
	s.LastTickAt = s.LastTickAt.UTC()
	s.LatestCheckedAt = s.LatestCheckedAt.UTC()
}

const (
	configFile = "config.json"
	stateFile  = "state.json"
)

// Dir returns the config directory. DEVLETS_CONFIG_DIR overrides everything
// (for tests). Otherwise: %APPDATA%\Devlets on Windows,
// ~/Library/Application Support/Devlets on macOS, $XDG_CONFIG_HOME/devlets
// (else ~/.config/devlets) elsewhere.
func Dir() (string, error) {
	if d := os.Getenv("DEVLETS_CONFIG_DIR"); d != "" {
		return d, nil
	}
	switch runtime.GOOS {
	case "windows":
		if a := os.Getenv("APPDATA"); a != "" {
			return filepath.Join(a, "Devlets"), nil
		}
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(h, "AppData", "Roaming", "Devlets"), nil
	case "darwin":
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(h, "Library", "Application Support", "Devlets"), nil
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "devlets"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config", "devlets"), nil
}

func read(name string, v any) (bool, error) {
	dir, err := Dir()
	if err != nil {
		return false, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, errors.Unwrap(err))
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, fmt.Errorf("%s is not valid JSON", name) // never echo contents
	}
	return true, nil
}

// write saves v atomically (temp file in the same dir, then rename), mode 0600.
func write(name string, v any) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s", name)
	}
	tmp, err := os.CreateTemp(dir, name+".*.tmp") // created 0600
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write %s failed", name)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpName, 0o600); err != nil {
			os.Remove(tmpName)
			return err
		}
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// LoadConfig reads config.json, or returns ErrNotLinked when it is absent.
func LoadConfig() (*Config, error) {
	var c Config
	ok, err := read(configFile, &c)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotLinked
	}
	return &c, nil
}

// SaveConfig writes config.json.
func SaveConfig(c *Config) error { return write(configFile, c) }

// LoadState reads state.json; a missing file yields an empty State.
func LoadState() (*State, error) {
	var s State
	if _, err := read(stateFile, &s); err != nil {
		return nil, err
	}
	s.utc()
	return &s, nil
}

// SaveState writes state.json with times in UTC.
func SaveState(s *State) error {
	c := *s
	c.utc()
	return write(stateFile, &c)
}

// Remove deletes config.json and state.json, then the push files (push.log,
// push.started, push.lock) and the directory as best it can. Missing files are
// not an error, and neither is a push file another process holds open (a
// running push keeps push.log open, which Windows refuses to delete): only
// config.json and state.json decide whether the link is gone.
func Remove() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	for _, name := range []string{configFile, stateFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", name, errors.Unwrap(err))
		}
	}
	for _, name := range []string{"push.log", "push.started", "push.lock"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	_ = os.RemoveAll(dir)
	return nil
}
