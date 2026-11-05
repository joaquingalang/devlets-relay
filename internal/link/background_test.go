package link

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/schedule"
	"github.com/joaquingalang/devlets-relay/internal/store"
)

// linkWith links with these answers (Claude, Codex, background).
func linkWith(t *testing.T, e *env, answers string) *store.Config {
	t.Helper()
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(answers), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// removeWord is what the fake scheduler sees when the timer is taken away.
func removeWord() string {
	switch runtime.GOOS {
	case "windows":
		return "/Delete"
	case "darwin":
		return "bootout"
	}
	return "disable"
}

func TestLinkAsksTheBackgroundQuestionAndSetsItUp(t *testing.T) {
	e := setup(t)
	e.phone("Pixel 8")
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader("y\ny\ny\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "Turn this on? [Y/n]") ||
		!strings.Contains(s, "Keep your phone current in the background?") {
		t.Errorf("question missing:\n%s", s)
	}
	if strings.Index(s, "Turn this on?") > strings.Index(s, "Scan this code") {
		t.Error("the question comes before the code")
	}
	if (runtime.GOOS == "darwin") != strings.Contains(s, "macOS will show a \"Background item added\" notice for devlets.") {
		t.Errorf("macOS notice only on macOS:\n%s", s)
	}
	cfg, _ := store.LoadConfig()
	if !cfg.Background.Timer || !cfg.Background.StopHook || cfg.Background.Declined {
		t.Errorf("background %+v", cfg.Background)
	}
	if b, _ := os.ReadFile(e.claude); !strings.Contains(string(b), "claude-stop") {
		t.Errorf("Stop hook missing: %s", b)
	}
	if len(e.schedCalls()) == 0 {
		t.Error("the scheduler was never asked to install")
	}
	if !strings.Contains(s, "Checking your limits once…") {
		t.Errorf("no note before the first check:\n%s", s)
	}
	// RB3: one reading, sent by the first check, not two seconds apart
	if n := len(e.puts()); n != 1 {
		t.Fatalf("want exactly one PUT, got %d", n)
	}
	if st, _ := store.LoadState(); st.LastPush.At.IsZero() {
		t.Error("that PUT must be recorded as the last push")
	}
}

func TestLinkNoToBackgroundIsRemembered(t *testing.T) {
	e := setup(t)
	cfg := linkWith(t, e, "y\ny\nn\n")
	if cfg.Background.Timer || cfg.Background.StopHook || !cfg.Background.Declined {
		t.Errorf("background %+v", cfg.Background)
	}
	if b, _ := os.ReadFile(e.claude); strings.Contains(string(b), "claude-stop") {
		t.Errorf("Stop hook added on a no: %s", b)
	}
	if n := len(e.schedCalls()); n != 0 {
		t.Errorf("scheduler touched on a no: %v", e.schedCalls())
	}
}

func TestUnlinkRemovesBackgroundByteForByte(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\ny\n")
	before := len(e.schedCalls())
	var out bytes.Buffer
	if err := Unlink(context.Background(), &out, Options{API: e.srv.URL}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude settings not as before linking: %s", b)
	}
	if b, _ := os.ReadFile(e.codex); string(b) != codexBefore {
		t.Errorf("codex config not as before linking: %s", b)
	}
	if len(e.schedCalls()) <= before || e.schedSaw(removeWord()) == 0 {
		t.Errorf("the scheduler never saw a remove: %v", e.schedCalls())
	}
	if _, err := store.LoadConfig(); !errors.Is(err, store.ErrNotLinked) {
		t.Errorf("config should be gone: %v", err)
	}
}

func TestStartOverRemovesBackground(t *testing.T) {
	e := setup(t)
	first := linkWith(t, e, "y\ny\ny\n")
	before := len(e.schedCalls())
	e.phone("New Phone")
	var out bytes.Buffer
	// start over, then Claude, Codex, and no to the background
	if err := Run(context.Background(), strings.NewReader("2\ny\ny\nn\n"), &out, e.opts(false)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if e.schedSaw(removeWord()) == 0 || len(e.schedCalls()) <= before {
		t.Errorf("the old timer was not removed: %v", e.schedCalls())
	}
	second, _ := store.LoadConfig()
	if second.BoxID == first.BoxID || second.Background.Timer || second.Background.StopHook || !second.Background.Declined {
		t.Errorf("fresh config expected, got %+v", second)
	}
	if b, _ := os.ReadFile(e.claude); strings.Contains(string(b), "claude-stop") {
		t.Errorf("the old Stop hook is still there: %s", b)
	}
}

func TestRemovedFromPhoneRemovesBackground(t *testing.T) {
	e := setup(t)
	first := linkWith(t, e, "y\ny\ny\n")
	e.srv.DeleteBox(first.BoxID)
	var out bytes.Buffer
	err := Run(context.Background(), strings.NewReader("1\n"), &out, e.opts(false))
	if !errors.Is(err, ErrReported) {
		t.Fatalf("err=%v out=%s", err, out.String())
	}
	if e.schedSaw(removeWord()) == 0 {
		t.Errorf("the timer was not removed: %v", e.schedCalls())
	}
	if b, _ := os.ReadFile(e.claude); string(b) != claudeBefore {
		t.Errorf("claude not restored: %s", b)
	}
}

func TestOfferAsksOnceThenRemembersNo(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	// an older link: no answer recorded yet
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	_ = store.SaveConfig(cfg)

	var out bytes.Buffer
	if OfferBackground(context.Background(), bufio.NewReader(strings.NewReader("n\n")), &out, e.opts(false), cfg) {
		t.Fatal("a no must not turn it on")
	}
	if !strings.Contains(out.String(), "Turn this on? [Y/n]") {
		t.Errorf("not asked: %q", out.String())
	}
	cfg, _ = store.LoadConfig()
	if !cfg.Background.Declined {
		t.Fatal("the no was not remembered")
	}
	out.Reset()
	if OfferBackground(context.Background(), bufio.NewReader(strings.NewReader("y\n")), &out, e.opts(false), cfg) || out.Len() != 0 {
		t.Errorf("asked again: %q", out.String())
	}
}

func TestOfferYesSetsItUp(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	_ = store.SaveConfig(cfg)
	var out bytes.Buffer
	if !OfferBackground(context.Background(), bufio.NewReader(strings.NewReader("y\n")), &out, e.opts(false), cfg) {
		t.Fatalf("not turned on: %s", out.String())
	}
	cfg, _ = store.LoadConfig()
	if !cfg.Background.Timer || !cfg.Background.StopHook {
		t.Errorf("%+v", cfg.Background)
	}
}

func TestOfferNeverWithoutTerminal(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	_ = store.SaveConfig(cfg)
	opts := e.opts(false)
	opts.Terminal = false
	var out bytes.Buffer
	if OfferBackground(context.Background(), bufio.NewReader(strings.NewReader("y\n")), &out, opts, cfg) || out.Len() != 0 {
		t.Errorf("asked without a terminal: %q", out.String())
	}
	if got, _ := store.LoadConfig(); got.Background.Declined || got.Background.Timer {
		t.Errorf("nothing may change: %+v", got.Background)
	}
}

func TestSetupCommand(t *testing.T) {
	e := setup(t)
	var out bytes.Buffer
	if err := Setup(context.Background(), strings.NewReader(""), &out, e.opts(true)); !errors.Is(err, ErrReported) || !strings.Contains(out.String(), "Not linked. Run devlets link.") {
		t.Fatalf("not linked: %v %q", err, out.String())
	}
	linkWith(t, e, "y\ny\nn\n")
	out.Reset()
	if err := Setup(context.Background(), nil, &out, e.opts(false)); !errors.Is(err, ErrNoTerminal) {
		t.Errorf("no terminal and no --yes: %v", err)
	}
	if err := Setup(context.Background(), nil, &out, e.opts(true)); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, _ := store.LoadConfig()
	if !cfg.Background.Timer || !cfg.Background.StopHook || cfg.Background.Declined {
		t.Errorf("%+v", cfg.Background)
	}
}

func TestOfferYesThatTurnsNothingOnIsStillOnlyAskedOnce(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	cfg.Claude = store.Hook{} // Codex only
	_ = store.SaveConfig(cfg)
	schedule.Run = func(string, ...string) ([]byte, error) { return nil, schedule.ErrUnavailable }
	schedule.RunInput = func([]byte, string, ...string) ([]byte, error) { return nil, schedule.ErrUnavailable }
	var out bytes.Buffer
	OfferBackground(context.Background(), bufio.NewReader(strings.NewReader("y\n")), &out, e.opts(false), cfg)
	cfg, _ = store.LoadConfig()
	if !cfg.Background.Offered {
		t.Fatalf("a yes must be remembered as asked: %+v", cfg.Background)
	}
	if NeedsOffer(cfg) {
		t.Error("would ask again")
	}
}

// A yes that could only add the reply hook (the companion wasn't pinned yet)
// leaves Offered false, so the question comes back after `devlets update`.
func TestOfferReturnsWhenOnlyTheStopHookIsOn(t *testing.T) {
	cfg := &store.Config{Background: store.Background{StopHook: true}}
	if !NeedsOffer(cfg) {
		t.Error("timer off and never answered: should offer again")
	}
	cfg.Background.Offered = true
	if NeedsOffer(cfg) {
		t.Error("answered: should not offer")
	}
}

func TestSetupNoIsRemembered(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	_ = store.SaveConfig(cfg)
	var out bytes.Buffer
	if err := Setup(context.Background(), strings.NewReader("n\n"), &out, e.opts(false)); err != nil {
		t.Fatal(err)
	}
	cfg, _ = store.LoadConfig()
	if !cfg.Background.Declined || !cfg.Background.Offered || NeedsOffer(cfg) {
		t.Errorf("%+v", cfg.Background)
	}
}

func TestOfferCancelledLeavesCursorShown(t *testing.T) {
	e := setup(t)
	linkWith(t, e, "y\ny\nn\n")
	cfg, _ := store.LoadConfig()
	cfg.Background.Declined, cfg.Background.Offered = false, false
	_ = store.SaveConfig(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		OfferBackground(ctx, bufio.NewReader(strings.NewReader("")), &out, richOpts(e, "\r"), cfg)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("OfferBackground did not return after cancel")
	}
	s := out.String()
	if hide := strings.LastIndex(s, "\x1b[?25l"); hide >= 0 && strings.LastIndex(s, "\x1b[?25h") < hide {
		t.Errorf("cursor left hidden: %q", s)
	}
}
