// Package link implements the user-facing commands: `devlets link`,
// `devlets status` and `devlets unlink` (BR11 to BR13, FR21).
//
// Nothing here prints the key, the write token or the read token, except the
// key inside the QR code and link the user is meant to scan.
package link

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/joaquingalang/devlets-relay/internal/background"
	"github.com/joaquingalang/devlets-relay/internal/claude"
	"github.com/joaquingalang/devlets-relay/internal/codex"
	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/crypto"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/ui"
	"github.com/joaquingalang/devlets-relay/internal/usage"
)

// Options are the flags of `devlets link`, plus test seams.
type Options struct {
	Yes, NoClaude, NoCodex bool
	// Terminal says the answers come from a real terminal. Only then does an
	// empty answer mean yes.
	Terminal     bool
	API          string        // relay API base; empty means production
	HelloTimeout time.Duration // how long to wait for the phone; 0 means 10 minutes
	Detect       func() (claude, codex bool)
	// UI is the look; nil means the plain look. Keys opens the raw key reader
	// for the pickers (and returns the restore func); nil, or an error, means
	// line prompts.
	UI   *ui.Term
	Keys func() (ui.Keys, func(), error)
}

// term is the look to print with. A Term without an Out writes to out.
func (o Options) term(out io.Writer) *ui.Term {
	if o.UI == nil {
		return ui.Plain(out)
	}
	t := *o.UI
	if t.Out == nil {
		t.Out = out
	}
	return &t
}

// openKeys opens the key reader when pickers can run: rich look, not --yes,
// and a Keys that works. The caller must run the restore func.
func (o Options) openKeys(t *ui.Term) (ui.Keys, func(), bool) {
	if !t.Rich || o.Yes || o.Keys == nil {
		return nil, nil, false
	}
	keys, restore, err := o.Keys()
	if err != nil || keys == nil {
		return nil, nil, false
	}
	if restore == nil {
		restore = func() {}
	}
	return keys, restore, true
}

// cancelled says the user backed out of a picker (Esc, Ctrl-C or the input
// ending). Nothing has changed yet when this happens.
func cancelled(err error) bool {
	return errors.Is(err, ui.ErrCancelled) || errors.Is(err, io.EOF)
}

// ask asks a yes/no question. With the rich look, Keys and no --yes it runs
// rich on the opened keys; otherwise (or if the keys won't open) it asks the
// plain [Y/n] question. --yes prints plainQ + " Y" as before.
func ask(o Options, out io.Writer, r *bufio.Reader, plainQ string, rich func(ui.Keys) (bool, error)) (bool, error) {
	if keys, restore, ok := o.openKeys(o.term(out)); ok {
		defer restore()
		return rich(keys)
	}
	return yesNo(r, out, o, plainQ), nil
}

// Version is the CLI version, for the User-Agent. main sets it.
var Version = "dev"

// ErrReported means the command already told the user what happened; main
// exits 1 without printing anything more.
var ErrReported = errors.New("already reported")

// ErrNoTerminal means there is nobody to ask: no terminal and no --yes.
var ErrNoTerminal = errors.New("devlets link needs a terminal to ask before changing your settings. Run it in a terminal, or pass --yes.")

const (
	msgNoTools = "Neither Claude Code nor Codex is installed on this computer.\n" +
		"Install one and sign in once, then run devlets link again:\n" +
		"  Claude Code: https://code.claude.com/docs/en/setup\n" +
		"  Codex: https://developers.openai.com/codex/cli"
	msgNothingToLink = "Nothing to link."
	msgCancelled     = "Cancelled. Nothing changed."
	msgShowAgain     = "Run devlets link again within 7 days to show the code."
	msgRemoved       = "This link was removed from the phone. Run devlets link to set it up again."
	msgClaudeLeft    = "Your Claude Code status line was changed after linking, so Devlets left it as it is."
)

// AfterStatus runs at the end of `devlets status`. main hooks the weekly
// "newer version" line here.
var AfterStatus func(out io.Writer)

const (
	defaultAPI   = "https://api.getdevlets.com"
	defaultWait  = 10 * time.Minute
	codexTimeout = 25 * time.Second
	maxName      = 64
)

// Seams for tests.
var (
	pollEvery   = 2 * time.Second
	waitingHook func() // called when polling for the hello starts
	executable  = os.Executable
	readCodex   = func(ctx context.Context) (contract.Tool, error) {
		return codex.ReadRateLimits(ctx, "codex", nil)
	}
)

// URL is the link the QR code carries. The key sits in the fragment, so a web
// server never receives it.
func URL(boxID string, key []byte) string {
	return "https://getdevlets.com/l#b=" + boxID + "&k=" + crypto.B64(key)
}

func (o Options) api() string {
	if o.API != "" {
		return o.API
	}
	return defaultAPI
}

func defaultDetect() (bool, bool) {
	_, cerr := exec.LookPath("claude")
	claudeFound := cerr == nil
	if !claudeFound {
		dir := os.Getenv("CLAUDE_CONFIG_DIR")
		if dir == "" {
			if h, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(h, ".claude")
			}
		}
		if dir != "" {
			if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
				claudeFound = true
			}
		}
	}
	_, xerr := exec.LookPath("codex")
	return claudeFound, xerr == nil
}

func computerName() string {
	h, _ := os.Hostname()
	h = strings.TrimSpace(h)
	if h == "" {
		h = "My computer"
	}
	if r := []rune(h); len(r) > maxName {
		h = string(r[:maxName])
	}
	return h
}

