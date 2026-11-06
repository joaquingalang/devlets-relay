package link

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
	"github.com/joaquingalang/devlets-relay/internal/crypto"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/mailbox/mailboxtest"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/schedule"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/ui"
)

type env struct {
	srv    *mailboxtest.Server
	claude string // settings.json
	codex  string // config.toml

	mu    sync.Mutex
	sched []string // every command the fake scheduler was asked to run
}

// schedCalls returns the scheduler commands seen so far.
func (e *env) schedCalls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.sched...)
}

// schedSaw counts the scheduler commands containing every word.
func (e *env) schedSaw(words ...string) int {
	n := 0
	for _, c := range e.schedCalls() {
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(c, w)
		}
		if ok {
			n++
		}
	}
	return n
}

// phoneUA is what mailboxtest sends for the requests the test plays as the phone.
const phoneUA = "mailboxtest-phone"

const claudeBefore = `{"statusLine":{"type":"command","command":"old-line"},"theme":"dark"}`
const codexBefore = "notify = [\"old\"]\nmodel = \"x\"\n"

func setup(t *testing.T) *env {
	t.Helper()
	cfgDir, claudeDir, codexDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("DEVLETS_CONFIG_DIR", cfgDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CODEX_HOME", codexDir)
	e := &env{srv: mailboxtest.New(), claude: filepath.Join(claudeDir, "settings.json"), codex: filepath.Join(codexDir, "config.toml")}
	t.Cleanup(e.srv.Close)
	if err := os.WriteFile(e.claude, []byte(claudeBefore), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.codex, []byte(codexBefore), 0o600); err != nil {
		t.Fatal(err)
	}
	oldExe, oldCodex, oldPoll := executable, readCodex, pollEvery
	exeDir := t.TempDir()
	exe := filepath.Join(exeDir, "devlets")
	// the Windows companion is already there, so setup never downloads it
	if err := os.WriteFile(filepath.Join(exeDir, "devletsw.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// nothing real is found or run: no claude, codex or node on any search path
	home := t.TempDir()
	// only a stub claude (which cannot run) is findable, so setup installs the reply hook
	binDir := t.TempDir()
	stub := "claude"
	if runtime.GOOS == "windows" {
		stub += ".exe"
	}
	if err := os.WriteFile(filepath.Join(binDir, stub), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	oldRun, oldRunInput := schedule.Run, schedule.RunInput
	schedule.Run = func(name string, args ...string) ([]byte, error) {
		e.mu.Lock()
		e.sched = append(e.sched, name+" "+strings.Join(args, " "))
		e.mu.Unlock()
		return nil, nil
	}
	schedule.RunInput = func(in []byte, name string, args ...string) ([]byte, error) {
		e.mu.Lock()
		e.sched = append(e.sched, name+" "+strings.Join(args, " ")+" <<"+string(in))
		e.mu.Unlock()
		return nil, nil
	}
	t.Cleanup(func() { schedule.Run, schedule.RunInput = oldRun, oldRunInput })
	executable = func() (string, error) { return exe, nil }
	readCodex = func(ctx context.Context) (contract.Tool, error) {
		return contract.Tool{ReadAt: time.Now().UTC(), Windows: []contract.Window{{ID: "5h", Minutes: 300, UsedPercent: 7, ResetsAt: time.Now().Add(time.Hour).UTC()}}}, nil
	}
	pollEvery = 10 * time.Millisecond
	t.Cleanup(func() { executable, readCodex, pollEvery, waitingHook = oldExe, oldCodex, oldPoll, nil })
	return e
}

func (e *env) opts(yes bool) Options {
	return Options{Yes: yes, Terminal: true, API: e.srv.URL, HelloTimeout: 5 * time.Second,
		Detect: func() (bool, bool) { return true, true }}
}

// phone waits until the CLI has pushed (so its config is final and no longer
// being rewritten; reading it earlier would block Windows renames), then posts
// a hello as the phone would.
func (e *env) phone(name string) {
	// the hello goes out once the CLI is waiting for it, so its config is
	// final (setup rewrites it after the push) and no longer being written
	ready := make(chan struct{})
	var once sync.Once
	waitingHook = func() { once.Do(func() { close(ready) }) }
	go func() {
		select {
		case <-ready:
		case <-time.After(10 * time.Second):
			return
		}
		if cfg, err := store.LoadConfig(); err == nil {
			e.hello(cfg, name)
		}
	}()
}

func (e *env) hello(cfg *store.Config, name string) {
	key, _ := crypto.UnB64(cfg.Key)
	pt, _ := json.Marshal(map[string]string{"phone": name})
	envl, _ := crypto.Seal(key, cfg.BoxID, crypto.Version, pt)
	e.srv.PhoneHello(cfg.BoxID, crypto.ReadToken(key), envl)
}

// lateHello posts another hello after the CLI has started waiting.
func (e *env) lateHello(name string) {
	go func() {
		time.Sleep(150 * time.Millisecond)
		if cfg, err := store.LoadConfig(); err == nil {
			e.hello(cfg, name)
		}
	}()
}

func (e *env) puts() []mailboxtest.RecordedRequest {
	var out []mailboxtest.RecordedRequest
	for _, r := range e.srv.Requests() {
		if r.Method == "PUT" {
			out = append(out, r)
		}
	}
	return out
}

func (e *env) deleted(boxID string) bool {
	for _, r := range e.srv.Requests() {
		if r.Method == "DELETE" && strings.HasSuffix(r.Path, boxID) {
			return true
		}
	}
	return false
}

func decryptPut(t *testing.T, r mailboxtest.RecordedRequest) contract.Reading {
	t.Helper()
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	var envl crypto.Envelope
	if err := json.Unmarshal(r.Body, &envl); err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.UnB64(cfg.Key)
	pt, err := crypto.Open(key, cfg.BoxID, envl)
	if err != nil {
		t.Fatal(err)
	}
	var rd contract.Reading
	if err := json.Unmarshal(pt, &rd); err != nil {
		t.Fatal(err)
	}
	return rd
}

func linkOnce(t *testing.T, e *env) *store.Config {
	t.Helper()
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\nn\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestLinkFlow(t *testing.T) {
	e := setup(t)
	oldRV := push.RelayVersion
	push.RelayVersion = "9.9.9"
	t.Cleanup(func() { push.RelayVersion = oldRV })
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\nn\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	s := out.String()
	t.Log("\n" + s)
	if !strings.Contains(s, "Send your Claude usage to your phone?\n  This adds Devlets to your Claude Code status line. Your current status line keeps working. [Y/n]") ||
		!strings.Contains(s, "Send your Codex usage to your phone?\n  This runs Devlets after each Codex reply. [Y/n]") {
		t.Errorf("questions missing:\n%s", s)
	}
	if !strings.Contains(s, "Keep your phone current in the background?\n  Claude Code and Codex update your phone right after each reply.") ||
		!strings.Contains(s, "Codex on GitHub and in the cloud. Turn this on? [Y/n]") {
		t.Errorf("background question missing:\n%s", s)
	}
	if !strings.Contains(s, "or open it with your phone's camera\n") || strings.Contains(s, "camera:") {
		t.Errorf("camera line missing")
	}
	if !strings.Contains(s, "Scan this code in the Devlets app (when adding a meter: Next: scan the code; otherwise Settings → Computers → Link a computer), then tap Scan code.\n") {
		t.Errorf("scan line missing:\n%s", s)
	}
	if !strings.Contains(s, "Codex: 93% left") || !strings.Contains(s, "\nWaiting for your phone...\n") {
		t.Errorf("meter line or waiting line missing:\n%s", s)
	}
	if strings.Contains(s, "\x1b") {
		t.Error("plain output has an escape")
	}
	if !strings.HasSuffix(strings.TrimSpace(s), "✓ Linked to Pixel 8") {
		t.Errorf("output must end with the success line:\n%s", s)
	}
	puts := e.puts()
	if len(puts) != 1 {
		t.Fatalf("want exactly one push, got %d", len(puts))
	}
	rd := decryptPut(t, puts[0])
	if strings.Join(rd.Hooked, ",") != "claude,codex" {
		t.Errorf("hooked = %v", rd.Hooked)
	}
	if rd.RelayVersion != "9.9.9" {
		t.Errorf("the first reading is not stamped: %q", rd.RelayVersion)
	}
	if st, _ := store.LoadState(); st.LastPush.Reading.RelayVersion != "9.9.9" {
		t.Errorf("LastPush.Reading is not stamped: %q", st.LastPush.Reading.RelayVersion)
	}
	if _, ok := rd.Tools["codex"]; !ok || rd.Computer == "" {
		t.Errorf("reading lacks codex tool or computer: %+v", rd)
	}
	// the one push came before the first hello poll, so before the QR
	reqs := e.srv.Requests()
	putAt, pollAt := -1, -1
	for i, r := range reqs {
		if r.Method == "PUT" && putAt < 0 {
			putAt = i
		}
		if r.Method == "GET" && strings.HasSuffix(r.Path, "/hello") && pollAt < 0 {
			pollAt = i
		}
	}
	if putAt < 0 || pollAt < putAt {
		t.Errorf("push must come before waiting for the hello: put=%d poll=%d", putAt, pollAt)
	}
	if strings.Index(s, "Linked") < strings.Index(s, "camera") {
		t.Errorf("QR must be printed before the success line")
	}
	cfg, err := store.LoadConfig()
	if err != nil || !cfg.Claude.Hooked || !cfg.Codex.Hooked || cfg.Claude.Previous == nil || cfg.Codex.Previous == nil {
		t.Errorf("config not saved with hooks: %+v %v", cfg, err)
	}
	if b, _ := os.ReadFile(e.claude); !strings.Contains(string(b), "claude-statusline") {
		t.Errorf("claude not hooked: %s", b)
	}
	if st, _ := store.LoadState(); st.LastPush.At.IsZero() || st.Reading.Tools["codex"].Windows == nil {
		t.Errorf("state not saved after the push: %+v", st)
	}
}

func TestLinkAnswers(t *testing.T) {
	e := setup(t)
	e.phone("P")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("n\n\n"), &out, e.opts(false)); err != nil {
		t.Fatal(err)
	}
	cfg, _ := store.LoadConfig()
	if cfg.Claude.Hooked || !cfg.Codex.Hooked {
		t.Errorf("n then empty: want claude off, codex on: %+v", cfg)
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude settings changed on a no")
	}
}

func TestLinkFlags(t *testing.T) {
	e := setup(t)
	e.phone("P")
	o := e.opts(true)
	o.NoCodex = true
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, o); err != nil {
		t.Fatal(err)
	}
	cfg, _ := store.LoadConfig()
	if !cfg.Claude.Hooked || cfg.Codex.Hooked {
		t.Errorf("--yes --no-codex: %+v", cfg)
	}
	if strings.Contains(out.String(), "Send your Codex usage") {
		t.Errorf("must not ask about a skipped tool")
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex config touched")
	}
}

func TestLinkURL(t *testing.T) {
	key := bytes.Repeat([]byte{0xfb, 0x01, 0x7f}, 11)[:32]
	u := URL("b_abc123", key)
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.Host != "getdevlets.com" || p.Path != "/l" {
		t.Fatalf("bad url %q", u)
	}
	frag, err := url.ParseQuery(p.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	if frag.Get("b") != "b_abc123" {
		t.Errorf("box id: %q", frag.Get("b"))
	}
	got, err := crypto.UnB64(frag.Get("k"))
	if err != nil || !bytes.Equal(got, key) {
		t.Errorf("key did not round-trip")
	}
	if strings.HasSuffix(frag.Get("k"), "=") {
		t.Errorf("key must be unpadded")
	}
}

func TestRelinkShowCodeAgain(t *testing.T) {
	e := setup(t)
	first := linkOnce(t, e)
	e.lateHello("Galaxy S24")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("1\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	second, _ := store.LoadConfig()
	if second.BoxID != first.BoxID || second.Key != first.Key {
		t.Errorf("show again must keep the box and key")
	}
	if !strings.HasSuffix(strings.TrimSpace(out.String()), "✓ Linked to Galaxy S24") {
		t.Errorf("should wait for the NEW hello:\n%s", out.String())
	}
	if len(e.puts()) != 1 {
		t.Errorf("show again must not push, got %d", len(e.puts()))
	}
}

func TestRelinkYesShowsCodeAgain(t *testing.T) {
	e := setup(t)
	first := linkOnce(t, e)
	e.lateHello("Tablet")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, e.opts(true)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if second, _ := store.LoadConfig(); second.BoxID != first.BoxID {
		t.Errorf("--yes must show the code again")
	}
}

func TestRelinkCancel(t *testing.T) {
	e := setup(t)
	first := linkOnce(t, e)
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("3\n"), &out, e.opts(false)); err != nil {
		t.Fatal(err)
	}
	if second, _ := store.LoadConfig(); second.BoxID != first.BoxID || e.deleted(first.BoxID) {
		t.Errorf("cancel must change nothing")
	}
}

func TestRelinkStartOver(t *testing.T) {
	e := setup(t)
	first := linkOnce(t, e)
	var out bytes.Buffer
	// "2" = start over, then the two tool questions. The phone helper reads the
	// config, so it must see the NEW key: post the hello once the box id changes.
	e.phone("New Phone")
	if err := Run(context.Background(), strings.NewReader("2\ny\ny\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	second, err := store.LoadConfig()
	if err != nil || second.BoxID == first.BoxID || second.Key == first.Key {
		t.Fatalf("want a new box and key, got %v / %v", second, err)
	}
	if !e.deleted(first.BoxID) {
		t.Errorf("old box was not DELETEd")
	}
	if second.Claude.Previous == nil || !strings.Contains(*second.Claude.Previous, "old-line") {
		t.Errorf("never hook twice: previous must stay the user's own line: %v", second.Claude.Previous)
	}
	if second.Codex.Previous == nil || !strings.Contains(*second.Codex.Previous, "old") {
		t.Errorf("codex previous lost: %v", second.Codex.Previous)
	}
	if !strings.HasSuffix(strings.TrimSpace(out.String()), "✓ Linked to New Phone") {
		t.Errorf("output: %s", out.String())
	}
}

func TestUnlinkRestoresAndDeletes(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{API: e.srv.URL}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Unlinked. Your Claude Code and Codex settings are back as they were.") {
		t.Errorf("output: %s", out.String())
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude not restored: %s", b)
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex not restored: %s", b)
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config should be gone: %v", err)
	}
	if !e.deleted(cfg.BoxID) {
		t.Errorf("box not deleted")
	}
}

func TestUnlinkKeepsConfigWhenRestoreFails(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	if err := os.WriteFile(e.claude, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{API: e.srv.URL}); err == nil {
		t.Fatal("want an error when settings cannot be restored")
	}
	if !strings.Contains(out.String(), e.claude) {
		t.Errorf("message must name the file: %s", out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatalf("config must be kept: %v", err)
	}
	if !cfg.Claude.Hooked {
		t.Errorf("claude is still hooked and must say so")
	}
	if cfg.Codex.Hooked {
		t.Errorf("codex was restored; hooked must be false")
	}
	if strings.Contains(out.String(), "Unlinked.") {
		t.Errorf("must not claim success")
	}
}

func TestStatusNotLinked(t *testing.T) {
	setup(t)
	var out bytes.Buffer
	if err := Status(&out, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "Not linked. Run devlets link." {
		t.Errorf("got %q", out.String())
	}
}

func TestStatusLinked(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	st, _ := store.LoadState()
	now := time.Now().UTC()
	st.Reading.Tools = map[string]contract.Tool{"codex": {ReadAt: now.Add(-5 * time.Minute)}}
	st.LastPush = store.Pushed{At: now.Add(-2 * time.Minute)}
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	called := false
	oldHook := AfterStatus
	AfterStatus = func(io.Writer) { called = true }
	defer func() { AfterStatus = oldHook }()
	var out bytes.Buffer
	if err := Status(&out, now, nil); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	t.Log("\n" + s)
	for _, want := range []string{cfg.Computer, cfg.BoxID[len(cfg.BoxID)-4:], "Claude Code", "Codex", "hooked", "5 min ago", "2 min ago"} {
		if !strings.Contains(s, want) {
			t.Errorf("status lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, cfg.BoxID) || strings.Contains(s, cfg.Key) || strings.Contains(s, cfg.WriteToken) {
		t.Errorf("status leaks secrets:\n%s", s)
	}
	if !called {
		t.Errorf("AfterStatus hook not called")
	}
}

func TestKeyNeverSent(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	key, _ := crypto.UnB64(cfg.Key)
	readToken := crypto.ReadToken(key)
	rtRaw, _ := crypto.UnB64(readToken)

	st, _ := store.LoadState()
	client := &mailbox.Client{Base: e.srv.URL, Version: "test"}
	push.Log = io.Discard
	if err := push.Run(context.Background(), cfg, st, client, push.Probes{}, push.Timer, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := Unlink(context.Background(), io.Discard, Options{API: e.srv.URL}); err != nil {
		t.Fatal(err)
	}
	needles := map[string][]byte{
		"key raw": key, "key b64url": []byte(crypto.B64(key)), "key b64": []byte(base64.StdEncoding.EncodeToString(key)),
		"key hex":    []byte(hex.EncodeToString(key)),
		"read token": []byte(readToken), "read token raw": rtRaw,
		"read token b64": []byte(base64.StdEncoding.EncodeToString(rtRaw)),
		"read token hex": []byte(hex.EncodeToString(rtRaw)),
	}
	n := 0
	for _, r := range e.srv.Requests() {
		if r.Header.Get("User-Agent") == phoneUA {
			continue // the test phone's own calls, marked explicitly by mailboxtest
		}
		n++
		var all bytes.Buffer
		all.WriteString(r.Method + " " + r.Path + "\n")
		for k, vs := range r.Header {
			for _, v := range vs {
				all.WriteString(k + ": " + v + "\n")
			}
		}
		all.Write(r.Body)
		for name, nd := range needles {
			if bytes.Contains(all.Bytes(), nd) {
				t.Errorf("%s %s leaks %s", r.Method, r.Path, name)
			}
		}
	}
	if n < 5 { // create, put, hello poll, put (push), delete
		t.Errorf("only %d CLI requests recorded", n)
	}
}

func TestLinkPrintsNoPlainKey(t *testing.T) {
	e := setup(t)
	e.phone("P")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, e.opts(false)); err != nil {
		t.Fatal(err)
	}
	cfg, _ := store.LoadConfig()
	key, _ := crypto.UnB64(cfg.Key)
	for name, secret := range map[string]string{"key": crypto.B64(key), "read token": crypto.ReadToken(key), "write token": cfg.WriteToken, "box id": cfg.BoxID} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("link output contains the %s", name)
		}
	}
}

func posts(e *env) int {
	n := 0
	for _, r := range e.srv.Requests() {
		if r.Method == "POST" {
			n++
		}
	}
	return n
}

func TestLinkNothingToLink(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    func(*env) Options
		in   string
		want string
		not  string
	}{
		{"none detected", func(e *env) Options {
			o := e.opts(false)
			o.Detect = func() (bool, bool) { return false, false }
			return o
		}, "", msgNoTools, ""},
		{"both declined", func(e *env) Options { return e.opts(false) }, "n\nn\n", "Nothing to link.", msgNoTools},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			codexRead := false
			readCodex = func(ctx context.Context) (contract.Tool, error) { codexRead = true; return contract.Tool{}, nil }
			var out bytes.Buffer
			err := Run(context.Background(), strings.NewReader(tc.in), &out, tc.o(e))
			if !errors.Is(err, ErrReported) {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output: %s", out.String())
			}
			if tc.not != "" && strings.Contains(out.String(), tc.not) {
				t.Errorf("must not say %q: %s", tc.not, out.String())
			}
			if posts(e) != 0 || codexRead {
				t.Errorf("must not read Codex or create a box (posts=%d, read=%v)", posts(e), codexRead)
			}
			if _, err := store.LoadConfig(); err != store.ErrNotLinked {
				t.Errorf("no config expected")
			}
		})
	}
}

func TestLinkBothHooksFailDeletesBox(t *testing.T) {
	e := setup(t)
	if err := os.WriteFile(e.claude, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.codex); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.codex, 0o700); err != nil { // reading a directory as config.toml fails
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, e.opts(false))
	if !errors.Is(err, ErrReported) || !strings.Contains(out.String(), msgNothingToLink) {
		t.Fatalf("err=%v out=%s", err, out.String())
	}
	if posts(e) != 1 {
		t.Fatalf("want one box created, got %d", posts(e))
	}
	deleted := false
	for _, r := range e.srv.Requests() {
		if r.Method == "DELETE" {
			deleted = true
		}
	}
	if !deleted || len(e.puts()) != 0 {
		t.Errorf("box must be deleted and nothing pushed (deleted=%v puts=%d)", deleted, len(e.puts()))
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config must be gone")
	}
}

func TestLinkHelloTimeoutKeepsLink(t *testing.T) {
	e := setup(t)
	o := e.opts(false)
	o.HelloTimeout = 150 * time.Millisecond
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, o)
	if !errors.Is(err, ErrReported) {
		t.Fatalf("err = %v", err)
	}
	if !strings.HasSuffix(strings.TrimSpace(out.String()), "Run devlets link again within 7 days to show the code.") {
		t.Errorf("output: %s", out.String())
	}
	if _, err := store.LoadConfig(); err != nil {
		t.Errorf("link must stay: %v", err)
	}
}

func TestLinkCtrlCSaysSameLine(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	waitingHook = cancel
	defer func() { waitingHook = nil }()
	var out bytes.Buffer
	err := Run(ctx, strings.NewReader("y\ny\n"), &out, e.opts(false))
	if !errors.Is(err, ErrReported) || !strings.Contains(out.String(), "Run devlets link again within 7 days to show the code.") || strings.Contains(out.String(), "canceled") {
		t.Errorf("err=%v out=%s", err, out.String())
	}
}

func TestShowAgainOnRemovedBox(t *testing.T) {
	e := setup(t)
	first := linkOnce(t, e)
	e.srv.DeleteBox(first.BoxID)
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("1\n"), &out, e.opts(false))
	if !errors.Is(err, ErrReported) || !strings.Contains(out.String(), "This link was removed from the phone. Run devlets link to set it up again.") {
		t.Fatalf("err=%v out=%s", err, out.String())
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("files must be removed (BR12)")
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude not restored: %s", b)
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex not restored: %s", b)
	}
}

func TestUnlinkKeepsConfigWhenCodexRestoreFails(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	if err := os.Remove(e.codex); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.codex, 0o700); err != nil { // a directory cannot be read as config.toml
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{API: e.srv.URL}); err == nil {
		t.Fatal("want an error when the Codex config cannot be restored")
	}
	if !strings.Contains(out.String(), e.codex) {
		t.Errorf("message must name the full path %s: %s", e.codex, out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil || !cfg.Codex.Hooked || cfg.Claude.Hooked {
		t.Errorf("config must be kept with only codex still hooked: %+v %v", cfg, err)
	}
}

func TestUnlinkLeavesChangedStatusLine(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	theirs := `{"statusLine":{"type":"command","command":"their-new-line"},"theme":"dark"}`
	if err := os.WriteFile(e.claude, []byte(theirs), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if b, _ := os.ReadFile(e.claude); string(b) != theirs {
		t.Errorf("user's status line overwritten: %s", b)
	}
	if !strings.Contains(out.String(), "Your Claude Code status line was changed after linking, so Devlets left it as it is.") {
		t.Errorf("must say so: %s", out.String())
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex not restored: %s", b)
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config should be gone: %v", err)
	}
}

func TestUnlinkUsesSavedAPIBase(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{API: "http://127.0.0.1:1"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !e.deleted(cfg.BoxID) {
		t.Errorf("box not deleted at the saved API base")
	}
}

func TestLinkNeedsATerminal(t *testing.T) {
	e := setup(t)
	o := e.opts(false)
	o.Terminal = false
	var out bytes.Buffer
	if err := Run(context.Background(), nil, &out, o); !errors.Is(err, ErrNoTerminal) {
		t.Fatalf("err = %v", err)
	}
	if ErrNoTerminal.Error() != "devlets link needs a terminal to ask before changing your settings. Run it in a terminal, or pass --yes." {
		t.Errorf("message: %q", ErrNoTerminal.Error())
	}
	if len(e.srv.Requests()) != 0 {
		t.Errorf("contacted the server without consent")
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config written")
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude settings touched")
	}
}

func TestLinkYesWithoutTerminal(t *testing.T) {
	e := setup(t)
	e.phone("P")
	o := e.opts(true)
	o.Terminal = false
	var out bytes.Buffer
	if err := Run(context.Background(), nil, &out, o); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if cfg, _ := store.LoadConfig(); cfg == nil || !cfg.Claude.Hooked || !cfg.Codex.Hooked {
		t.Errorf("--yes must link both: %+v", cfg)
	}
}

func TestEmptyAnswerIsYesOnlyFromATerminal(t *testing.T) {
	e := setup(t)
	o := e.opts(false)
	o.Terminal = false
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("\n\n"), &out, o)
	if !errors.Is(err, ErrReported) || !strings.Contains(out.String(), msgNothingToLink) {
		t.Fatalf("empty answers from a non-terminal must be no: %v\n%s", err, out.String())
	}
	if posts(e) != 0 {
		t.Errorf("box created")
	}
}

func TestUnlinkDespiteHeldPushLog(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	lf, err := os.OpenFile(filepath.Join(os.Getenv("DEVLETS_CONFIG_DIR"), "push.log"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{}); err != nil {
		t.Fatalf("unlink failed over a held push.log: %v\n%s", err, out.String())
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config should be gone: %v", err)
	}
}

// afterFirstPut runs fn in the background once the CLI has pushed its reading.
func (e *env) afterFirstPut(fn func(cfg *store.Config, key []byte, put mailboxtest.RecordedRequest)) {
	n0 := len(e.puts())
	go func() {
		for i := 0; i < 1000; i++ {
			if p := e.puts(); len(p) > n0 {
				if cfg, err := store.LoadConfig(); err == nil {
					key, _ := crypto.UnB64(cfg.Key)
					fn(cfg, key, p[0])
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func TestReflectedReadingIsNotAHello(t *testing.T) {
	e := setup(t)
	// a malicious server answers GET .../hello with the box's own first reading
	e.afterFirstPut(func(cfg *store.Config, key []byte, put mailboxtest.RecordedRequest) {
		var envl crypto.Envelope
		if json.Unmarshal(put.Body, &envl) == nil {
			e.srv.PhoneHello(cfg.BoxID, crypto.ReadToken(key), envl)
		}
	})
	o := e.opts(false)
	o.HelloTimeout = 2 * time.Second
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, o)
	if !errors.Is(err, ErrReported) {
		t.Fatalf("err = %v, want ErrReported\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "✓ Linked") {
		t.Errorf("a reflected reading confirmed the link:\n%s", out.String())
	}
}

func TestEmptyPhoneNameIsIgnored(t *testing.T) {
	e := setup(t)
	e.afterFirstPut(func(cfg *store.Config, key []byte, _ mailboxtest.RecordedRequest) { e.hello(cfg, "") })
	o := e.opts(false)
	o.HelloTimeout = 500 * time.Millisecond
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, o)
	if !errors.Is(err, ErrReported) || strings.Contains(out.String(), "✓ Linked") {
		t.Errorf("err=%v out=%s", err, out.String())
	}
}

func TestTodaysHelloStillLinks(t *testing.T) {
	e := setup(t)
	// sealed exactly as Android 0.2.0 does it: crypto.Seal, today's AAD, {"phone":"SM-S931B"}
	e.phone("SM-S931B")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "✓ Linked to SM-S931B") {
		t.Errorf("output: %s", out.String())
	}
}

func TestLinkPrintsConfirmCode(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	key, _ := crypto.UnB64(cfg.Key)
	c := crypto.ConfirmCode(key)
	want := "Code: " + c[:3] + " " + c[3:] + " (if your phone shows a code, it must match)"
	s := out.String()
	if !strings.Contains(s, want) {
		t.Errorf("missing %q in:\n%s", want, s)
	}
	// The warning is about the QR code (it holds the key), so it sits with the QR, above the confirm code.
	warning := "Don't share or stream the QR code or link: they open your readings."
	if !strings.Contains(s, warning) || strings.Index(s, warning) > strings.Index(s, want) {
		t.Errorf("share warning missing or below the confirm code:\n%s", s)
	}
}

func statusText(t *testing.T, now time.Time) string {
	t.Helper()
	var out bytes.Buffer
	if err := Status(&out, now, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestStatusShowsBackground(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	now := time.Now().UTC()
	set := func(bg store.Background, tick time.Time) {
		cfg.Background = bg
		if err := store.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		st, _ := store.LoadState()
		st.LastTickAt = tick
		if err := store.SaveState(st); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		bg   store.Background
		tick time.Time
		want string
	}{
		{"on with a check", store.Background{Timer: true}, now.Add(-3 * time.Minute), "Background:  on, last check 3 min ago"},
		{"on by the hook only", store.Background{StopHook: true}, now.Add(-time.Hour), "Background:  on (reply hook only)"},
		{"timer, no check", store.Background{Timer: true}, time.Time{}, "Background:  on, no check yet"},
		{"declined", store.Background{Declined: true, Offered: true}, time.Time{}, "Background:  off (declined; run devlets setup to turn it on)"},
		{"off", store.Background{}, time.Time{}, "Background:  off (run devlets setup)"},
	}
	for _, c := range cases {
		set(c.bg, c.tick)
		if s := statusText(t, now); !strings.Contains(s, c.want+"\n") {
			t.Errorf("%s: want %q in:\n%s", c.name, c.want, s)
		}
	}
}

func TestStatusShowsProbesAndProbeOff(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	st, _ := store.LoadState()
	st.ClaudeCheck.Probes = 12
	st.CodexCheck.Probes = 9
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	s := statusText(t, time.Now())
	if !strings.Contains(s, "Probes:      Claude 12, Codex 9\n") {
		t.Errorf("no probes line:\n%s", s)
	}
	if strings.Contains(s, "Claude probe") {
		t.Errorf("probe-off line shown while on:\n%s", s)
	}
	cfg.ClaudeProbeOff = true
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	s = statusText(t, time.Now())
	want := "Claude probe: off, because a check spent tokens. devlets update, or linking again, turns it back on.\n"
	if !strings.Contains(s, want) {
		t.Errorf("want %q in:\n%s", want, s)
	}
}

func TestNoToolsMessageNamesWhatToInstall(t *testing.T) {
	want := "Neither Claude Code nor Codex is installed on this computer.\n" +
		"Install one and sign in once, then run devlets link again:\n" +
		"  Claude Code: https://code.claude.com/docs/en/setup\n" +
		"  Codex: https://developers.openai.com/codex/cli\n"
	if msgNoTools+"\n" != want {
		t.Errorf("msgNoTools = %q", msgNoTools)
	}
}

func TestEveryHookFailingSaysNothingToLinkAndDeletesTheBox(t *testing.T) {
	e := setup(t)
	// settings paths that are directories cannot be read, so both hooks fail
	for _, p := range []string{e.claude, e.codex} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("y\ny\nn\n"), &out, e.opts(false))
	if !errors.Is(err, ErrReported) {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
	s := strings.TrimRight(out.String(), "\n")
	if !strings.HasSuffix(s, "Nothing to link.") || strings.Contains(s, msgNoTools) {
		t.Errorf("output:\n%s", out.String())
	}
	if !strings.Contains(s, "Skipping Claude Code.") {
		t.Errorf("specific failure line missing:\n%s", s)
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config must be removed")
	}
}

func TestStatusExplainsOldClaudeCode(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	cfg.Claude.Hooked = true
	cfg.ClaudePath = "claude-fake"
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := claudeVersion
	defer func() { claudeVersion = old }()
	ver, ok := "2.1.200", true
	calls := 0
	claudeVersion = func(context.Context, string) (string, bool) { calls++; return ver, ok }

	want := "Claude Code 2.1.200 is older than 2.1.316, so the background check cannot read its limits. Run claude update."
	if s := statusText(t, time.Now()); !strings.Contains(s, want+"\n") {
		t.Errorf("old Claude: want %q in:\n%s", want, s)
	}
	ver = "2.1.316"
	if s := statusText(t, time.Now()); strings.Contains(s, "older than") {
		t.Errorf("supported Claude must add no line:\n%s", s)
	}
	ok = false // cannot tell the version: say nothing
	ver = "2.1.200"
	if s := statusText(t, time.Now()); strings.Contains(s, "older than") {
		t.Errorf("unknown version must add no line:\n%s", s)
	}
	// With a reading there is nothing to explain, so claude is not even run.
	ok = true
	st, _ := store.LoadState()
	st.Reading.Tools = map[string]contract.Tool{"claude": {ReadAt: time.Now().UTC()}}
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if s := statusText(t, time.Now()); strings.Contains(s, "older than") || calls != 0 {
		t.Errorf("a reading means no note and no probe of the version (calls %d):\n%s", calls, s)
	}
}

// bytesKeys fakes the raw key reader with fixed key presses.
func bytesKeys(s string) func() (ui.Keys, func(), error) {
	return func() (ui.Keys, func(), error) { return ui.BytesKeys([]byte(s)), func() {}, nil }
}

func richOpts(e *env, keys string) Options {
	o := e.opts(false)
	o.UI = &ui.Term{Rich: true, Width: 100, Sleep: func(time.Duration) {}}
	o.Keys = bytesKeys(keys)
	return o
}

func TestRichLinkChecklist(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, richOpts(e, " \r\x1b[C\r")); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{"What should Devlets send to your phone?", "Only Claude Code and Codex replies will update your phone."} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Claude.Hooked || cfg.Codex.Hooked || cfg.Background.Timer {
		t.Errorf("claude=%v codex=%v timer=%v", cfg.Claude.Hooked, cfg.Codex.Hooked, cfg.Background.Timer)
	}
}

// Both boxes start unticked: Enter straight away changes nothing and links
// nothing.
func TestRichChecklistStartsUnticked(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	before, _ := os.ReadFile(e.claude)
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader(""), &out, richOpts(e, "\r"))
	s := richStrip(out.String())
	if !errors.Is(err, ErrReported) || !strings.Contains(s, "Nothing to link.") {
		t.Fatalf("Run: %v\n%s", err, s)
	}
	if !strings.Contains(s, "[ ] Claude Code") || !strings.Contains(s, "[ ] Codex") {
		t.Errorf("boxes not drawn unticked:\n%s", s)
	}
	if _, err := store.LoadConfig(); !errors.Is(err, store.ErrNotLinked) {
		t.Errorf("a link was saved: %v", err)
	}
	if after, _ := os.ReadFile(e.claude); string(after) != string(before) {
		t.Error("claude settings changed")
	}
}

func TestChecklistGreysMissingTool(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	o := richOpts(e, " \r\r")
	o.Detect = func() (bool, bool) { return true, false }
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, o); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	cfg, _ := store.LoadConfig()
	if cfg == nil || !cfg.Claude.Hooked || cfg.Codex.Hooked {
		t.Errorf("config = %+v", cfg)
	}
	found := false
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.Contains(l, "Codex") && strings.Contains(l, "not installed") {
			found = true
		}
	}
	if !found {
		t.Errorf("no Codex row marked not installed:\n%s", out.String())
	}
}

func TestRichNoToolsBoxed(t *testing.T) {
	e := setup(t)
	o := richOpts(e, "")
	o.Detect = func() (bool, bool) { return false, false }
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader(""), &out, o)
	if !errors.Is(err, ErrReported) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "╭") || !strings.Contains(out.String(), "Neither Claude Code nor Codex is installed") {
		t.Errorf("no box:\n%s", out.String())
	}
	for _, r := range e.srv.Requests() {
		if r.Method == "POST" {
			t.Errorf("a box was created: %+v", r)
		}
	}
}

func TestRichCancelChangesNothing(t *testing.T) {
	e := setup(t)
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, richOpts(e, "\x1b")); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Cancelled. Nothing changed.") {
		t.Errorf("no cancel line:\n%s", out.String())
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude changed: %s", b)
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex changed: %s", b)
	}
	if _, err := store.LoadConfig(); !errors.Is(err, store.ErrNotLinked) {
		t.Errorf("config saved: %v", err)
	}
}

func TestRichRelinkChoose(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	before, _ := os.ReadFile(e.claude)
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, richOpts(e, "\x1b[B\x1b[B\r")); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Cancelled. Nothing changed.") {
		t.Errorf("no cancel line:\n%s", out.String())
	}
	if after, _ := os.ReadFile(e.claude); string(after) != string(before) {
		t.Error("claude settings changed")
	}
	if _, err := store.LoadConfig(); err != nil {
		t.Errorf("link gone: %v", err)
	}
}

