package ui

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

// fakeTTY returns a file the isTTY seam treats as a terminal; enableVT is faked.
func fakeTTY(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "tty")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	oldTTY, oldVT := isTTY, enableVT
	isTTY = func(g *os.File) bool { return g == f }
	enableVT = func(*os.File) error { return nil }
	t.Cleanup(func() { isTTY, enableVT = oldTTY, oldVT })
	return f
}

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestDetectMatrix(t *testing.T) {
	tty := fakeTTY(t)
	cases := []struct {
		name string
		out  io.Writer
		yes  bool
		env  func(string) string
		rich bool
	}{
		{"terminal", tty, false, env(), true},
		{"buffer", &bytes.Buffer{}, false, env(), false},
		{"NO_COLOR", tty, false, env("NO_COLOR", "1"), false},
		{"dumb", tty, false, env("TERM", "dumb"), false},
		{"CI", tty, false, env("CI", "true"), false},
		{"--yes", tty, true, env(), false},
	}
	for _, c := range cases {
		if got := Detect(c.out, c.yes, c.env).Rich; got != c.rich {
			t.Errorf("%s: rich=%v want %v", c.name, got, c.rich)
		}
	}
}

func TestDetectPlainWhenVTFails(t *testing.T) {
	tty := fakeTTY(t)
	enableVT = func(*os.File) error { return io.ErrClosedPipe }
	if Detect(tty, false, env()).Rich {
		t.Fatal("rich despite enableVT failing")
	}
}

func TestTruecolorAndLight(t *testing.T) {
	tty := fakeTTY(t)
	cases := []struct {
		name      string
		env       func(string) string
		truecolor bool
		light     bool
	}{
		{"none", env(), false, false},
		{"COLORTERM", env("COLORTERM", "truecolor"), true, false},
		{"WT_SESSION", env("WT_SESSION", "x"), true, false},
		{"light", env("COLORFGBG", "0;15"), false, true},
		{"light7", env("COLORFGBG", "0;default;7"), false, true},
		{"dark", env("COLORFGBG", "15;0"), false, false},
	}
	for _, c := range cases {
		got := Detect(tty, false, c.env)
		if got.Truecolor != c.truecolor || got.Light != c.light {
			t.Errorf("%s: truecolor=%v light=%v", c.name, got.Truecolor, got.Light)
		}
	}
}

func TestPlainStylesAreIdentity(t *testing.T) {
	var b bytes.Buffer
	p := Plain(&b)
	for _, s := range []string{p.Bold("a"), p.Dim("a"), p.Red("a"), p.Hex("#D97757", "a"), p.Grey(245, "a")} {
		if s != "a" {
			t.Fatalf("plain style added bytes: %q", s)
		}
	}
	p.Restore()
	if b.Len() != 0 {
		t.Fatalf("plain Restore wrote %q", b.String())
	}
}

func TestHexFallsBackTo256(t *testing.T) {
	r := &Term{Rich: true}
	if got := r.Hex("#D97757", "x"); !strings.HasPrefix(got, "\x1b[38;5;") {
		t.Fatalf("got %q", got)
	}
	r.Truecolor = true
	if got := r.Hex("#D97757", "x"); !strings.HasPrefix(got, "\x1b[38;2;217;119;87m") {
		t.Fatalf("got %q", got)
	}
}

func TestNearest256(t *testing.T) {
	cases := map[[3]int]int{{0, 0, 0}: 16, {255, 255, 255}: 231, {255, 0, 0}: 196, {128, 128, 128}: 244}
	for rgb, want := range cases {
		if got := nearest256(rgb[0], rgb[1], rgb[2]); got != want {
			t.Errorf("%v: got %d want %d", rgb, got, want)
		}
	}
}

func TestRestoreAndPrint(t *testing.T) {
	var b bytes.Buffer
	r := &Term{Out: &b, Rich: true}
	r.Println("hi")
	r.Printf("%d", 1)
	r.Restore()
	if b.String() != "hi\n1\x1b[?25h\x1b[0m" {
		t.Fatalf("got %q", b.String())
	}
}