// prompt prints question and returns the trimmed answer line ("" at EOF).
func prompt(r *bufio.Reader, out io.Writer, question string) string {
	fmt.Fprint(out, question+" ")
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

// yesNo asks a [Y/n] question: y and yes are yes, and so is an empty answer
// typed at a real terminal (not one from a closed or redirected input).
func yesNo(r *bufio.Reader, out io.Writer, opts Options, question string) bool {
	if opts.Yes {
		fmt.Fprintln(out, question+" Y")
		return true
	}
	a := strings.ToLower(prompt(r, out, question))
	return (a == "" && opts.Terminal) || a == "y" || a == "yes"
}

// apiFor is where an existing box lives: the base saved at link time. Only a
// new box uses opts.API (DEVLETS_API), which is then saved with it.
func apiFor(opts Options, cfg *store.Config) string {
	if cfg != nil && cfg.APIBase != "" {
		return cfg.APIBase
	}
	return opts.api()
}

// Run is `devlets link`. in is where answers come from; nil means there is no
// terminal, and then only --yes may go ahead.
func Run(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	if in == nil {
		if !opts.Yes {
			return ErrNoTerminal
		}
		in = strings.NewReader("")
	}
	r := bufio.NewReader(in)
	cfg, err := store.LoadConfig()
	switch {
	case err == nil:
		choice := "1"
		if i, cerr, ok := relinkPicker(opts, out); ok {
			if cerr != nil {
				if cancelled(cerr) {
					fmt.Fprintln(out, msgCancelled)
					return nil
				}
				return cerr
			}
			choice = []string{"1", "2", "3"}[i]
		} else {
			fmt.Fprintln(out, "This computer is already linked.")
			fmt.Fprintln(out, "  1) Show the code again")
			fmt.Fprintln(out, "  2) Start over")
			fmt.Fprintln(out, "  3) Cancel")
			if !opts.Yes {
				choice = strings.ToLower(prompt(r, out, "Choose [1]:"))
			}
		}
		switch choice {
		case "", "1", "show", "show the code again":
			return showAgain(ctx, out, opts, cfg)
		case "2", "start", "start over":
			client := &mailbox.Client{Base: apiFor(opts, cfg), Version: Version}
			if err := teardown(ctx, out, cfg, client, true); err != nil {
				return err
			}
			return fresh(ctx, r, out, opts)
		default:
			fmt.Fprintln(out, msgCancelled)
			return nil
		}
	case errors.Is(err, store.ErrNotLinked):
		return fresh(ctx, r, out, opts)
	default:
		return fmt.Errorf("cannot read the saved link: %w", err)
	}
}

func showAgain(ctx context.Context, out io.Writer, opts Options, cfg *store.Config) error {
	key, err := crypto.UnB64(cfg.Key)
	if err != nil || len(key) != 32 {
		return errors.New("the saved key is damaged; choose Start over")
	}
	client := &mailbox.Client{Base: apiFor(opts, cfg), Version: Version}
	// a hello already on the server is an older phone: wait for a new one
	baseline, herr := client.Hello(ctx, cfg.BoxID, cfg.WriteToken)
	if errors.Is(herr, mailbox.ErrGone) {
		return removedFromPhone(out, cfg)
	}
	t := opts.term(out)
	printCode(t, URL(cfg.BoxID, key), crypto.ConfirmCode(key))
	err = waitHello(ctx, t, client, cfg.BoxID, cfg.WriteToken, key, baseline, opts.HelloTimeout, cfg.Background.Timer || cfg.Background.StopHook)
	if errors.Is(err, mailbox.ErrGone) {
		return removedFromPhone(out, cfg)
	}
	return err
}

// removedFromPhone treats a 404 like BR12: restore both tools and delete the
// local files, so the next `devlets link` starts fresh.
func removedFromPhone(out io.Writer, cfg *store.Config) error {
	if err := restoreTools(out, cfg); err != nil {
		return ErrReported
	}
	_ = store.Remove()
	fmt.Fprintln(out, msgRemoved)
	return ErrReported
}

// printCode shows the QR and what to do with it. Plain keeps the old lines;
// rich draws step 4 with the QR box (RL6).
func printCode(t *ui.Term, link, code string) {
	spaced := code[:3] + " " + code[3:]
	if !t.Rich {
		out := t.Out
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Scan this code in the Devlets app (when adding a meter: Next: scan the code; otherwise Settings → Computers → Link a computer), then tap Scan code.")
		printQR(out, link)
		fmt.Fprintln(out, "or open it with your phone's camera")
		fmt.Fprintln(out, "Don't share or stream the QR code or link: they open your readings.")
		fmt.Fprintln(out)
		fmt.Fprintf(out, "Code: %s (if your phone shows a code, it must match)\n", spaced)
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Waiting for your phone...")
		return
	}
	t.Println()
	t.Steps(linkSteps, 3)
	t.Println()
	qr := qrLines(link)
	qrW := 0
	for _, l := range qr {
		if n := utf8.RuneCountInString(l); n > qrW {
			qrW = n
		}
	}
	col := []string{"Scan this in the Devlets app", "", "Adding a meter?", "  Tap Next: scan the code", "",
		"Otherwise:", "  Settings → Computers →", "  Link a computer", "", "Then tap Scan code.", "Or use your phone's camera."}
	lines := []string{""}
	// QR rows are never cut: a truncated code won't scan. When the box would
	// not fit around them, the QR goes out unboxed and only the text is boxed.
	bareQR := t.Width < qrW+10
	if t.Width >= qrW+44 {
		for i := 0; i < len(qr) || i < len(col); i++ {
			l, c := "", ""
			if i < len(qr) {
				l = qr[i]
			}
			if i < len(col) {
				c = col[i]
			}
			lines = append(lines, padRunes(l, qrW)+"     "+c)
		}
	} else {
		if bareQR {
			for _, l := range qr {
				t.Println("  " + l)
			}
			lines = []string{""}
		} else {
			lines = append(lines, qr...)
			lines = append(lines, "")
		}
		lines = append(lines, col...)
	}
	lines = append(lines, "", "Code "+spaced+" · it must match if your phone shows one", "⚠ Don't share or stream this. It opens your readings.")
	t.Box(lines)
}

func padRunes(s string, n int) string {
	if d := n - utf8.RuneCountInString(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

var linkSteps = []string{"Tools", "Hook up", "First reading", "Scan"}

// richQuestions asks the tools checklist and then the background switch on
// one set of keys. With nothing chosen it returns before the switch.
func richQuestions(t *ui.Term, keys ui.Keys, canClaude, canCodex, hasClaude, hasCodex bool, opts Options) (claude, codex, bg bool, err error) {
	if !canClaude && !canCodex {
		return false, false, false, nil
	}
	items := []ui.Item{
		{Label: "Claude Code", Detail: "adds to your status line (yours keeps working)", On: canClaude, Disabled: !canClaude},
		{Label: "Codex", Detail: "runs after each Codex reply", On: canCodex, Disabled: !canCodex},
	}
	if hasClaude && opts.NoClaude {
		items[0].Detail = "skipped (--no-claude)"
	} else if !hasClaude {
		items[0].Detail = ""
	}
	if hasCodex && opts.NoCodex {
		items[1].Detail = "skipped (--no-codex)"
	} else if !hasCodex {
		items[1].Detail = ""
	}
	on, err := ui.Checklist(t, keys, "What should Devlets send to your phone?", items)
	if err != nil {
		return false, false, false, err
	}
	claude, codex = canClaude && on[0], canCodex && on[1]
	if !claude && !codex {
		return false, false, false, nil
	}
	bg, err = ui.Switch(t, keys, background.Title, background.Body, true)
	return claude, codex, bg, err
}

// relinkPicker runs the already-linked picker; ok is false when pickers
// can't run. The keys are restored by defer.
func relinkPicker(opts Options, out io.Writer) (i int, err error, ok bool) {
	keys, restore, ok := opts.openKeys(opts.term(out))
	if !ok {
		return 0, nil, false
	}
	defer restore()
	i, err = ui.Choose(opts.term(out), keys, "This computer is already linked.", []string{"Show the code again", "Start over", "Cancel"})
	return i, err, true
}

// questionPickers opens the keys, asks the rich questions and restores the
// keys by defer. ok is false when pickers can't run.
func questionPickers(t *ui.Term, opts Options, canClaude, canCodex, hasClaude, hasCodex bool) (claude, codex, bg bool, err error, ok bool) {
	keys, restore, ok := opts.openKeys(t)
	if !ok {
		return false, false, false, nil, false
	}
	defer restore()
	claude, codex, bg, err = richQuestions(t, keys, canClaude, canCodex, hasClaude, hasCodex, opts)
	return claude, codex, bg, err, true
}

func fresh(ctx context.Context, r *bufio.Reader, out io.Writer, opts Options) error {
	// Before anything else: a new box's base is saved and holds the write token's traffic for good.
	if !mailbox.SecureBase(opts.api()) {
		return errors.New("DEVLETS_API must start with https:// (plain http only for localhost). Nothing was changed.")
	}
	detect := opts.Detect
	if detect == nil {
		detect = defaultDetect
	}
	hasClaude, hasCodex := detect()
	t := opts.term(out)
	if t.Rich && !hasClaude && !hasCodex {
		lines := strings.Split(msgNoTools, "\n")
		longest := 0
		for _, l := range lines {
			if n := utf8.RuneCountInString(l); n > longest {
				longest = n
			}
		}
		if longest+6 > t.Width-4 {
			// a box would cut the install URLs: print them whole instead
			for _, l := range lines {
				t.Println("  " + l)
			}
		} else {
			t.Box(lines)
		}
		return ErrReported
	}
	if t.Rich {
		t.Banner(Version, "Your AI limits,", "on your phone.")
		t.Steps(linkSteps, 0)
	}
	canClaude, canCodex := hasClaude && !opts.NoClaude, hasCodex && !opts.NoCodex
	wantClaude, wantCodex, wantBackground := false, false, false
	wantClaude, wantCodex, wantBackground, qerr, picked := questionPickers(t, opts, canClaude, canCodex, hasClaude, hasCodex)
	if picked {
		if err := qerr; err != nil {
			if cancelled(err) {
				fmt.Fprintln(out, msgCancelled)
				return nil
			}
			return err
		}
		if (wantClaude || wantCodex) && !wantBackground {
			t.Println(t.Dim(background.OffNote))
		}
	} else {
		if canClaude {
			wantClaude = yesNo(r, out, opts, "Send your Claude usage to your phone?\n  This adds Devlets to your Claude Code status line. Your current status line keeps working. [Y/n]")
		}
		if canCodex {
			wantCodex = yesNo(r, out, opts, "Send your Codex usage to your phone?\n  This runs Devlets after each Codex reply. [Y/n]")
		}
	}
	if !wantClaude && !wantCodex {
		if !hasClaude && !hasCodex {
			fmt.Fprintln(out, msgNoTools)
		} else {
			fmt.Fprintln(out, msgNothingToLink)
		}
		return ErrReported
	}
	if !picked {
		var err error
		if wantBackground, err = askBackground(r, out, opts); err != nil {
			fmt.Fprintln(out, msgCancelled)
			return nil
		}
	}

	// 1. read Codex first, before anything changes
	var codexTool *contract.Tool
	if t.Rich {
		t.Println()
		t.Steps(linkSteps, 1)
		t.Println()
	}
	if wantCodex {
		cctx, cancel := context.WithTimeout(ctx, codexTimeout)
		type result struct {
			tool contract.Tool
			err  error
		}
		ch := make(chan result, 1)
		read := func() {
			ct, err := readCodex(cctx)
			ch <- result{ct, err}
		}
		var res result
		if !t.Rich {
			read()
			res = <-ch
		} else if t.Spin(cctx, "Asking Codex for your limits…", read) {
			res = <-ch
		} else {
			res.err = cctx.Err()
		}
		cancel()
		if res.err != nil {
			t.Fail("Could not read Codex usage yet. The next Codex reply will add it.")
		} else {
			codexTool = &res.tool
		}
	}

	// 2. key and box
	key, err := crypto.NewKey()
	if err != nil {
		return errors.New("could not create a key")
	}
	client := &mailbox.Client{Base: opts.api(), Version: Version}
	boxID, writeToken, err := client.Create(ctx, crypto.TokenHash(crypto.ReadToken(key)))
	if err != nil {
		return fmt.Errorf("could not reach Devlets to create the link: %w", err)
	}
	cfg := &store.Config{APIBase: opts.api(), BoxID: boxID, WriteToken: writeToken, Key: crypto.B64(key), Computer: computerName()}
	if err := store.SaveConfig(cfg); err != nil {
		_ = client.Delete(ctx, boxID, writeToken)
		return errors.New("could not save the link on this computer")
	}

	// 3. hook the chosen tools (cfg is new, so nothing is hooked yet)
	exe, exeErr := executable()
	if exeErr != nil {
		exe = "devlets"
	}
	if wantClaude && !cfg.Claude.Hooked {
		prev, err := claude.Hook(exe)
		if err != nil {
			t.Fail(fmt.Sprintf("Could not change the Claude Code settings: %v\nSkipping Claude Code.", err))
		} else {
			cfg.Claude = store.Hook{Hooked: true}
			if prev != nil {
				s := string(prev)
				cfg.Claude.Previous = &s
			}
			if err := store.SaveConfig(cfg); err != nil {
				// the saved previous would be lost: put the settings back now
				_ = claude.Unhook(prev)
				cfg.Claude = store.Hook{}
				t.Fail("Could not save the Claude Code hook record. Skipping Claude Code.")
			} else if t.Rich {
				detail := "hooked"
				if prev != nil {
					detail = "hooked · your current status line still runs"
				}
				t.OK("Claude Code", detail)
			}
		}
	}
	if wantCodex && !cfg.Codex.Hooked {
		prev, err := codex.Hook(exe)
		if err != nil {
			t.Fail(fmt.Sprintf("Could not change the Codex config: %v\nSkipping Codex.", err))
		} else {
			cfg.Codex = store.Hook{Hooked: true}
			if prev != "" {
				cfg.Codex.Previous = &prev
			}
			note := codex.PreviousNote(prev)
			if err := store.SaveConfig(cfg); err != nil {
				_ = codex.Unhook(prev)
				cfg.Codex = store.Hook{}
				if note != "" {
					t.Println(note)
				}
				t.Fail("Could not save the Codex hook record. Skipping Codex.")
			} else if !t.Rich {
				if note != "" {
					t.Println(note)
				}
			} else {
				detail := "hooked"
				if prev != "" && note == "" {
					detail = "hooked · your previous notify still runs"
				}
				t.OK("Codex", detail)
				if note != "" {
					t.Println("    " + t.Dim(note))
				}
			}
		}
	}

	if !cfg.Claude.Hooked && !cfg.Codex.Hooked {
		// nothing ended up hooked: undo the box and stop
		_ = client.Delete(ctx, boxID, writeToken)
		_ = store.Remove()
		fmt.Fprintln(out, msgNothingToLink)
		return ErrReported
	}

	// 4. ONE reading: hooked list and the Codex tool when read
	now := time.Now().UTC()
	hooked := []string{}
	if cfg.Claude.Hooked {
		hooked = append(hooked, "claude")
	}
	if cfg.Codex.Hooked {
		hooked = append(hooked, "codex")
	}
	reading := contract.Reading{V: 1, Computer: cfg.Computer, SentAt: now, Hooked: hooked, Tools: map[string]contract.Tool{}}
	if codexTool != nil && cfg.Codex.Hooked {
		reading.Tools["codex"] = *codexTool
	}
	st := &store.State{Reading: reading}
	_ = store.SaveState(st)

	// The background checks come first, once the hooks are saved: their first
	// check sends the one reading, with both tools. Two PUTs seconds apart
	// would hit the server's one-a-minute limit.
	cfg.Background.Offered = true
	if wantBackground {
		bo, notes := backgroundOptions(ctx, t)
		if err := background.SetupWith(ctx, out, cfg, exe, client, bo); err != nil {
			*notes = append(*notes, err.Error())
		}
		reportBackground(t, cfg, *notes)
	} else {
		cfg.Background.Declined = true
		_ = store.SaveConfig(cfg)
		if t.Rich {
			t.Row("Background", t.Dim("off"))
		}
	}
	if t.Rich {
		t.Println()
		t.Steps(linkSteps, 2)
		t.Println()
	}
	if cur, err := store.LoadState(); err == nil {
		st = cur
	}
	printMeters(t, st, cfg, time.Now())
	if st.LastPush.At.IsZero() {
		// nothing sent it (no background, or it failed or had nothing to send)
		if len(st.Reading.Tools) > 0 {
			reading.Tools = st.Reading.Tools
		}
		reading.RelayVersion = push.RelayVersion // else the first status redraw sees a mismatch and pushes again
		if plain, err := json.Marshal(reading); err == nil {
			if env, err := crypto.Seal(key, boxID, crypto.Version, plain); err == nil {
				if err := client.Put(ctx, boxID, writeToken, env); err != nil {
					fmt.Fprintln(out, "Could not send the first reading. It goes out with the next one.")
				} else {
					st.LastPush = store.Pushed{At: now, Reading: reading}
				}
			}
		}
		st.Reading = reading
		_ = store.SaveState(st)
	}

	// 5. the code, then wait for the phone
	printCode(t, URL(boxID, key), crypto.ConfirmCode(key))
	err = waitHello(ctx, t, client, boxID, writeToken, key, nil, opts.HelloTimeout, cfg.Background.Timer)
	if errors.Is(err, mailbox.ErrGone) {
		return errors.New("this link was deleted. Run devlets link to start again")
	}
	return err
}

// printMeters shows one line per hooked tool, as the phone will: from the
// saved reading, or waiting when the tool has none yet (RL8).
func printMeters(t *ui.Term, st *store.State, cfg *store.Config, now time.Time) {
	for _, name := range []string{"claude", "codex"} {
		if (name == "claude" && !cfg.Claude.Hooked) || (name == "codex" && !cfg.Codex.Hooked) {
			continue
		}
		var tool *contract.Tool
		if v, ok := st.Reading.Tools[name]; ok {
			tool = &v
		}
		m := ui.PickWindow(name, tool, now)
		hint := m.Waiting && name == "claude" && m.WaitText == "waiting for the first reading"
		if t.Rich {
			t.Println("  " + t.Meter(m, now))
			if hint { // on its own line so a narrow terminal still fits
				t.Println("            " + t.Dim("Send Claude Code any message."))
			}
		} else {
			if hint {
				m.WaitText += ". Send Claude Code any message."
			}
			t.Println(t.Meter(m, now))
		}
	}
	if t.Rich {
		t.Println()
	}
}

// successPanel is RL9's panel; phone has been through cleanName.
func successPanel(phone string, bgOn bool) []string {
	timing := "OpenCode, the desktop apps and the cloud: every 15 minutes."
	if !bgOn {
		timing = "Background checks are off: other tools won't update your phone."
	}
	return []string{"", "✓  Linked to " + phone, "",
		"Claude Code and Codex update your phone right after a reply.", timing, "",
		"devlets status    see the last reading", "devlets unlink    stop and restore your settings", ""}
}

// waitHello polls for the phone's hello. A hello equal to baseline is an old
// one and is ignored. Rich shows a spinner and the success panel; plain keeps
// the one line.
func waitHello(ctx context.Context, t *ui.Term, client *mailbox.Client, boxID, writeToken string, key []byte, baseline *crypto.Envelope, timeout time.Duration, bgOn bool) error {
	if timeout <= 0 {
		timeout = defaultWait
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if waitingHook != nil {
		waitingHook()
	}
	if !t.Rich {
		phone, err := pollHello(wctx, client, boxID, writeToken, key, baseline)
		return finishWait(t, phone, err, bgOn)
	}
	var (
		phone string
		err   error
	)
	finished := make(chan struct{})
	work := func() {
		defer close(finished)
		phone, err = pollHello(wctx, client, boxID, writeToken, key, baseline)
	}
	t.Spin(wctx, "Waiting for your phone…   "+t.Dim("Ctrl-C stops waiting; the link stays"), work)
	<-finished // the poll ends with wctx, so this is prompt
	return finishWait(t, phone, err, bgOn)
}

func finishWait(t *ui.Term, phone string, err error, bgOn bool) error {
	switch {
	case err == nil:
		if t.Rich {
			t.Println()
			t.Flash(successPanel(phone, bgOn))
		} else {
			t.Println("✓ Linked to " + phone)
		}
		return nil
	case errors.Is(err, mailbox.ErrGone):
		return mailbox.ErrGone
	}
	t.Println(msgShowAgain) // timeout or Ctrl-C: the link stays
	return ErrReported
}

// pollHello returns the phone's (cleaned) name once its hello arrives, or
// ErrGone, or ctx's error.
func pollHello(wctx context.Context, client *mailbox.Client, boxID, writeToken string, key []byte, baseline *crypto.Envelope) (string, error) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		env, err := client.Hello(wctx, boxID, writeToken)
		switch {
		case errors.Is(err, mailbox.ErrGone):
			return "", mailbox.ErrGone
		case err == nil && env != nil && !(baseline != nil && *env == *baseline):
			if pt, err := crypto.Open(key, boxID, *env); err == nil {
				var h struct {
					Phone string `json:"phone"`
				}
				// only a hello that names a phone counts: a reading the server
				// reflects back opens too, but has no phone (RH1)
				if json.Unmarshal(pt, &h) == nil && CleanName(h.Phone) != "" {
					return CleanName(h.Phone), nil
				}
			}
		}
		select {
		case <-wctx.Done():
			return "", wctx.Err()
		case <-tick.C:
		}
	}
}

// cleanName drops control characters from a name that came from another device.
// It returns "" when nothing is left.
func CleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxName {
		s = string(r[:maxName])
	}
	return s
}

// teardown deletes the box and restores both tools, then removes the local
// files. With strictDelete a failed DELETE (other than 404) stops everything
// before any setting changes.
func teardown(ctx context.Context, out io.Writer, cfg *store.Config, client *mailbox.Client, strictDelete bool) error {
	// A Ctrl-C only stops the spinner wait: the server delete gets its own
	// short deadline so it is not cut off half way.
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer dcancel()
	if err := client.Delete(dctx, cfg.BoxID, cfg.WriteToken); err != nil && !errors.Is(err, mailbox.ErrGone) {
		if strictDelete {
			return errors.New("could not reach Devlets to delete the old link; nothing was changed")
		}
		fmt.Fprintln(out, "Could not reach Devlets to delete the link there. It expires on its own after 90 days.")
	}
	if err := restoreTools(out, cfg); err != nil {
		return err
	}
	return store.Remove()
}

// restoreTools unhooks each hooked tool and saves config.json after each one.
// On a failure it names the file, keeps config.json (it holds the saved
// previous values) and returns an error.
func restoreTools(out io.Writer, cfg *store.Config) error {
	failed := false
	// the timer and the Stop hook first: they run the tools being restored
	if err := background.Remove(out, cfg); err != nil {
		failed = true
		fmt.Fprintln(out, "Fix that, then run devlets unlink again.")
	}
	if cfg.Claude.Hooked {
		var prev json.RawMessage
		if cfg.Claude.Previous != nil {
			prev = json.RawMessage(*cfg.Claude.Previous)
		}
		err := claude.Unhook(prev)
		if errors.Is(err, claude.ErrUserChanged) {
			fmt.Fprintln(out, msgClaudeLeft)
			err = nil
		}
		if err != nil {
			failed = true
			fmt.Fprintf(out, "Could not restore Claude Code: %v\nFix %s by hand, then run devlets unlink again.\n", err, claudeSettingsPath())
		} else {
			cfg.Claude = store.Hook{}
			_ = store.SaveConfig(cfg)
		}
	}
	if cfg.Codex.Hooked {
		prev := ""
		if cfg.Codex.Previous != nil {
			prev = *cfg.Codex.Previous
		}
		if err := codex.Unhook(prev); err != nil {
			failed = true
			fmt.Fprintf(out, "Could not restore Codex: %v\nFix %s by hand, then run devlets unlink again.\n", err, codexConfigPath())
		} else {
			cfg.Codex = store.Hook{}
			_ = store.SaveConfig(cfg)
		}
	}
	if failed {
		return errors.New("some settings could not be restored")
	}
	return nil
}

// Unlink is `devlets unlink` (BR13).
func Unlink(ctx context.Context, out io.Writer, opts Options) error {
	cfg, err := store.LoadConfig()
	if errors.Is(err, store.ErrNotLinked) {
		fmt.Fprintln(out, "Not linked. Run devlets link.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the saved link: %w", err)
	}
	client := &mailbox.Client{Base: apiFor(opts, cfg), Version: Version}
	t := opts.term(out)
	if !t.Rich {
		if err := teardown(ctx, out, cfg, client, false); err != nil {
			return err
		}
		fmt.Fprintln(out, "Unlinked. Your Claude Code and Codex settings are back as they were.")
		return nil
	}
	t.Header(Version, CleanName(cfg.Computer))
	// teardown's messages are held until the spinner is gone, so they don't
	// tangle with it. Spin may return early (Ctrl-C) while teardown still
	// runs on cfg: wait for it before anything else touches the files.
	var held bytes.Buffer
	done := make(chan error, 1)
	t.Spin(ctx, "Removing the link and restoring your settings…", func() {
		done <- teardown(ctx, &held, cfg, client, false)
	})
	err = <-done
	_, _ = out.Write(held.Bytes())
	if err != nil {
		return err
	}
	t.OK("Unlinked", "your Claude Code and Codex settings are back as they were")
	return nil
}

// Status is `devlets status` (BR13). A nil t, or a plain one, prints today's
// layout byte for byte.
func Status(out io.Writer, now time.Time, t *ui.Term) error {
	cfg, err := store.LoadConfig()
	if errors.Is(err, store.ErrNotLinked) {
		fmt.Fprintln(out, "Not linked. Run devlets link.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the saved link: %w", err)
	}
	st, err := store.LoadState()
	if err != nil {
		st = &store.State{}
	}
	if t != nil && t.Rich {
		rt := *t
		if rt.Out == nil {
			rt.Out = out
		}
		richStatus(&rt, cfg, st, now)
		if AfterStatus != nil {
			AfterStatus(out)
		}
		return nil
	}
	id := cfg.BoxID
	if len(id) > 4 {
		id = id[len(id)-4:]
	}
	fmt.Fprintf(out, "Computer:    %s\n", cfg.Computer)
	fmt.Fprintf(out, "Link:        ...%s\n", id)
	tool := func(label, key string, h store.Hook) {
		if !h.Hooked {
			fmt.Fprintf(out, "%-12s not hooked\n", label+":")
			return
		}
		last := "no reading yet"
		if t, ok := st.Reading.Tools[key]; ok && !t.ReadAt.IsZero() {
			last = "last reading " + age(now, t.ReadAt)
		}
		fmt.Fprintf(out, "%-12s hooked, %s\n", label+":", last)
	}
	tool("Claude Code", "claude", cfg.Claude)
	if note := oldClaudeNote(cfg, st); note != "" {
		fmt.Fprintf(out, "%-12s %s\n", "", note)
	}
	tool("Codex", "codex", cfg.Codex)
	if cfg.Codex.Hooked && cfg.Codex.Previous != nil {
		if note := codex.PreviousNote(*cfg.Codex.Previous); note != "" {
			fmt.Fprintf(out, "%-12s %s\n", "", note)
		}
	}
	if st.LastPush.At.IsZero() {
		fmt.Fprintf(out, "Last push:   never\n")
	} else {
		fmt.Fprintf(out, "Last push:   %s (%s)\n", age(now, st.LastPush.At), st.LastPush.At.Local().Format("2006-01-02 15:04"))
	}
	writeBackground(out, cfg, st, now)
	if AfterStatus != nil {
		AfterStatus(out)
	}
	return nil
}

// richStatus is Status's rich look (plan §3.2).
func richStatus(t *ui.Term, cfg *store.Config, st *store.State, now time.Time) {
	row := func(label, value string) { t.Println("  " + padRunes(label, 12) + " " + value) }
	tick := t.Grey(34, "✓")
	t.Header(Version, CleanName(cfg.Computer))
	any := false
	for _, name := range []string{"claude", "codex"} {
		if (name == "claude" && !cfg.Claude.Hooked) || (name == "codex" && !cfg.Codex.Hooked) {
			continue
		}
		var tool *contract.Tool
		m := ui.PickWindow(name, nil, now)
		if v, ok := st.Reading.Tools[name]; ok {
			tool = &v
			m = ui.PickWindow(name, tool, now)
			if !v.ReadAt.IsZero() {
				m.ReadText = "read " + age(now, v.ReadAt)
			}
		}
		t.Println("  " + t.Meter(m, now))
		any = true
	}
	if any {
		t.Println()
	}
	hook := func(label string, h store.Hook) string {
		if h.Hooked {
			return tick + " " + label
		}
		return t.Dim("· " + label)
	}
	row("Hooks", hook("Claude Code", cfg.Claude)+"   "+hook("Codex", cfg.Codex))
	bg := cfg.Background
	switch {
	case !bg.Timer && bg.StopHook:
		row("Background", tick+" on (reply hook only)")
	case bg.Timer && st.LastTickAt.IsZero():
		row("Background", tick+" on · no check yet")
	case bg.Timer:
		row("Background", tick+" on · last check "+age(now, st.LastTickAt))
	default:
		row("Background", t.Dim("off · run devlets setup"))
	}
	if st.LastPush.At.IsZero() {
		row("Phone", tick+" linked · "+t.Dim("no push yet"))
	} else {
		row("Phone", tick+" linked · last push "+age(now, st.LastPush.At))
	}
	var notes []string
	if note := oldClaudeNote(cfg, st); note != "" {
		notes = append(notes, note)
	}
	if cfg.Codex.Hooked && cfg.Codex.Previous != nil {
		if note := codex.PreviousNote(*cfg.Codex.Previous); note != "" {
			notes = append(notes, note)
		}
	}
	if cfg.ClaudeProbeOff {
		notes = append(notes, fmt.Sprintf("Probes: Claude %d, Codex %d", st.ClaudeCheck.Probes, st.CodexCheck.Probes),
			"Claude probe: off, because a check spent tokens. devlets update, or linking again, turns it back on.")
	}
	if len(notes) > 0 {
		t.Println()
		for _, n := range notes {
			t.Println("  " + t.Dim(n))
		}
	}
}

// claudeVersion is usage.ClaudeVersion; tests replace it.
var claudeVersion = usage.ClaudeVersion

// oldClaudeNote explains the missing Claude reading when the installed Claude
// Code is older than the version the probe needs (the probe skips it silently).
// It runs `claude --version` only when there is no reading to explain.
func oldClaudeNote(cfg *store.Config, st *store.State) string {
	if !cfg.Claude.Hooked || cfg.ClaudePath == "" {
		return ""
	}
	if t, ok := st.Reading.Tools["claude"]; ok && !t.ReadAt.IsZero() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	v, ok := claudeVersion(ctx, cfg.ClaudePath)
	if !ok || usage.VersionSupported(v) {
		return ""
	}
	return fmt.Sprintf("Claude Code %s is older than %s, so the background check cannot read its limits. Run claude update.", v, usage.MinClaudeVersion)
}

// writeBackground prints the Background, Probes and probe-off lines.
func writeBackground(out io.Writer, cfg *store.Config, st *store.State, now time.Time) {
	bg := cfg.Background
	switch {
	case !bg.Timer && bg.StopHook:
		fmt.Fprintf(out, "Background:  on (reply hook only)\n")
	case bg.Timer:
		if st.LastTickAt.IsZero() {
			fmt.Fprintf(out, "Background:  on, no check yet\n")
		} else {
			fmt.Fprintf(out, "Background:  on, last check %s\n", age(now, st.LastTickAt))
		}
	case bg.Declined:
		fmt.Fprintf(out, "Background:  off (declined; run devlets setup to turn it on)\n")
	default:
		fmt.Fprintf(out, "Background:  off (run devlets setup)\n")
	}
	fmt.Fprintf(out, "Probes:      Claude %d, Codex %d\n", st.ClaudeCheck.Probes, st.CodexCheck.Probes)
	if cfg.ClaudeProbeOff {
		fmt.Fprintln(out, "Claude probe: off, because a check spent tokens. devlets update, or linking again, turns it back on.")
	}
}

// age says how long ago t was, in whole units.
func age(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d d ago", int(d/(24*time.Hour)))
}

// claudeSettingsPath mirrors where the claude package reads settings.json.
func claudeSettingsPath() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "settings.json")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude", "settings.json")
}

