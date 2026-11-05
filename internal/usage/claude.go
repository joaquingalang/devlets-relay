// Package usage reads Claude's rate limits with a free headless `claude /usage`
// and finds the claude and codex programs a scheduled run cannot see on PATH.
package usage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/proc"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

// ClaudeResult is one probe's outcome. HasReading false means "no Claude
// reading", never an empty one. Spent means the cost guard tripped.
type ClaudeResult struct {
	Tool       contract.Tool
	HasReading bool
	Spent      bool
}

// sessionVars are the variables of a running Claude session; a probe started
// from inside one must not inherit them.
var sessionVars = []string{
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_SSE_PORT", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_SESSION_ATTENDED",
}

const nodeDirKey = "DEVLETS_NODE_DIR"

func sameKey(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func pathKey() string {
	if runtime.GOOS == "windows" {
		return "Path"
	}
	return "PATH"
}

// ProbeEnv builds the probe's environment from base: session variables are
// dropped, each saved entry whose key base lacks is added, and binDirs (then
// the saved node directory) go first on PATH. A DEVLETS_NODE_DIR entry only
// feeds PATH and is not passed on.
func ProbeEnv(base []string, saved []string, binDirs ...string) []string {
	var out []string
	have := func(key string) bool {
		for _, e := range out {
			if k, _, _ := strings.Cut(e, "="); sameKey(k, key) {
				return true
			}
		}
		return false
	}
	pathIdx := -1
	for _, e := range base {
		k, _, _ := strings.Cut(e, "=")
		drop := false
		for _, s := range sessionVars {
			if sameKey(k, s) {
				drop = true
			}
		}
		if drop {
			continue
		}
		if sameKey(k, pathKey()) {
			pathIdx = len(out)
		}
		out = append(out, e)
	}
	nodeDir := ""
	for _, e := range saved {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if k == nodeDirKey {
			nodeDir = v
			continue
		}
		if !have(k) {
			out = append(out, e)
		}
	}
	var front []string
	for _, d := range append(append([]string(nil), binDirs...), nodeDir) {
		if d != "" {
			front = append(front, d)
		}
	}
	if len(front) > 0 {
		if pathIdx >= 0 {
			_, old, _ := strings.Cut(out[pathIdx], "=")
			if old != "" {
				front = append(front, old)
			}
			k, _, _ := strings.Cut(out[pathIdx], "=")
			out[pathIdx] = k + "=" + strings.Join(front, string(os.PathListSeparator))
		} else {
			out = append(out, pathKey()+"="+strings.Join(front, string(os.PathListSeparator)))
		}
	}
	return out
}

// MinClaudeVersion is the first Claude Code version that prints usage_report.
const MinClaudeVersion = "2.1.316"

// ClaudeVersion runs `claudePath --version` and returns the leading semver of
// its output ("2.1.316 (Claude Code)" gives "2.1.316"). ok is false when it
// cannot run or does not start with a three-part version.
func ClaudeVersion(ctx context.Context, claudePath string) (version string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, claudePath, "--version")
	proc.Prepare(cmd)
	cmd.Cancel = func() error { return cmd.Process.Kill() }
	cmd.WaitDelay = 500 * time.Millisecond
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return "", false
	}
	stop := proc.Contain(cmd)
	defer stop()
	if err := cmd.Wait(); err != nil {
		return "", false
	}
	f := strings.Fields(out.String())
	if len(f) == 0 {
		return "", false
	}
	if _, ok := parseSemver(f[0]); !ok {
		return "", false
	}
	return f[0], true
}

// VersionSupported reports whether v (a three-part semver) is at least
// MinClaudeVersion.
func VersionSupported(v string) bool {
	got, ok := parseSemver(v)
	min, _ := parseSemver(MinClaudeVersion)
	if !ok {
		return false
	}
	for i := range got {
		if got[i] != min[i] {
			return got[i] > min[i]
		}
	}
	return true
}