func TestKeysOpenFailFallsBack(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	o := richOpts(e, "")
	o.Keys = func() (ui.Keys, func(), error) { return nil, nil, errors.New("no console") }
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\nn\n"), &out, o); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil || !cfg.Claude.Hooked || !cfg.Codex.Hooked {
		t.Errorf("not linked as in TestLinkFlow: %+v %v", cfg, err)
	}
}

// richRun links in the rich look at this width and returns the output with
// escape sequences stripped.
func richRun(t *testing.T, e *env, width int, keys string, mod func(*Options)) string {
	t.Helper()
	o := richOpts(e, keys)
	o.UI.Width = width
	if mod != nil {
		mod(&o)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, o); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	return richStrip(out.String())
}

var richEsc = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// richStrip drops escape sequences and keeps, on a line a spinner redrew with
// carriage returns, only what was left showing.
func richStrip(s string) string {
	lines := strings.Split(richEsc.ReplaceAllString(s, ""), "\n")
	for i, l := range lines {
		parts := strings.Split(l, "\r")
		lines[i] = ""
		for _, p := range parts {
			if strings.TrimSpace(p) != "" {
				lines[i] = p
			}
		}
	}
	return strings.Join(lines, "\n")
}

func TestRichLinkScreens(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	s := richRun(t, e, 120, " \x1b[B \r\r", nil)
	for _, want := range []string{"✓ Codex", "First reading", "Adding a meter?", "Settings → Computers →",
		"Then tap Scan code.", "Or use your phone's camera.", "it must match if your phone shows one",
		"Waiting for your phone…", "Ctrl-C stops waiting; the link stays"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	inBox := false
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "Linked to Pixel 8") && strings.Contains(l, "│") {
			inBox = true
		}
	}
	if !inBox {
		t.Errorf("no success panel:\n%s", s)
	}
	for _, want := range []string{"every 15 minutes", "devlets status", "devlets unlink"} {
		if !strings.Contains(s, want) {
			t.Errorf("panel lacks %q", want)
		}
	}
}

