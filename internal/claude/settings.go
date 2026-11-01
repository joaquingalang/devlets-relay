package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/joaquingalang/devlets-relay/internal/safefile"
)

const statusLineKey = "statusLine"

// ErrUserChanged means the statusLine is no longer ours: the user changed it
// after linking, so Unhook left it as it is. Callers treat it as restored.
var ErrUserChanged = errors.New("Claude Code's status line was changed after linking; left as it is")

// settingsPath is $CLAUDE_CONFIG_DIR/settings.json, else ~/.claude/settings.json.
func settingsPath() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "settings.json"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".claude", "settings.json"), nil
}

// readSettings returns the file's bytes; a missing or blank file is "{}".
func readSettings(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []byte("{}"), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Claude settings: %w", errors.Unwrap(err))
	}
	if strings.TrimSpace(string(raw)) == "" {
		return []byte("{}"), nil
	}
	if !gjson.ValidBytes(raw) || !gjson.ParseBytes(raw).IsObject() {
		return nil, errors.New("Claude settings.json is not a valid JSON object; leaving it alone")
	}
	return raw, nil
}

// writeSettings writes atomically through a symlink, keeping the file's mode.
func writeSettings(path string, raw []byte) error {
	return safefile.Write(path, raw, 0o644)
}

// hookCommand is the status-line command: the absolute binary path (quoted
// when it holds anything the shell would split or expand) and the subcommand.
// Forward slashes keep Git Bash, which Claude Code uses on Windows, happy.
func hookCommand(devletsPath string) string {
	return shellPath(devletsPath) + " claude-statusline"
}

// shellPath is the binary path as a shell word: forward slashes, quoted when
// it holds anything the shell would split or expand.
func shellPath(devletsPath string) string {
	p := filepath.ToSlash(devletsPath)
	if strings.ContainsAny(p, " \t\"'$`\\&;|<>()*?[]{}!#~") {
		p = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(p) + `"`
	}
	return p
}

// isOurCommand reports whether a status-line command is `<path to devlets>
// claude-statusline` as hookCommand writes it, whatever the path.
func isOurCommand(command string) bool { return isDevletsCommand(command, " claude-statusline") }