// codexConfigPath mirrors where the codex package reads config.toml.
func codexConfigPath() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return filepath.Join(d, "config.toml")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".codex", "config.toml")
}

// askBackground asks the RB8 question (with the macOS notice when it applies).
// The error is only ui.ErrCancelled: the user backed out and nothing changed.
func askBackground(r *bufio.Reader, out io.Writer, opts Options) (bool, error) {
	if runtime.GOOS == "darwin" {
		fmt.Fprintln(out, background.MacNotice)
	}
	t := opts.term(out)
	on, err := ask(opts, out, r, background.Question, func(k ui.Keys) (bool, error) {
		return ui.Switch(t, k, background.Title, background.Body, true)
	})
	if err != nil {
		if cancelled(err) {
			return false, ui.ErrCancelled
		}
		return false, err
	}
	if !on && t.Rich && opts.Keys != nil && !opts.Yes {
		t.Println(t.Dim(background.OffNote))
	}
	return on, nil
}

// NeedsOffer says whether an existing link should be offered the background
// checks: the timer is off and the question was never answered. A yes that
// could only add the reply hook (the Windows companion wasn't pinned) leaves
// Offered false, so it is asked again after `devlets update`.
func NeedsOffer(cfg *store.Config) bool {
	return cfg != nil && !cfg.Background.Timer && !cfg.Background.Declined && !cfg.Background.Offered
}