// A 15-minute timer that cannot be installed is a ✗ Background row with the
// reason indented under it, not a loose line among the hook rows and a ✓.
func TestRichBackgroundFailureSitsUnderItsRow(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	schedule.Run = func(name string, args ...string) ([]byte, error) {
		return []byte("denied"), errors.New("exit status 1")
	}
	s := richRun(t, e, 120, " \x1b[B \r\r", nil)
	if strings.Contains(s, "on · every 15 minutes") {
		t.Errorf("claims the timer is on:\n%s", s)
	}
	lines := strings.Split(s, "\n")
	row := -1
	for i, l := range lines {
		if strings.Contains(l, "✗ Background") {
			row = i
		}
	}
	if row < 0 || row+1 >= len(lines) {
		t.Fatalf("no ✗ Background row:\n%s", s)
	}
	note := lines[row+1]
	if !strings.HasPrefix(note, strings.Repeat(" ", 18)) || strings.TrimSpace(note) == "" {
		t.Errorf("reason not indented under the row: %q\n%s", note, s)
	}
	for _, l := range lines[:row] {
		if strings.Contains(l, "timer") || strings.Contains(l, "scheduler") {
			t.Errorf("reason printed above the row: %q", l)
		}
	}
	if !strings.Contains(s, "Background checks are off") {
		t.Errorf("panel should say the checks are off:\n%s", s)
	}
}

