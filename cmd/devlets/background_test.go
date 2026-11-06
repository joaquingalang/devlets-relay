package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joaquingalang/devlets-relay/internal/crypto"
	"github.com/joaquingalang/devlets-relay/internal/mailbox"
	"github.com/joaquingalang/devlets-relay/internal/mailbox/mailboxtest"
	"github.com/joaquingalang/devlets-relay/internal/push"
	"github.com/joaquingalang/devlets-relay/internal/store"
	"github.com/joaquingalang/devlets-relay/internal/update"
)

// oldLink saves a link made before the background checks existed.
func oldLink(t *testing.T) {
	t.Helper()
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "d"))
	srv := mailboxtest.New()
	t.Cleanup(srv.Close)
	key, _ := crypto.NewKey()
	client := &mailbox.Client{Base: srv.URL, Version: "test"}
	id, wt, err := client.Create(context.Background(), crypto.TokenHash(crypto.ReadToken(key)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &store.Config{APIBase: srv.URL, BoxID: id, WriteToken: wt, Key: crypto.B64(key), Computer: "PC", Claude: store.Hook{Hooked: true}}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

// withTerminal makes stdin and stdout count as the terminal for the offer.
func withTerminal(t *testing.T) {
	t.Helper()
	old := offerTerminal
	offerTerminal = func(io.Reader, io.Writer) bool { return true }
	t.Cleanup(func() { offerTerminal = old })
}

func TestOfferAsksOnceThenRemembersNo(t *testing.T) {
	oldLink(t)
	withTerminal(t)
	var out, errb bytes.Buffer
	if code := runWith([]string{"status"}, strings.NewReader("n\n"), &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "Turn this on? [Y/n]") {
		t.Fatalf("not asked:\n%s", out.String())
	}
	if cfg := mustLoad(t); !cfg.Background.Declined || !cfg.Background.Offered {
		t.Fatal("the no was not remembered")
	}
	out.Reset()
	// the second run answers n as well, so nothing real could be set up
	runWith([]string{"status"}, strings.NewReader("n\n"), &out, &errb)
	if strings.Contains(out.String(), "Turn this on?") {
		t.Fatalf("asked twice:\n%s", out.String())
	}
}

// --version and help answer at once: the offer waits for status or update.
func TestOfferNotAtVersionOrHelp(t *testing.T) {
	for _, cmd := range []string{"--version", "help"} {
		oldLink(t)
		withTerminal(t)
		var out, errb bytes.Buffer
		runWith([]string{cmd}, strings.NewReader("n\n"), &out, &errb)
		if strings.Contains(out.String(), "Turn this on?") || mustLoad(t).Background.Declined {
			t.Errorf("%s asked: %s", cmd, out.String())
		}
	}
}

func TestOfferNeverWithoutTerminal(t *testing.T) {
	oldLink(t) // the default offerTerminal: stdout here is a buffer
	var out, errb bytes.Buffer
	runWith([]string{"status"}, strings.NewReader("y\n"), &out, &errb)
	if strings.Contains(out.String(), "Turn this on?") || mustLoad(t).Background.Declined {
		t.Fatalf("asked without a terminal:\n%s", out.String())
	}
}

func TestOfferNotIntoCapturedOutput(t *testing.T) {
	if offerTerminal(os.Stdin, &bytes.Buffer{}) {
		t.Fatal("a buffer is not a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if offerTerminal(os.Stdin, w) || offerTerminal(r, os.Stdout) {
		t.Fatal("a pipe is not a terminal")
	}
}

func TestSetupNotLinked(t *testing.T) {
	t.Setenv("DEVLETS_CONFIG_DIR", filepath.Join(t.TempDir(), "d"))
	var out, errb bytes.Buffer
	if code := runWith([]string{"setup", "--yes"}, strings.NewReader(""), &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out.String()) != "Not linked. Run devlets link." {
		t.Fatalf("got %q", out.String())
	}
}

func TestSetupNeedsATerminalOrYes(t *testing.T) {
	oldLink(t)
	var out, errb bytes.Buffer
	if code := runWith([]string{"setup"}, strings.NewReader(""), &out, &errb); code != 1 || !strings.Contains(errb.String(), "needs a terminal") {
		t.Fatalf("exit %d %q", code, errb.String())
	}
	if code := runWith([]string{"setup", "--bogus"}, strings.NewReader(""), &out, &errb); code != 2 {
		t.Fatalf("unknown flag: exit %d", code)
	}
}

func TestUsageListsSetup(t *testing.T) {
	var out, errb bytes.Buffer
	run([]string{"help"}, &out, &errb)
	if !strings.Contains(out.String(), "  setup         Turn on background checks\n") {
		t.Fatal(out.String())
	}
}

func TestUpdateClearsProbeOff(t *testing.T) {
	oldLink(t)
	cfg := mustLoad(t)
	cfg.ClaudeProbeOff = true
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	clearProbeOff()
	if mustLoad(t).ClaudeProbeOff {
		t.Fatal("the guard stayed on")
	}
}

func TestWirePushRemovesBackground(t *testing.T) {
	wirePush(io.Discard)
	if push.RemoveBackground == nil {
		t.Fatal("push.RemoveBackground not wired")
	}
}

func mustLoad(t *testing.T) *store.Config {
	t.Helper()
	cfg, err := store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func fakeUpdateCheck(t *testing.T, newer bool) {
	t.Helper()
	oldCheck, oldApply, oldVer := updateCheck, updateApply, version
	version = "1.0.0"
	updateCheck = func(context.Context) (string, bool, error) { return "1.1.0", newer, nil }
	updateApply = func(context.Context) error { return nil }
	t.Cleanup(func() { updateCheck, updateApply, version = oldCheck, oldApply, oldVer })
}

func TestUpdateWithNewerReleaseDoesNotOffer(t *testing.T) {
	oldLink(t)
	withTerminal(t)
	fakeUpdateCheck(t, true)
	var out, errb bytes.Buffer
	runUpdate(strings.NewReader("y\n"), &out, &errb)
	if strings.Contains(out.String(), "Turn this on?") {
		t.Fatalf("offered before updating:\n%s", out.String())
	}
	if cfg := mustLoad(t); cfg.Background.Offered {
		t.Fatal("Offered was set")
	}
}

func TestUpdateUpToDateOffersAndClearsProbeOff(t *testing.T) {
	oldLink(t)
	withTerminal(t)
	fakeUpdateCheck(t, false)
	cfg := mustLoad(t)
	cfg.ClaudeProbeOff = true
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	runUpdate(strings.NewReader("n\n"), &out, &errb)
	if !strings.Contains(out.String(), "Turn this on?") {
		t.Fatalf("not offered:\n%s", out.String())
	}
	if mustLoad(t).ClaudeProbeOff {
		t.Fatal("the guard stayed on")
	}
}

func fakeHeal(t *testing.T, healed bool, err error) *int {
	t.Helper()
	old := healCompanion
	calls := 0
	healCompanion = func(context.Context) (bool, error) { calls++; return healed, err }
	t.Cleanup(func() { healCompanion = old })
	return &calls
}

// The main binary was replaced and the helper was not: say exactly that, and
// point at the fix, instead of a bare "update failed".
func TestUpdateHalfFailedIsHonest(t *testing.T) {
	oldLink(t)
	fakeUpdateCheck(t, true)
	updateApply = func(context.Context) error {
		return &update.CompanionError{Err: errors.New("access denied")}
	}
	var out, errb bytes.Buffer
	if code := runUpdate(strings.NewReader(""), &out, &errb); code != 1 {
		t.Fatalf("code %d", code)
	}
	for _, want := range []string{"devlets is now 1.1.0", "devletsw.exe", "access denied", "devlets update again", "devlets setup"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("message lacks %q:\n%s", want, errb.String())
		}
	}
	if strings.Contains(out.String(), "Updated devlets") {
		t.Errorf("claimed a full update:\n%s", out.String())
	}
}

// A rerun must not say "up to date" and stop while the helper is stale.
func TestUpdateUpToDateHealsStaleHelper(t *testing.T) {
	oldLink(t)
	fakeUpdateCheck(t, false)
	calls := fakeHeal(t, true, nil)
	var out, errb bytes.Buffer
	if code := runUpdate(strings.NewReader(""), &out, &errb); code != 0 || *calls != 1 {
		t.Fatalf("code %d, heals %d", code, *calls)
	}
	if !strings.Contains(errb.String(), "Replaced the out-of-date background helper") {
		t.Errorf("did not say so:\n%s", errb.String())
	}

	fakeHeal(t, false, errors.New("access denied"))
	out.Reset()
	errb.Reset()
	if code := runUpdate(strings.NewReader(""), &out, &errb); code != 1 {
		t.Fatalf("a helper that cannot be replaced must fail, code %d", code)
	}
	if !strings.Contains(errb.String(), "could not be replaced: access denied") {
		t.Errorf("message:\n%s", errb.String())
	}
}

func TestUpdateUpToDateWithCurrentHelperIsQuiet(t *testing.T) {
	oldLink(t)
	fakeUpdateCheck(t, false)
	fakeHeal(t, false, nil)
	var out, errb bytes.Buffer
	if code := runUpdate(strings.NewReader(""), &out, &errb); code != 0 || errb.Len() != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}