func parseSemver(v string) ([3]int, bool) {
	var n [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return n, false
		}
		n[i] = x
	}
	return n, true
}

// ClaudeVersionOK reports whether `claudePath --version` starts with a
// semver of at least MinClaudeVersion.
func ClaudeVersionOK(ctx context.Context, claudePath string) bool {
	v, ok := ClaudeVersion(ctx, claudePath)
	return ok && VersionSupported(v)
}

// ReadClaude runs the headless /usage probe and maps its two windows. On a
// tripped cost guard it returns Spent and no reading. Nothing else from the
// output is kept or logged.
func ReadClaude(ctx context.Context, claudePath string, saved []string, timeout time.Duration) (ClaudeResult, error) {
	dir, err := store.Dir()
	if err != nil {
		return ClaudeResult{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ClaudeResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, claudePath, "--safe-mode", "-p", "/usage",
		"--output-format", "stream-json", "--verbose", "--no-session-persistence")
	cmd.Dir = dir
	cmd.Env = ProbeEnv(os.Environ(), saved, filepath.Dir(claudePath))
	proc.Prepare(cmd)
	cmd.Cancel = func() error { return cmd.Process.Kill() }
	cmd.WaitDelay = 500 * time.Millisecond
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return ClaudeResult{}, errors.New("could not start claude")
	}
	stop := proc.Contain(cmd)
	waitErr := cmd.Wait()
	timedOut := tctx.Err() != nil
	stop()
	// The caller giving up is not the probe running long: report it as an
	// error, so it never trips the guard.
	if err := ctx.Err(); err != nil {
		return ClaudeResult{}, err
	}
	if timedOut {
		return ClaudeResult{Spent: true}, nil
	}
	res, sawLine := parseUsage(out.Bytes())
	// A claude that failed to start or died before printing anything (node
	// missing, signed out, a broken shim) spent nothing: it is an error.
	if waitErr != nil && !sawLine {
		return ClaudeResult{}, errors.New("claude exited without output")
	}
	return res, nil
}

// parseUsage also reports whether an assistant or result line was seen.
func parseUsage(out []byte) (ClaudeResult, bool) {
	var res ClaudeResult
	spent, sawResult, sawAssistant := false, false, false
	var tool contract.Tool
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || !gjson.ValidBytes(line) {
			continue
		}
		msg := gjson.ParseBytes(line)
		switch msg.Get("type").String() {
		case "assistant":
			sawAssistant = true
			if m := msg.Get("message.model"); m.Exists() && m.String() != "<synthetic>" {
				spent = true
			}
			for _, k := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
				if msg.Get("message.usage."+k).Float() != 0 {
					spent = true
				}
			}
			for _, l := range msg.Get("usage_report.rate_limits.limits").Array() {
				id := ""
				switch l.Get("kind").String() {
				case "session":
					id = "five_hour"
				case "weekly_all":
					id = "seven_day"
				default:
					continue
				}
				pct, at := l.Get("percent"), l.Get("resets_at")
				if pct.Type != gjson.Number || at.Type != gjson.String {
					continue
				}
				t, err := time.Parse(time.RFC3339Nano, at.String())
				if err != nil {
					continue
				}
				p := pct.Float()
				if p < 0 {
					p = 0
				}
				if p > 100 {
					p = 100
				}
				tool.Windows = append(tool.Windows, contract.Window{ID: id, UsedPercent: p, ResetsAt: t.UTC()})
			}
		case "result":
			sawResult = true
			if msg.Get("num_turns").Float() != 0 || msg.Get("total_cost_usd").Float() != 0 {
				spent = true
			}
		}
	}
	sawLine := sawAssistant || sawResult
	if spent || !sawResult {
		res.Spent = true
		return res, sawLine
	}
	if len(tool.Windows) > 0 {
		tool.ReadAt = time.Now().UTC()
		res.Tool, res.HasReading = tool, true
	}
	return res, sawLine
}
