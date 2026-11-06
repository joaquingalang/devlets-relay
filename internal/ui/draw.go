package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	darkRamp  = []int{255, 253, 251, 249, 247, 245}
	lightRamp = []int{232, 234, 236, 238, 240, 242}
	circled   = []string{"①", "②", "③", "④", "⑤", "⑥", "⑦", "⑧", "⑨"}
)

const (
	bannerMinWidth = 64
	bannerAnim     = 250 * time.Millisecond
	tagCol         = 46 // rune column where taglines and the version start
)

func padRunes(s string, n int) string {
	if d := n - utf8.RuneCountInString(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// Banner draws the 12-row DEVLETS RELAY logo, fading from bright to mid grey
// over 0.25 s. Plain prints nothing; a terminal under 64 wide gets Header.
func (t *Term) Banner(version, tagline1, tagline2 string) {
	if !t.Rich {
		return
	}
	if t.Width < bannerMinWidth {
		t.Header(version, "")
		return
	}
	ramp := darkRamp
	if t.Light {
		ramp = lightRamp
	}
	side := map[int]string{8: tagline1, 9: tagline2, 11: "v" + version}
	for i, row := range bannerRows {
		line := "  " + t.Grey(ramp[i/2], row)
		if s, ok := side[i]; ok {
			line = "  " + t.Grey(ramp[i/2], padRunes(row, tagCol)) + t.Grey(ramp[i/2], s)
		}
		t.Println(line)
		t.Sleep(bannerAnim / 12)
	}
}

// Header is the one-line title with the computer name right-aligned and a rule.
func (t *Term) Header(version, computer string) {
	if !t.Rich {
		return
	}
	left := "DEVLETS RELAY · v" + version
	gap := t.Width - 2 - 2 - utf8.RuneCountInString(left) - utf8.RuneCountInString(computer)
	if computer != "" && gap < 1 {
		computer, gap = "", 0
	}
	line := "  " + t.Bold(left)
	if computer != "" {
		line += strings.Repeat(" ", gap) + t.Dim(computer)
	}
	n := t.Width - 4
	if n > 65 {
		n = 65
	}
	if n < 0 {
		n = 0
	}
	t.Println(line)
	t.Println("  " + t.Dim(strings.Repeat("─", n)))
}

// Steps draws the step track: done steps ticked, the current one bold.
func (t *Term) Steps(names []string, current int) {
	if !t.Rich {
		return
	}
	parts := make([]string, len(names))
	for i, n := range names {
		num := fmt.Sprint(i + 1)
		if i < len(circled) {
			num = circled[i]
		}
		switch {
		case i < current:
			parts[i] = t.Grey(34, "✓") + " " + n
		case i == current:
			parts[i] = t.Bold(num + " " + n)
		default:
			parts[i] = t.Dim(num + " " + n)
		}
	}
	t.Println("  " + strings.Join(parts, " "+t.Dim("────")+" "))
}

// OK prints a green-ticked result line.
func (t *Term) OK(label, detail string) {
	if !t.Rich {
		t.Println(label + ": " + detail)
		return
	}
	t.Println("  " + t.wrap("32", "✓") + " " + padRunes(label, 13) + " " + detail)
}

// FailRow prints a result line aligned with OK rows, with a red cross.
func (t *Term) FailRow(label, detail string) {
	if !t.Rich {
		t.Println(label + ": " + detail)
		return
	}
	t.Println("  " + t.Red("✗") + " " + padRunes(label, 13) + " " + detail)
}

// Under prints s indented to the detail column of an OK or FailRow line.
func (t *Term) Under(s string) {
	if !t.Rich {
		t.Println(s)
		return
	}
	t.Println(strings.Repeat(" ", 18) + t.Dim(s))
}

// Fail prints an error line.
func (t *Term) Fail(msg string) {
	if !t.Rich {
		t.Println(msg)
		return
	}
	t.Println("  " + t.Red("✗ "+msg))
}

func (t *Term) boxLines(lines []string, colour string) []string {
	longest := 0
	for _, l := range lines {
		if n := utf8.RuneCountInString(l); n > longest {
			longest = n
		}
	}
	inner := longest + 6
	if max := t.Width - 4; inner > max {
		inner = max
	}
	if inner < 7 {
		inner = 7
	}
	paint := func(s string) string {
		if colour == "" {
			return s
		}
		return t.wrap(colour, s)
	}
	out := []string{"  " + paint("╭"+strings.Repeat("─", inner)+"╮")}
	for _, l := range lines {
		if r := []rune(l); len(r) > inner-6 {
			l = string(r[:inner-7]) + "…"
		}
		out = append(out, "  "+paint("│")+"   "+padRunes(l, inner-6)+"   "+paint("│"))
	}
	return append(out, "  "+paint("╰"+strings.Repeat("─", inner)+"╯"))
}

// Box draws lines in a rounded box. Plain prints them as they are.
func (t *Term) Box(lines []string) {
	t.box(lines, "")
}

func (t *Term) box(lines []string, colour string) {
	if !t.Rich {
		for _, l := range lines {
			t.Println(l)
		}
		return
	}
	for _, l := range t.boxLines(lines, colour) {
		t.Println(l)
	}
}

// Flash draws the box in green, pauses, then redraws it in the normal colour.
func (t *Term) Flash(lines []string) {
	if !t.Rich {
		t.Box(lines)
		return
	}
	t.box(lines, "32")
	t.Sleep(150 * time.Millisecond)
	fmt.Fprintf(t.Out, "\x1b[%dA", len(lines)+2)
	t.box(lines, "")
}

// Clip cuts s to at most max visible columns, keeping escape sequences intact
// and ending with "…" (and a style reset) when it had to cut.
func Clip(s string, max int) string {
	if max < 1 {
		return ""
	}
	if utf8.RuneCountInString(escRe.ReplaceAllString(s, "")) <= max {
		return s
	}
	var b strings.Builder
	n := 0
	for i := 0; i < len(s); {
		if loc := escRe.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
			b.WriteString(s[i : i+loc[1]])
			i += loc[1]
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if n >= max-1 {
			break
		}
		b.WriteRune(r)
		n++
		i += size
	}
	b.WriteString("…\x1b[0m")
	return b.String()
}

var escRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Row prints a result line aligned with OK rows but without the tick.
func (t *Term) Row(label, detail string) {
	if !t.Rich {
		t.Println(label + ": " + detail)
		return
	}
	t.Println("    " + padRunes(label, 13) + " " + detail)
}
