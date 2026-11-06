package ui

import (
	"errors"
	"strconv"
	"strings"
)

// ErrCancelled is returned when the user presses Esc or Ctrl-C in a picker.
var ErrCancelled = errors.New("cancelled")

// Item is one row of a Checklist.
type Item struct {
	Label, Detail string
	On, Disabled  bool
}

// frame redraws a block of lines in place: it moves up over the previous
// frame, rewrites every line and clears anything left below. Plain mode never
// redraws; pickers print their final state once instead.
type frame struct {
	t     *Term
	lines int
}

func (f *frame) draw(lines []string) {
	if !f.t.Rich {
		return
	}
	var b strings.Builder
	if f.lines > 0 {
		b.WriteString("\x1b[" + strconv.Itoa(f.lines) + "A")
	}
	for _, l := range lines {
		b.WriteString("\r\x1b[2K" + Clip("  "+l, f.t.Width-1) + "\r\n")
	}
	b.WriteString("\x1b[J")
	f.t.Printf("%s", b.String())
	f.lines = len(lines)
}

// finish leaves the final frame (no hint) on screen.
func (f *frame) finish(lines []string) {
	if f.t.Rich {
		f.draw(lines)
		return
	}
	for _, l := range lines {
		f.t.Println(l)
	}
}

// hideCursor hides the cursor; the returned func shows it again.
func (t *Term) hideCursor() func() {
	if !t.Rich {
		return func() {}
	}
	t.Printf("\x1b[?25l")
	return func() { t.Printf("\x1b[?25h") }
}

// Checklist shows items with toggles and returns their states on Enter.
func Checklist(t *Term, keys Keys, title string, items []Item) ([]bool, error) {
	on := make([]bool, len(items))
	cur := -1
	for i, it := range items {
		on[i] = it.On && !it.Disabled
		if cur < 0 && !it.Disabled {
			cur = i
		}
	}
	step := func(d int) {
		for i := cur + d; i >= 0 && i < len(items); i += d {
			if !items[i].Disabled {
				cur = i
				return
			}
		}
	}
	width := 0 // details line up in one column
	for _, it := range items {
		width = max(width, len([]rune(it.Label)))
	}
	render := func(hint bool) []string {
		lines := []string{t.Bold(title)}
		for i, it := range items {
			box := "[ ]"
			if on[i] {
				box = "[x]"
			}
			marker := "  "
			if i == cur {
				marker = "› "
			}
			row := marker + box + " " + padRunes(it.Label, width)
			detail := it.Detail
			if it.Disabled && detail == "" {
				detail = "not installed"
			}
			if it.Disabled {
				row = t.Dim(row)
			} else if i == cur {
				row = t.Bold(row)
			}
			if detail != "" {
				row += "  " + t.Dim(detail)
			}
			lines = append(lines, row)
		}
		if hint {
			lines = append(lines, t.Dim("↑↓ move · space toggle · enter confirm"))
		}
		return lines
	}
	defer t.hideCursor()()
	f := &frame{t: t}
	for {
		f.draw(render(true))
		k, err := keys.Read()
		if err != nil {
			return nil, err
		}
		switch k {
		case KeyUp:
			step(-1)
		case KeyDown:
			step(1)
		case KeySpace:
			if cur >= 0 {
				on[cur] = !on[cur]
			}
		case KeyEnter:
			f.finish(render(false))
			return on, nil
		case KeyEsc, KeyCtrlC:
			return nil, ErrCancelled
		}
	}
}

// Switch asks an On/Off question and returns the choice on Enter.
func Switch(t *Term, keys Keys, title string, body []string, on bool) (bool, error) {
	render := func(hint bool) []string {
		lines := []string{t.Bold(title)}
		for _, b := range body {
			if t.Rich {
				b = "  " + b
			}
			lines = append(lines, b)
		}
		onDot, offDot := "○", "●"
		if on {
			onDot, offDot = "●", "○"
		}
		lines = append(lines, "› "+onDot+" On    "+offDot+" Off")
		if hint {
			lines = append(lines, t.Dim("←→ choose · enter confirm"))
		}
		return lines
	}
	defer t.hideCursor()()
	f := &frame{t: t}
	for {
		f.draw(render(true))
		k, err := keys.Read()
		if err != nil {
			return false, err
		}
		switch k {
		case KeyLeft:
			on = true
		case KeyRight:
			on = false
		case KeySpace:
			on = !on
		case KeyEnter:
			f.finish(render(false))
			return on, nil
		case KeyEsc, KeyCtrlC:
			return false, ErrCancelled
		}
	}
}

// Choose shows options and returns the index picked on Enter.
func Choose(t *Term, keys Keys, title string, options []string) (int, error) {
	cur := 0
	render := func(hint bool) []string {
		lines := []string{t.Bold(title)}
		for i, o := range options {
			if i == cur {
				lines = append(lines, t.Bold("› "+o))
			} else {
				lines = append(lines, "  "+o)
			}
		}
		if hint {
			lines = append(lines, t.Dim("↑↓ move · enter confirm"))
		}
		return lines
	}
	defer t.hideCursor()()
	f := &frame{t: t}
	for {
		f.draw(render(true))
		k, err := keys.Read()
		if err != nil {
			return 0, err
		}
		switch k {
		case KeyUp:
			if cur > 0 {
				cur--
			}
		case KeyDown:
			if cur < len(options)-1 {
				cur++
			}
		case KeyEnter:
			f.finish(render(false))
			return cur, nil
		case KeyEsc, KeyCtrlC:
			return 0, ErrCancelled
		}
	}
}
