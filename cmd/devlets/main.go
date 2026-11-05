// Command devlets links a computer to the Devlets phone app.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/background"
	"github.com/joaquingalang/devlets-relay/internal/claude"
	"github.com/joaquingalang/devlets-relay/internal/codex"
	"github.com/joaquingalang/devlets-relay/internal/link"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/tick"
	"github.com/joaquingalang/devlets-relay/internal/ui"
	"github.com/joaquingalang/devlets-relay/internal/update"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Usage: devlets <command>

Commands:
  link          Link this computer to your phone
  setup         Turn on background checks
  status        Show what is linked and the last reading
  unlink        Remove the link and the hooks
  update        Install the latest version
  claude-statusline   (used by Claude Code)
  claude-stop         (used by Claude Code)
  codex-notify        (used by Codex)
  tick                (used by the background check)

Flags:
  --version     Print the version
`

// The hook entry points; tests replace them.
var (
	runStatusLine = claude.RunStatusLine
	runNotify     = codex.RunNotify
	startDetached = push.StartDetached
)

func main() {
	update.Current = version
	update.CleanupOld() // a Windows update leaves the old binary as .old
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWith(args, os.Stdin, stdout, stderr)
}

func runWith(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Dev builds stamp no relayVersion on the readings they send.
	if version != "dev" {
		push.RelayVersion = version
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version", "-version", "version":
		offerBackground(nil, stdin, stdout, stderr)
		fmt.Fprintln(stdout, version)
		cachedNotice(stderr) // stderr: scripts parse stdout, v=$(devlets --version)
		return 0
	case "-h", "--help", "help":
		offerBackground(nil, stdin, stdout, stderr)
		fmt.Fprint(stdout, usage)
		cachedNotice(stdout)
		return 0
	case "claude-statusline":
		// Never fails: the status line must keep working whatever happens here.
		defer func() { _ = recover() }()
		cfg, _ := store.LoadConfig()
		claude.StartPush = push.StartDetached
		_ = runStatusLine(stdin, stdout, cfg, time.Now())
		return 0
	case "claude-stop":
		// Never fails and prints nothing: Claude Code runs this after every turn.
		defer func() { _ = recover() }()
		_, _ = io.Copy(io.Discard, stdin)
		_ = startDetached("push", "--probe-claude")
		return 0
	case "codex-notify":
		// Never fails and prints nothing: Codex runs this after every turn.
		defer func() { _ = recover() }()
		cfg, _ := store.LoadConfig()
		codex.StartChain = codex.StartDetached
		codex.StartPush = push.StartDetached
		codex.ClientVersion = version
		_ = runNotify(args[1:], cfg, time.Now())
		return 0
	case "push":
		return runPush(args[1:], stderr)
	case "tick":
		return runTick(stderr)
	case "link":
		return withNotice(runLink(args[1:], stdin, stdout, stderr), stdout)
	case "setup":
		return withNotice(runSetup(args[1:], stdin, stdout, stderr), stdout)
	case "update":
		return withNotice(runUpdate(stdin, stdout, stderr), stdout)
	case "status":
		t := lookFor(stdout, false)
		defer t.Restore()
		offerBackground(t, stdin, stdout, stderr)
		link.Version = version
		update.Current = version
		link.AfterStatus = statusNotice
		if err := link.Status(stdout, time.Now(), t); err != nil {
			fmt.Fprintf(stderr, "devlets status: %v\n", err)
			return 1
		}
		healHelper(stdout, false)
		return 0
	case "unlink":
		link.Version = version
		t := lookFor(stdout, false)
		defer t.Restore()
		// Ctrl-C ends the spinner, so the cursor comes back and the command reports.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := link.Unlink(ctx, stdout, link.Options{UI: t}); err != nil {
			fmt.Fprintf(stderr, "devlets unlink: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "devlets: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// cachedNotice prints the "newer version" line from the cache a background
// check left. Only commands a person runs call it; hook commands never do.
func cachedNotice(w io.Writer) {
	update.Current = version
	if st, err := store.LoadState(); err == nil {
		update.CachedNotice(w, st)
	}
}

// withNotice ends a successful command's output with the cached notice.
func withNotice(code int, w io.Writer) int {
	if code == 0 {
		cachedNotice(w)
	}
	return code
}

// statusNotice is status's update line: the cached one, or, when no
// background check has ever cached a version, today's weekly network check.
func statusNotice(out io.Writer) {
	if st, err := store.LoadState(); err == nil && !st.LatestCheckedAt.IsZero() {
		update.CachedNotice(out, st)
		return
	}
	update.Notice(out, time.Now())
}

// updateCheck, updateApply and healCompanion are the update package's; tests
// replace them.
var (
	updateCheck   = update.Check
	updateApply   = update.Apply
	healCompanion = update.HealCompanion
)

// healHelper replaces an out-of-date devletsw.exe (Windows only; elsewhere
// HealCompanion does nothing) and says so. A getdevlets.com that does not pin
// this version yet is not worth a line unless loud is set (devlets update).
// It returns false when the helper is stale and could not be fixed.
func healHelper(w io.Writer, loud bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	healed, err := healCompanion(ctx)
	switch {
	case err == nil && healed:
		fmt.Fprintln(w, "Replaced the out-of-date background helper (devletsw.exe).")
	case err != nil && (loud || !errors.Is(err, update.ErrNotPinned)):
		fmt.Fprintf(w, "The background helper (devletsw.exe) is out of date and could not be replaced: %v\nRun devlets update again in a minute, or devlets setup.\n", err)
		return false
	}
	return true
}

// spinWait runs work under a spinner in the rich look, and always waits for
// it to finish, so a Ctrl-C never leaves it running while the command goes on.
// The plain look just runs it. It returns false if ctx ended first.
func spinWait(ctx context.Context, t *ui.Term, msg string, work func()) bool {
	if !t.Rich {
		work()
		return true
	}
	done := make(chan struct{})
	ok := t.Spin(ctx, msg, func() {
		defer close(done)
		work()
	})
	<-done
	return ok
}

// failTo reports an error on stderr: the rich look when stderr is a terminal
// too, today's plain line otherwise.
func failTo(t *ui.Term, stderr io.Writer, plain string) {
	if f, ok := stderr.(*os.File); ok && t.Rich && isTerminal(f) {
		et := *t
		et.Out = stderr
		et.Fail(strings.TrimSuffix(plain, "\n"))
		return
	}
	fmt.Fprint(stderr, plain)
}

// runUpdate is `devlets update`. The one-time background offer comes only
// when already up to date: after an update the new version offers it, and an
// offer while a newer release is pinned would hit ErrNotPinned.
func runUpdate(stdin io.Reader, stdout, stderr io.Writer) int {
	update.Current = version
	t := lookFor(stdout, false)
	defer t.Restore()
	sig, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(sig, 2*time.Minute)
	defer cancel()
	if version == "dev" {
		fmt.Fprintln(stdout, "This is a development build. Install a release to update.")
		return 0
	}
	if t.Rich {
		computer := ""
		if cfg, err := store.LoadConfig(); err == nil {
			computer = link.CleanName(cfg.Computer)
		}
		t.Header(version, computer)
	}
	var (
		latest string
		newer  bool
		err    error
	)
	spinWait(ctx, t, "Checking for a newer version…", func() { latest, newer, err = updateCheck(ctx) })
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		failTo(t, stderr, updateErr(err))
		return 1
	}
	if !newer {
		if t.Rich {
			t.OK("Up to date", "v"+version)
		} else {
			fmt.Fprintf(stdout, "devlets %s is up to date.\n", version)
		}
		clearProbeOff()
		if !healHelper(stderr, true) {
			return 1
		}
		offerBackground(t, stdin, stdout, stderr)
		return 0
	}
	spinWait(ctx, t, "Downloading and checking v"+latest+"…", func() { err = updateApply(ctx) })
	if err != nil {
		var ce *update.CompanionError
		if errors.As(err, &ce) {
			// The main binary is new; only the helper is stale.
			failTo(t, stderr, fmt.Sprintf("devlets update: devlets is now %s, but %v\nThe 15-minute check may be running. Run devlets update again in a minute, or devlets setup, and it will be replaced.\n", latest, ce))
			clearProbeOff()
			return 1
		}
		failTo(t, stderr, updateErr(err))
		return 1
	}
	if t.Rich {
		t.OK("Updated", "v"+version+" → v"+latest)
	} else {
		fmt.Fprintf(stdout, "Updated devlets %s to %s.\n", version, latest)
	}
	clearProbeOff()
	return 0
}

// clearProbeOff lifts the Claude probe guard after an update (RB1): the new
// version may fix what tripped it.
func clearProbeOff() {
	if cfg, err := store.LoadConfig(); err == nil && cfg.ClaudeProbeOff {
		cfg.ClaudeProbeOff = false
		_ = store.SaveConfig(cfg)
	}
}

// offerBackground is the one-time "turn this on?" for a link made before the
// background checks existed. It asks only when linked, a terminal is attached
// and the user has not answered yet.
func offerBackground(t *ui.Term, stdin io.Reader, stdout, stderr io.Writer) {
	cfg, err := store.LoadConfig()
	if err != nil || !link.NeedsOffer(cfg) {
		return
	}
	if !offerTerminal(stdin, stdout) {
		return
	}
	link.Version = version
	update.Current = version
	wirePush(stderr)
	if t == nil {
		t = lookFor(stdout, false)
		defer t.Restore()
	}
	// Ctrl-C ends the spinner (and restores the cursor) instead of killing the process.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	link.OfferBackground(ctx, bufio.NewReader(stdin), stdout, link.Options{Terminal: true, UI: t, Keys: keysFor(stdin)}, cfg)
}

// offerTerminal says whether the offer may ask: stdin and stdout must both be
// the terminal itself. Not the /dev/tty fallback of `devlets link`, so a
// captured `v=$(devlets --version)` or a pipe never gets a question.
var offerTerminal = func(stdin io.Reader, stdout io.Writer) bool {
	in, ok := stdin.(*os.File)
	if !ok || !isTerminal(in) {
		return false
	}
	o, ok := stdout.(*os.File)
	return ok && isTerminal(o)
}

// runSetup is `devlets setup [--yes]`.
func runSetup(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts := link.Options{}
	for _, a := range args {
		switch a {
		case "--yes", "-y":
			opts.Yes = true
		default:
			fmt.Fprintf(stderr, "devlets setup: unknown flag %q\n", a)
			return 2
		}
	}
	link.Version = version
	update.Current = version
	t := lookFor(stdout, opts.Yes)
	defer t.Restore()
	opts.UI = t
	in, closeIn := promptInput(stdin)
	defer closeIn()
	opts.Terminal = in != nil
	opts.Keys = keysFor(in)
	wirePush(stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := link.Setup(ctx, in, stdout, opts); err != nil {
		if errors.Is(err, link.ErrReported) {
			return 1
		}
		if errors.Is(err, link.ErrNoTerminal) {
			fmt.Fprintln(stderr, "devlets setup needs a terminal to ask before changing your settings. Run it in a terminal, or pass --yes.")
			return 1
		}
		fmt.Fprintf(stderr, "devlets setup: %v\n", err)
		return 1
	}
	return 0
}

// runLink is `devlets link [--yes] [--no-claude] [--no-codex]`.
func runLink(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts := link.Options{API: os.Getenv("DEVLETS_API")}
	for _, a := range args {
		switch a {
		case "--yes", "-y":
			opts.Yes = true
		case "--no-claude":
			opts.NoClaude = true
		case "--no-codex":
			opts.NoCodex = true
		default:
			fmt.Fprintf(stderr, "devlets link: unknown flag %q\n", a)
			return 2
		}
	}
	link.Version = version
	t := lookFor(stdout, opts.Yes)
	defer t.Restore()
	opts.UI = t
	in, closeIn := promptInput(stdin)
	defer closeIn()
	opts.Terminal = in != nil
	opts.Keys = keysFor(in)
	wirePush(io.Discard) // a 404 during the first check still unlinks; no noise
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := link.Run(ctx, in, stdout, opts); err != nil {
		if errors.Is(err, link.ErrReported) {
			return 1
		}
		if errors.Is(err, link.ErrNoTerminal) {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stderr, "devlets link: %v\n", err)
		return 1
	}
	return 0
}

const defaultAPI = "https://api.getdevlets.com"

// apiBase is the base saved at link time, else production (BR10). DEVLETS_API
// is honoured only by `devlets link`, which saves it into config.json.
func apiBase(cfg *store.Config) string {
	if cfg.APIBase != "" {
		return cfg.APIBase
	}
	return defaultAPI
}

// wirePush points push's diagnostics at w and gives it the Claude unhook.
func wirePush(w io.Writer) {
	push.Log = w
	push.RemoveBackground = func(cfg *store.Config) error { return background.Remove(w, cfg) }
	push.UnhookClaude = func(previous *string) error {
		var prev json.RawMessage
		if previous != nil {
			prev = json.RawMessage(*previous)
		}
		err := claude.Unhook(prev)
		if errors.Is(err, claude.ErrUserChanged) {
			fmt.Fprintln(w, "Claude Code status line was changed by the user; left as it is")
			return nil
		}
		return err
	}
}

// runTick is `devlets tick`, run by the OS timer every 15 minutes. It prints
// nothing and never prompts: the timer may mail or drop its output (cron mails
// it), so diagnostics go to push.log, like the detached push's.
func runTick(stderr io.Writer) int {
	cfg, err := store.LoadConfig()
	if errors.Is(err, store.ErrNotLinked) {
		return 0 // and creates nothing: an unlinked computer keeps no Devlets folder
	}
	if lf, lerr := push.OpenLog(); lerr == nil {
		defer lf.Close()
		stderr = lf
	} else {
		stderr = io.Discard // a scheduler would mail or log the real stderr
	}
	if err != nil {
		fmt.Fprintln(stderr, "devlets tick: cannot read config")
		return 1
	}
	wirePush(stderr)
	ignoreTerm() // a 404 removes this very job; let the unlink finish
	client := &mailbox.Client{Base: apiBase(cfg), Version: version}
	ctx, cancel := context.WithTimeout(context.Background(), tick.Timeout)
	defer cancel()
	err = tick.Run(ctx, cfg, client, push.Timer, time.Now())
	// After the check, so a slow download never delays it: a stale helper
	// (a half-failed update) replaces itself, and the next tick runs new code.
	if _, herr := healTickHelper(); herr != nil && !errors.Is(herr, update.ErrNotPinned) {
		fmt.Fprintf(stderr, "devlets tick: could not refresh devletsw.exe: %v\n", herr)
	}
	if err != nil {
		return 1 // already logged by push.Run
	}
	return 0
}

// healTickHelper is the tick's bounded HealCompanion.
func healTickHelper() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return healCompanion(ctx)
}

// runPush is `devlets push [--read-codex] [--probe-claude]`. It prints nothing
// to stdout; its stderr is push.log when it was started detached. Each flag
// asks for a probe, which happens only when push.ShouldProbe agrees.
func runPush(args []string, stderr io.Writer) int {
	readCodex, probeClaude := false, false
	for _, a := range args {
		switch a {
		case "--read-codex":
			readCodex = true
		case "--probe-claude":
			probeClaude = true
		default:
			fmt.Fprintf(stderr, "devlets push: unknown flag %q\n", a)
			return 2
		}
	}
	cfg, err := store.LoadConfig()
	if errors.Is(err, store.ErrNotLinked) {
		fmt.Fprintln(stderr, "Not linked. Run devlets link.")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "devlets push: cannot read config")
		return 1
	}
	st, err := store.LoadState()
	if err != nil {
		st = &store.State{} // unreadable: read as empty; push.Run heals it with a real reading
	}
	wirePush(stderr)
	client := &mailbox.Client{Base: apiBase(cfg), Version: version}
	now := time.Now()
	p, why := push.Select(cfg, st, readCodex, probeClaude, now)
	// Run bounds the probes (ProbeBudget) and the push (PushTimeout) itself;
	// this is only the outer cap for both.
	ctx, cancel := context.WithTimeout(context.Background(), push.ProbeBudget+push.PushTimeout)
	defer cancel()
	if err := push.Run(ctx, cfg, st, client, p, why, now); err != nil {
		return 1 // already logged by push.Run
	}
	return 0
}

// updateErr is the stderr line for a failed update; a Ctrl-C reads as a
// cancel, not as "context canceled".
func updateErr(err error) string {
	if errors.Is(err, context.Canceled) {
		return "Cancelled.\n"
	}
	return fmt.Sprintf("devlets update: %v\n", err)
}