// isDevletsCommand reports whether command is `<path to devlets><sub>` as
// shellPath writes it, whatever the path.
func isDevletsCommand(command, sub string) bool {
	c := strings.TrimSpace(command)
	if !strings.HasSuffix(c, sub) {
		return false
	}
	prog := strings.TrimSpace(strings.TrimSuffix(c, sub))
	if len(prog) >= 2 && prog[0] == '"' && prog[len(prog)-1] == '"' {
		prog = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, "$", "\\`", "`").Replace(prog[1 : len(prog)-1])
	}
	base := prog[strings.LastIndexAny(prog, `/\`)+1:]
	base = strings.TrimSuffix(strings.ToLower(base), ".exe")
	return base == "devlets"
}

// Hook points Claude Code's statusLine at `devlets claude-statusline` and
// returns the previous statusLine value as raw JSON (nil when there was none).
// Only the statusLine value is edited; the rest of the file keeps its bytes,
// and other fields of a previous statusLine object (padding) are kept. A
// statusLine that is already ours (any path, e.g. after config.json was lost)
// is adopted: it is re-pointed at this binary and previous is nil, so the
// status line never chains to itself.
func Hook(devletsPath string) (previous json.RawMessage, err error) {
	abs, err := filepath.Abs(devletsPath)
	if err != nil {
		return nil, err
	}
	path, err := settingsPath()
	if err != nil {
		return nil, err
	}
	raw, err := readSettings(path)
	if err != nil {
		return nil, err
	}
	cmd := hookCommand(abs)
	cur := gjson.GetBytes(raw, statusLineKey)
	var out []byte
	if cur.Exists() && !(cur.IsObject() && isOurCommand(cur.Get("command").String())) {
		previous = json.RawMessage(cur.Raw)
	}
	if cur.IsObject() {
		if out, err = sjson.SetBytes(raw, statusLineKey+".type", "command"); err == nil {
			out, err = sjson.SetBytes(out, statusLineKey+".command", cmd)
		}
	} else {
		obj, _ := json.Marshal(map[string]string{"type": "command", "command": cmd})
		out, err = sjson.SetRawBytes(raw, statusLineKey, obj)
	}
	if err != nil {
		return nil, errors.New("could not edit Claude settings.json")
	}
	if err := writeSettings(path, out); err != nil {
		return nil, err
	}
	return previous, nil
}

// Unhook writes the saved statusLine value back exactly as it was, or removes
// the key when there was none (previous == nil). It only does so while the
// statusLine is still ours; one the user changed since is left alone and
// ErrUserChanged is returned.
func Unhook(previous json.RawMessage) error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	raw, err := readSettings(path)
	if err != nil {
		return err
	}
	if cur := gjson.GetBytes(raw, statusLineKey); !(cur.IsObject() && isOurCommand(cur.Get("command").String())) {
		if !cur.Exists() && previous == nil {
			return nil // already as it was
		}
		return ErrUserChanged
	}
	var out []byte
	if previous == nil {
		out, err = sjson.DeleteBytes(raw, statusLineKey)
	} else {
		out, err = sjson.SetRawBytes(raw, statusLineKey, previous)
	}
	if err != nil {
		return errors.New("could not edit Claude settings.json")
	}
	return writeSettings(path, out)
}

// ErrStopChanged means the Stop hook is no longer ours: the user changed it
// after linking, so UnhookStop left it as it is. Callers treat it as done.
var ErrStopChanged = errors.New("Claude Code's Stop hook was changed after linking; left as it is")

// StopCreated records which parts of settings.json HookStop had to create, so
// UnhookStop can remove exactly those.
type StopCreated struct{ Hooks, Stop bool }

const stopSub = " claude-stop"

// isStopCommand reports whether a hook command is devlets' own claude-stop:
// a user's hook that merely ends in " claude-stop" is not ours.
func isStopCommand(command string) bool { return isDevletsCommand(command, stopSub) }

// ourStopGroups returns, for each hooks.Stop group with a claude-stop command,
// the group index and the index of that command in the group.
func ourStopGroups(raw []byte) (groups [][2]int) {
	for gi, g := range gjson.GetBytes(raw, "hooks.Stop").Array() {
		for hi, h := range g.Get("hooks").Array() {
			if isStopCommand(h.Get("command").String()) {
				groups = append(groups, [2]int{gi, hi})
				break
			}
		}
	}
	return groups
}

// HookStop adds an async Stop hook running `devlets claude-stop` after any
// groups already in hooks.Stop. It creates hooks and Stop when absent and
// reports which. A group that is already ours (any path) is re-pointed and
// nothing is added; the result is then carried, so a re-link keeps the
// original flags. Only hooks.Stop changes.
func HookStop(devletsPath string, carried StopCreated) (StopCreated, error) {
	abs, err := filepath.Abs(devletsPath)
	if err != nil {
		return StopCreated{}, err
	}
	path, err := settingsPath()
	if err != nil {
		return StopCreated{}, err
	}
	raw, err := readSettings(path)
	if err != nil {
		return StopCreated{}, err
	}
	cmd := shellPath(abs) + stopSub
	hooks, stop := gjson.GetBytes(raw, "hooks"), gjson.GetBytes(raw, "hooks.Stop")
	if (hooks.Exists() && !hooks.IsObject()) || (stop.Exists() && !stop.IsArray()) {
		return StopCreated{}, errors.New("Claude settings.json has an unexpected hooks value; leaving it alone")
	}
	var out []byte
	created := StopCreated{}
	if ours := ourStopGroups(raw); len(ours) > 0 {
		out = raw
		for _, o := range ours {
			if out, err = sjson.SetBytes(out, fmt.Sprintf("hooks.Stop.%d.hooks.%d.command", o[0], o[1]), cmd); err != nil {
				break
			}
		}
		created = carried
	} else {
		type hookEntry struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Async   bool   `json:"async"`
		}
		group, _ := json.Marshal(struct {
			Hooks []hookEntry `json:"hooks"`
		}{[]hookEntry{{"command", cmd, true}}})
		switch {
		case !hooks.Exists():
			out, err = sjson.SetRawBytes(raw, "hooks", []byte(`{"Stop":[`+string(group)+`]}`))
			created = StopCreated{Hooks: true, Stop: true}
		case !stop.Exists():
			out, err = sjson.SetRawBytes(raw, "hooks.Stop", []byte(`[`+string(group)+`]`))
			created = StopCreated{Stop: true}
		default:
			out, err = sjson.SetRawBytes(raw, "hooks.Stop.-1", group)
		}
	}
	if err != nil {
		return StopCreated{}, errors.New("could not edit Claude settings.json")
	}
	if err := writeSettings(path, out); err != nil {
		return StopCreated{}, err
	}
	return created, nil
}

// UnhookStop removes every Stop group that runs `claude-stop`, then Stop and
// hooks when HookStop created them and they are now empty. With nothing of
// ours found it changes nothing and returns ErrStopChanged.
func UnhookStop(created StopCreated) error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	raw, err := readSettings(path)
	if err != nil {
		return err
	}
	if h := gjson.GetBytes(raw, "hooks"); h.Exists() && (!h.IsObject() || (h.Get("Stop").Exists() && !h.Get("Stop").IsArray())) {
		return errors.New("Claude settings.json has an unexpected hooks value; leaving it alone")
	}
	ours := ourStopGroups(raw)
	if len(ours) == 0 {
		return ErrStopChanged
	}
	out := raw
	for i := len(ours) - 1; i >= 0; i-- {
		if out, err = sjson.DeleteBytes(out, fmt.Sprintf("hooks.Stop.%d", ours[i][0])); err != nil {
			return errors.New("could not edit Claude settings.json")
		}
	}
	if created.Stop && len(gjson.GetBytes(out, "hooks.Stop").Array()) == 0 {
		if out, err = sjson.DeleteBytes(out, "hooks.Stop"); err != nil {
			return errors.New("could not edit Claude settings.json")
		}
		if created.Hooks && len(gjson.GetBytes(out, "hooks").Map()) == 0 {
			if out, err = sjson.DeleteBytes(out, "hooks"); err != nil {
				return errors.New("could not edit Claude settings.json")
			}
		}
	}
	return writeSettings(path, out)
}
