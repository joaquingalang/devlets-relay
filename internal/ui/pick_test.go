package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func pickTerm() (*Term, *bytes.Buffer) {
	var buf bytes.Buffer
	return &Term{Out: &buf, Rich: true, Width: 80, Sleep: func(time.Duration) {}}, &buf
}

func eq(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestChecklistToggleAndConfirm(t *testing.T) {
	tm, buf := pickTerm()
	items := []Item{{Label: "Claude", On: true}, {Label: "Codex", On: true}}
	got, err := Checklist(tm, BytesKeys([]byte("\x1b[B \r")), "Rings", items)
	if err != nil || !eq(got, []bool{true, false}) {
		t.Fatalf("got %v, %v", got, err)
	}
	out := strip(buf.String())
	if !strings.Contains(out, "↑↓ move · space toggle · enter confirm") {
		t.Fatalf("hint missing:\n%s", out)
	}
	if !strings.HasSuffix(buf.String(), "\x1b[?25h") {
		t.Fatalf("cursor not restored: %q", buf.String())
	}
}

func TestChecklistDetailsLineUp(t *testing.T) {
	tm, buf := pickTerm()
	items := []Item{{Label: "Claude Code", Detail: "adds to your status line", On: true}, {Label: "Codex", Detail: "runs after each Codex reply", On: true}}
	Checklist(tm, BytesKeys([]byte("\r")), "Rings", items)
	out := strip(buf.String())
	a := strings.LastIndex(out, "adds to")
	b := strings.LastIndex(out, "runs after")
	lineStart := func(i int) int { return strings.LastIndexAny(out[:i], "\r\n") + 1 }
	if a < 0 || b < 0 || len([]rune(out[lineStart(a):a])) != len([]rune(out[lineStart(b):b])) {
		t.Fatalf("details not in one column:\n%s", out)
	}
}

func TestChecklistFinalStateHasNoHint(t *testing.T) {
	tm, buf := pickTerm()
	Checklist(tm, BytesKeys([]byte("\r")), "Rings", []Item{{Label: "Claude", On: true}})
	s := buf.String()
	last := s[strings.LastIndex(s, "Rings"):]
	if strings.Contains(last, "enter confirm") {
		t.Fatalf("final frame still has hint: %q", last)
	}
}

func TestChecklistSkipsDisabled(t *testing.T) {
	tm, buf := pickTerm()
	items := []Item{{Label: "Claude", On: true}, {Label: "Codex", Disabled: true}}
	got, err := Checklist(tm, BytesKeys([]byte("\x1b[B \r")), "Rings", items)
	if err != nil || !eq(got, []bool{false, false}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if !strings.Contains(strip(buf.String()), "not installed") {
		t.Fatalf("missing not installed")
	}
}

func TestChecklistCtrlCRestores(t *testing.T) {
	tm, buf := pickTerm()
	_, err := Checklist(tm, BytesKeys([]byte("\x03")), "Rings", []Item{{Label: "Claude", On: true}})
	if err != ErrCancelled {
		t.Fatalf("err = %v", err)
	}
	if !strings.HasSuffix(buf.String(), "\x1b[?25h") {
		t.Fatalf("cursor not restored: %q", buf.String())
	}
}

func TestSwitch(t *testing.T) {
	tm, buf := pickTerm()
	got, err := Switch(tm, BytesKeys([]byte("\x1b[C\r")), "Background", []string{"body"}, true)
	if err != nil || got {
		t.Fatalf("got %v, %v", got, err)
	}
	if !strings.Contains(strip(buf.String()), "←→ choose · enter confirm") {
		t.Fatalf("hint missing")
	}
	_, err = Switch(tm, BytesKeys([]byte("\x1b")), "Background", nil, true)
	if err != ErrCancelled {
		t.Fatalf("err = %v", err)
	}
}

func TestPickerLinesEndWithCarriageReturn(t *testing.T) {
	tm, buf := pickTerm()
	Checklist(tm, BytesKeys([]byte("\r")), "Rings", []Item{{Label: "Claude", On: true}})
	Switch(tm, BytesKeys([]byte("\r")), "Bg", []string{"b"}, true)
	s := buf.String()
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			t.Fatalf("bare newline at %d: %q", i, s)
		}
	}
}

func TestChoose(t *testing.T) {
	tm, buf := pickTerm()
	got, err := Choose(tm, BytesKeys([]byte("\x1b[B\x1b[B\r")), "Linked", []string{"a", "b", "c"})
	if err != nil || got != 2 {
		t.Fatalf("got %d, %v", got, err)
	}
	if !strings.HasSuffix(buf.String(), "\x1b[?25h") {
		t.Fatalf("cursor not restored: %q", buf.String())
	}
	tm, buf = pickTerm()
	if _, err := Choose(tm, BytesKeys([]byte("\x1b")), "Linked", []string{"a", "b"}); err != ErrCancelled {
		t.Fatalf("Esc: %v", err)
	}
	if !strings.HasSuffix(buf.String(), "\x1b[?25h") {
		t.Fatalf("cursor not restored on cancel: %q", buf.String())
	}
}

func assertNarrow(t *testing.T, out string, max int) {
	t.Helper()
	for _, l := range strings.FieldsFunc(strip(out), func(r rune) bool { return r == '\n' || r == '\r' }) {
		if n := len([]rune(l)); n > max {
			t.Errorf("line of %d > %d: %q", n, max, l)
		}
	}
}

func TestPickersFitNarrowTerminal(t *testing.T) {
	long := "adds to your status line (yours keeps working) and more words here"
	tm, buf := pickTerm()
	tm.Width = 50
	Checklist(tm, BytesKeys([]byte("\r")), "Rings", []Item{{Label: "Claude Code", Detail: long, On: true}})
	assertNarrow(t, buf.String(), 49)
	tm, buf = pickTerm()
	tm.Width = 50
	Switch(tm, BytesKeys([]byte("\r")), "Background", []string{long + long}, true)
	assertNarrow(t, buf.String(), 49)
	tm, buf = pickTerm()
	tm.Width = 50
	Choose(tm, BytesKeys([]byte("\r")), "Pick", []string{long + long})
	assertNarrow(t, buf.String(), 49)
	if !strings.Contains(strip(buf.String()), "  › ") {
		t.Errorf("no two-space indent: %q", strip(buf.String()))
	}
}
