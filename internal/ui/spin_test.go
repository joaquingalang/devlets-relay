package ui

import (
	"context"
	"strings"
	"testing"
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