func TestQRStacksWhenNarrow(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	s := richRun(t, e, 70, " \x1b[B \r\r", nil)
	lines := strings.Split(s, "\n")
	lastQR, meter, from := -1, -1, -1
	for i, l := range lines {
		if from < 0 && strings.Contains(l, "✓ Hook up") {
			from = i
		}
		if n := len([]rune(l)); from >= 0 && n > 70 {
			t.Errorf("line %d is %d runes wide: %q", i, n, l)
		}
		if strings.ContainsAny(l, "█▀▄") && strings.Contains(l, "│") && !strings.Contains(l, "░") {
			lastQR = i
		}
		if strings.Contains(l, "Adding a meter?") {
			meter = i
		}
	}
	if lastQR < 0 || meter < lastQR {
		t.Errorf("text must come after the last QR row (qr %d, text %d):\n%s", lastQR, meter, s)
	}
}

func TestQRSideBySideWhenWide(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	s := richRun(t, e, 140, " \x1b[B \r\r", nil)
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "Scan this in the Devlets app") && !strings.ContainsAny(l, "█▀▄") {
			t.Errorf("wide terminal should put the text beside the QR:\n%s", s)
		}
	}
}

func TestPhoneNameEscapesStripped(t *testing.T) {
	e := setup(t)
	e.phone("Evil\x1b[2JPhone")
	o := richOpts(e, " \x1b[B \r\r")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, o); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "\x1b[2J") {
		t.Errorf("the phone's escape reached the terminal:\n%q", out.String())
	}
	if !strings.Contains(richStrip(out.String()), "Evil[2JPhone") {
		t.Errorf("name missing:\n%s", richStrip(out.String()))
	}
}