// OfferBackground is the one-time "turn this on?" for a link made before the
// background checks existed. It never asks without a terminal. A no is
// remembered (Declined) so it is not asked again; a yes runs Setup. It returns
// whether the checks were turned on.
func OfferBackground(ctx context.Context, r *bufio.Reader, out io.Writer, opts Options, cfg *store.Config) bool {
	if !opts.Terminal || !NeedsOffer(cfg) {
		return false
	}
	opts.Yes = false
	on, err := askBackground(r, out, opts)
	if err != nil {
		return false // backed out: ask again next time
	}
	cfg.Background.Offered = true
	if !on {
		cfg.Background.Declined = true
		_ = store.SaveConfig(cfg)
		return false
	}
	return runSetup(ctx, out, opts, cfg)
}

// runSetup is Setup with the executable and the client filled in.
func runSetup(ctx context.Context, out io.Writer, opts Options, cfg *store.Config) bool {
	exe, err := executable()
	if err != nil {
		exe = "devlets"
	}
	client := &mailbox.Client{Base: apiFor(opts, cfg), Version: Version}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	t := opts.term(out)
	bo, notes := backgroundOptions(sctx, t)
	err = background.SetupWith(sctx, out, cfg, exe, client, bo)
	if err != nil {
		*notes = append(*notes, err.Error())
	}
	reportBackground(t, cfg, *notes)
	return err == nil
}

