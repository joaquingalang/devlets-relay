package ui

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSpinnerShowsCursorOnCancel(t *testing.T) {
	tm, buf, _ := richTerm(80)
	ctx, cancel := context.WithCancel(context.Background())
	block := make(chan struct{})
	defer close(block)
	cancel()
	if tm.Spin(ctx, "working", func() { <-block }) {
		t.Error("Spin returned true after cancel")
	}
	out := buf.String()
	hide := strings.Index(out, "\x1b[?25l")
	show := strings.LastIndex(out, "\x1b[?25h")
	if hide < 0 || show < hide {
		t.Errorf("cursor not hidden then shown: %q", out)
	}
}

func TestSpinnerReturnsWhenWorkDone(t *testing.T) {
	tm, buf, _ := richTerm(80)
	if !tm.Spin(context.Background(), "working", func() {}) {
		t.Error("Spin returned false")
	}
	if !strings.HasSuffix(buf.String(), "\x1b[?25h") {
		t.Errorf("cursor not shown: %q", buf.String())
	}
}

func TestSpinnerFitsNarrowTerminal(t *testing.T) {
	tm, buf, _ := richTerm(50)
	msg := "Waiting for your phone…   " + tm.Dim("Ctrl-C stops waiting; the link stays")
	tm.Spin(context.Background(), msg, func() { time.Sleep(250 * time.Millisecond) })
	frames := strings.Split(strip(buf.String()), "\r")
	seen := 0
	for _, f := range frames {
		if n := len([]rune(f)); n > 49 {
			t.Errorf("frame of %d columns: %q", n, f)
		}
		if strings.Contains(f, "Waiting") {
			seen++
		}
	}
	if seen == 0 {
		t.Error("no frames drawn")
	}
}

func TestClipKeepsEscapes(t *testing.T) {
	got := Clip("\x1b[2mabcdefghij\x1b[0m", 5)
	if strip(got) != "abcd…" || !strings.HasSuffix(got, "\x1b[0m") {
		t.Errorf("got %q", got)
	}
	if Clip("abc", 5) != "abc" {
		t.Error("short string changed")
	}
}