func TestRichBackgroundOffPanel(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	s := richRun(t, e, 120, " \x1b[B \r\x1b[C\r", nil) // switch to Off
	if !strings.Contains(s, "Background checks are off: other tools won't update your phone.") {
		t.Errorf("no off line:\n%s", s)
	}
	if strings.Contains(s, "OpenCode, the desktop apps") {
		t.Errorf("claims checks every 15 minutes:\n%s", s)
	}
	if !strings.Contains(s, "waiting for the first reading") {
		t.Errorf("Claude should wait for its first reading:\n%s", s)
	}
}

func TestRichShowAgainSkipsToScan(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	e.lateHello("Pixel 9")
	s := richRun(t, e, 120, "\r", nil)
	if !strings.Contains(s, "Adding a meter?") || strings.Contains(s, "Asking Codex") || !strings.Contains(s, "✓ First reading") {
		t.Errorf("show again goes to the scan step:\n%s", s)
	}
}

func TestLinkPrintsNoPlainKeyRich(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	o := richOpts(e, " \x1b[B \r\r")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(""), &out, o); err != nil {
		t.Fatal(err)
	}
	cfg, _ := store.LoadConfig()
	key, _ := crypto.UnB64(cfg.Key)
	for name, secret := range map[string]string{"key": crypto.B64(key), "read token": crypto.ReadToken(key), "write token": cfg.WriteToken, "box id": cfg.BoxID} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("link output contains the %s", name)
		}
	}
}