// backgroundOptions are Setup's options for t. In the rich look Setup's
// messages are gathered in notes, to print under the Background row.
func backgroundOptions(ctx context.Context, t *ui.Term) (background.Options, *[]string) {
	notes := &[]string{}
	bo := background.Options{}
	if t.Rich {
		bo.Spin = func(msg string, work func()) { t.Spin(ctx, msg, work) }
		bo.Note = func(msg string) { *notes = append(*notes, msg) }
	}
	return bo, notes
}

// reportBackground prints the Background row for a Setup that ran (only in
// the rich look), then the notes under it. The row is a tick only when the
// 15-minute timer is on: the reply hook alone does not reach the other tools.
func reportBackground(t *ui.Term, cfg *store.Config, notes []string) {
	if t.Rich {
		if cfg.Background.Timer {
			t.OK("Background", "on · every 15 minutes")
		} else {
			t.FailRow("Background", "the 15-minute check didn't start")
		}
	}
	for _, n := range notes {
		t.Under(n)
	}
}

// Setup is `devlets setup`: turn the background checks on for this link.
// in nil means there is no terminal, and then only --yes may go ahead.
func Setup(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	cfg, err := store.LoadConfig()
	if errors.Is(err, store.ErrNotLinked) {
		fmt.Fprintln(out, "Not linked. Run devlets link.")
		return ErrReported
	}
	if err != nil {
		return fmt.Errorf("cannot read the saved link: %w", err)
	}
	if in == nil {
		if !opts.Yes {
			return ErrNoTerminal
		}
		in = strings.NewReader("")
	}
	opts.term(out).Banner(Version, "Your AI limits,", "on your phone.")
	on, err := askBackground(bufio.NewReader(in), out, opts)
	if err != nil {
		fmt.Fprintln(out, msgCancelled)
		return nil
	}
	if !on {
		if NeedsOffer(cfg) {
			cfg.Background.Offered = true
			cfg.Background.Declined = true
			_ = store.SaveConfig(cfg)
		}
		fmt.Fprintln(out, msgCancelled)
		return nil
	}
	cfg.Background.Offered = true
	if !runSetup(ctx, out, opts, cfg) {
		return ErrReported
	}
	return nil
}
