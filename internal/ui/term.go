// Package ui is the Relay CLI's terminal look: detection of whether the rich
// look is allowed (RL2) and the colour helpers the rest of the look builds on.
package ui

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

// isTTY is a seam so tests can treat any file as a terminal.
var isTTY = func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// Term is where output goes and which look it gets. When Rich is false every
// style helper returns its input unchanged, so no escape byte is written.
type Term struct {
	Out       io.Writer
	Rich      bool
	Truecolor bool
	Light     bool
	Width     int
	Sleep     func(time.Duration)
}

// Plain is the no-colour, no-animation look.
func Plain(out io.Writer) *Term {
	return &Term{Out: out, Width: 80, Sleep: func(time.Duration) {}}
}

// Detect applies RL2: rich only on a terminal, with NO_COLOR and CI unset,
// TERM not dumb and no --yes. It reads the environment only through getenv.
func Detect(out io.Writer, yes bool, getenv func(string) string) *Term {
	f, ok := out.(*os.File)
	if !ok || yes || getenv("NO_COLOR") != "" || getenv("CI") != "" || getenv("TERM") == "dumb" {
		return Plain(out)
	}
	if !isTTY(f) && !IsMsysPty(f) {
		return Plain(out)
	}
	if err := enableVT(f); err != nil {
		return Plain(out)
	}
	t := &Term{Out: out, Rich: true, Width: 80, Sleep: time.Sleep}
	if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
		t.Width = w
	}
	ct := getenv("COLORTERM")
	t.Truecolor = ct == "truecolor" || ct == "24bit" || getenv("WT_SESSION") != ""
	if fg := getenv("COLORFGBG"); fg != "" {
		last := fg[strings.LastIndex(fg, ";")+1:]
		t.Light = last == "7" || last == "15"
	}
	return t
}

func (t *Term) wrap(code, s string) string {
	if !t.Rich {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// Bold, Dim and Red style s; they return it unchanged in plain mode.
func (t *Term) Bold(s string) string { return t.wrap("1", s) }
func (t *Term) Dim(s string) string  { return t.wrap("2", s) }
func (t *Term) Red(s string) string  { return t.wrap("31", s) }

// Grey colours s with a 256-colour index (232-255 is the grey ramp).
func (t *Term) Grey(index int, s string) string {
	return t.wrap("38;5;"+strconv.Itoa(index), s)
}

// Hex colours s with "#RRGGBB": truecolor when supported, else the nearest
// 256-colour index.
func (t *Term) Hex(hex, s string) string {
	if !t.Rich {
		return s
	}
	r, g, b, ok := parseHex(hex)
	if !ok {
		return s
	}
	if t.Truecolor {
		return t.wrap(fmt.Sprintf("38;2;%d;%d;%d", r, g, b), s)
	}
	return t.wrap("38;5;"+strconv.Itoa(nearest256(r, g, b)), s)
}

func parseHex(hex string) (r, g, b int, ok bool) {
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) != 6 {
		return 0, 0, 0, false
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return int(v >> 16), int(v >> 8 & 0xff), int(v & 0xff), true
}

// nearest256 maps RGB to the closer of the 6x6x6 cube and the grey ramp.
func nearest256(r, g, b int) int {
	// Cube axis values are 0, 95, 135, 175, 215, 255.
	level := func(c int) int {
		if c < 48 {
			return 0
		}
		if c < 115 {
			return 1
		}
		return (c - 35) / 40
	}
	val := func(l int) int {
		if l == 0 {
			return 0
		}
		return 55 + 40*l
	}
	cr, cg, cb := level(r), level(g), level(b)
	cube := 16 + 36*cr + 6*cg + cb
	dist := func(r2, g2, b2 int) int {
		return (r-r2)*(r-r2) + (g-g2)*(g-g2) + (b-b2)*(b-b2)
	}
	cd := dist(val(cr), val(cg), val(cb))
	gi := ((r+g+b)/3 - 8 + 5) / 10
	if gi < 0 {
		gi = 0
	}
	if gi > 23 {
		gi = 23
	}
	gv := 8 + 10*gi
	if dist(gv, gv, gv) < cd {
		return 232 + gi
	}
	return cube
}

// Println and Printf write to t.Out.
func (t *Term) Println(a ...any) { fmt.Fprintln(t.Out, a...) }
func (t *Term) Printf(format string, a ...any) {
	fmt.Fprintf(t.Out, format, a...)
}

// Restore shows the cursor and resets styles in rich mode. main defers it.
func (t *Term) Restore() {
	if t.Rich {
		fmt.Fprint(t.Out, "\x1b[?25h\x1b[0m")
	}
}