// plainText strips the escape sequences a rich Term wrote.
func plainText(s string) string {
	return richEsc.ReplaceAllString(s, "")
}

func TestRichStatus(t *testing.T) {
	e := setup(t)
	linkOnce(t, e)
	st, _ := store.LoadState()
	now := time.Now().UTC()
	st.Reading.Tools = map[string]contract.Tool{"codex": {ReadAt: now.Add(-4 * time.Minute), Windows: []contract.Window{{Minutes: 300, UsedPercent: 1, ResetsAt: now.Add(time.Hour)}}}}
	st.LastPush = store.Pushed{At: now.Add(-4 * time.Minute)}
	if err := store.SaveState(st); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	term := &ui.Term{Out: &out, Rich: true, Width: 80, Sleep: func(time.Duration) {}}
	Version = "9.9.9"
	if err := Status(&out, now, term); err != nil {
		t.Fatal(err)
	}
	s := plainText(out.String())
	t.Log("\n" + s)
	for _, want := range []string{"DEVLETS RELAY · v9.9.9", "Claude", "% left", "read 4 min ago", "Hooks", "✓ Codex", "Background", "Phone", "last push 4 min ago"} {
		if !strings.Contains(s, want) {
			t.Errorf("rich status lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "Probes:") {
		t.Errorf("Probes line only when the probe is off:\n%s", s)
	}
}

func TestRichUnlink(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	var out bytes.Buffer
	o := Options{API: e.srv.URL, UI: &ui.Term{Rich: true, Width: 80, Sleep: func(time.Duration) {}}}
	if err := Unlink(context.Background(), &out, o); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := plainText(out.String())
	if !strings.Contains(s, "✓ Unlinked") || !strings.Contains(s, "your Claude Code and Codex settings are back as they were") {
		t.Errorf("output: %s", s)
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude not restored: %s", b)
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex not restored: %s", b)
	}
	if _, err := store.LoadConfig(); err != store.ErrNotLinked {
		t.Errorf("config should be gone: %v", err)
	}
	if !e.deleted(cfg.BoxID) {
		t.Errorf("box not deleted")
	}
}

func TestQRIntactAtNarrowWidth(t *testing.T) {
	count := func(w int) (n int, s string) {
		e := setup(t)
		e.phone("Pixel 8")
		s = richRun(t, e, w, " \x1b[B \r\r", nil)
		for _, l := range strings.Split(s, "\n") {
			if tl := strings.Trim(l, " │"); len([]rune(tl)) >= 40 && strings.Trim(tl, "█▀▄ …") == "" {
				if strings.Contains(l, "…") {
					t.Errorf("width %d: QR row cut: %q", w, l)
				}
				n++
			}
		}
		return
	}
	wide, _ := count(70)
	narrow, s := count(50)
	if narrow == 0 || narrow != wide {
		t.Errorf("QR rows at 50 = %d, at 70 = %d:\n%s", narrow, wide, s)
	}
}

func TestRichNoToolsUnboxedWhenNarrow(t *testing.T) {
	e := setup(t)
	o := richOpts(e, "")
	o.UI.Width = 50
	o.Detect = func() (bool, bool) { return false, false }
	var out bytes.Buffer
	_ = Run(context.Background(), strings.NewReader(""), &out, o)
	s := out.String()
	if strings.Contains(s, "…") || !strings.Contains(s, "https://developers.openai.com/codex/cli") || !strings.Contains(s, "https://code.claude.com/docs/en/setup") {
		t.Errorf("install URLs cut:\n%s", s)
	}
}

func TestUnlinkDeleteSurvivesCtrlC(t *testing.T) {
	e := setup(t)
	cfg := linkOnce(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := Unlink(ctx, &out, Options{API: e.srv.URL}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !e.deleted(cfg.BoxID) || strings.Contains(out.String(), "Could not reach") {
		t.Errorf("box not deleted after cancel: %s", out.String())
	}
}

func TestBackgroundOffRowHasNoTick(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	s := richRun(t, e, 100, " \x1b[B \r\x1b[C\r\r", nil)
	seen := false
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "Background") && strings.Contains(l, "off") {
			seen = true
		}
		if strings.Contains(l, "Background") && strings.Contains(l, "off") && strings.Contains(l, "✓") {
			t.Errorf("tick beside off: %q", l)
		}
	}
	if !seen {
		t.Errorf("no Background off row:\n%s", s)
	}
}
