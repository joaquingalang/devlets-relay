package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func richTerm(w int) (*Term, *bytes.Buffer, *time.Duration) {
	var buf bytes.Buffer
	var total time.Duration
	return &Term{Out: &buf, Rich: true, Width: w, Sleep: func(d time.Duration) { total += d }}, &buf, &total
}

func TestBannerRowsAndFallback(t *testing.T) {
	tm, buf, slept := richTerm(80)
	tm.Banner("0.4.0", "Your AI limits,", "on your phone.")
	out := strip(buf.String())
	if len(bannerRows) != 12 {
		t.Fatalf("rows = %d", len(bannerRows))
	}
	for _, r := range bannerRows {
		if !strings.Contains(out, "  "+r) {
			t.Errorf("missing row %q", r)
		}
	}
	for _, s := range []string{"Your AI limits,", "on your phone.", "v0.4.0"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q", s)
		}
	}
	if *slept > 250*time.Millisecond {
		t.Errorf("slept %v", *slept)
	}

	tm, buf, _ = richTerm(63)
	tm.Banner("0.4.0", "a", "b")
	if strings.Contains(buf.String(), "██████╗") || !strings.Contains(strip(buf.String()), "DEVLETS RELAY · v0.4.0") {
		t.Errorf("narrow fallback wrong: %q", buf.String())
	}

	var pb bytes.Buffer
	Plain(&pb).Banner("0.4.0", "a", "b")
	if pb.Len() != 0 {
		t.Errorf("plain banner: %q", pb.String())
	}
}

func TestStepsTrack(t *testing.T) {
	tm, buf, _ := richTerm(80)
	tm.Steps([]string{"Tools", "Hook up", "First reading", "Scan"}, 2)
	got := strings.TrimRight(strip(buf.String()), "\n")
	want := "  ✓ Tools ──── ✓ Hook up ──── ③ First reading ──── ④ Scan"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestBoxNeverWiderThanTerminal(t *testing.T) {
	tm, buf, _ := richTerm(40)
	tm.Box([]string{"short", strings.Repeat("x", 100)})
	lines := strings.Split(strings.TrimRight(strip(buf.String()), "\n"), "\n")
	cut := false
	for _, l := range lines {
		if n := utf8.RuneCountInString(l); n > 40 {
			t.Errorf("line %q is %d wide", l, n)
		}
		if strings.Contains(l, "…") {
			cut = true
		}
	}
	if !cut {
		t.Error("long line not cut with …")
	}
}

func TestOKAndFail(t *testing.T) {
	tm, buf, _ := richTerm(80)
	tm.OK("Claude Code", "linked")
	tm.Fail("nope")
	got := strip(buf.String())
	if got != "  ✓ Claude Code   linked\n  ✗ nope\n" {
		t.Errorf("got %q", got)
	}
	var pb bytes.Buffer
	p := Plain(&pb)
	p.OK("Phone", "ok")
	p.Fail("bad")
	if pb.String() != "Phone: ok\nbad\n" {
		t.Errorf("plain %q", pb.String())
	}
}

func TestPlainHasNoEscapes(t *testing.T) {
	var b bytes.Buffer
	p := Plain(&b)
	p.Banner("1", "a", "b")
	p.Header("1", "pc")
	p.Steps([]string{"a", "b"}, 0)
	p.OK("l", "d")
	p.Fail("f")
	p.Box([]string{"x"})
	p.Flash([]string{"x"})
	ran := false
	if !p.Spin(context.Background(), "msg", func() { ran = true }) || !ran {
		t.Error("plain spin")
	}
	if strings.Contains(b.String(), "\x1b") {
		t.Errorf("escape in plain output: %q", b.String())
	}
}
