package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
)

// local is the zone reset times are shown in; tests pin it.
var local = time.Local

const (
	claudeHex    = "#D97757"
	warnDarkHex  = "#FFB224"
	warnLightHex = "#B26B00"
	barCells     = 20
)

// Bar draws leftPct (clamped to 0..100) as cells of eighth-step blocks.
func Bar(leftPct float64, cells int) string {
	leftPct = math.Max(0, math.Min(100, leftPct))
	eighths := int(math.Floor(leftPct/100*float64(cells)*8 + 0.5))
	full, part := eighths/8, eighths%8
	var b strings.Builder
	b.WriteString(strings.Repeat("█", full))
	used := full
	if part > 0 {
		b.WriteString(string([]rune("▏▎▍▌▋▊▉")[part-1]))
		used++
	}
	b.WriteString(strings.Repeat("░", cells-used))
	return b.String()
}

// WindowLabel ports the app's RelayWindows.kt windowLabel: "" means the
// window has no name and is skipped.
func WindowLabel(tool string, w contract.Window) string {
	if tool == "claude" {
		switch w.ID {
		case "five_hour":
			return "5-hour"
		case "seven_day":
			return "Weekly"
		}
		return ""
	}
	m := w.Minutes
	switch {
	case m <= 0:
		return ""
	case m == 300:
		return "5-hour"
	case m == 10080:
		return "Weekly"
	case m%1440 == 0:
		return fmt.Sprintf("%d-day", m/1440)
	}
	h := int(math.Floor(float64(m)/60 + 0.5))
	if h < 1 {
		h = 1
	}
	return fmt.Sprintf("%d-hour", h)
}

// MeterLine is one tool's meter, ready to draw.
type MeterLine struct {
	Tool, Name string
	Waiting    bool
	WaitText   string
	Left       float64
	Label      string
	ResetsAt   time.Time
	// ReadText, when set ("read 4 min ago"), takes the place of the reset in
	// the rich line. Plain lines are unchanged.
	ReadText string
}

// PickWindow chooses the named window with the least left.
func PickWindow(tool string, t *contract.Tool, now time.Time) MeterLine {
	m := MeterLine{Tool: tool, Name: "Codex"}
	if tool == "claude" {
		m.Name = "Claude"
	}
	var best *contract.Window
	if t != nil {
		for i := range t.Windows {
			w := &t.Windows[i]
			if WindowLabel(tool, *w) == "" {
				continue
			}
			if best == nil || w.UsedPercent > best.UsedPercent {
				best = w
			}
		}
	}
	if best == nil {
		m.Waiting, m.WaitText = true, "waiting for the first reading"
		return m
	}
	m.Left = 100 - best.UsedPercent
	m.Label = WindowLabel(tool, *best)
	m.ResetsAt = best.ResetsAt
	if !best.ResetsAt.After(now) {
		m.Waiting, m.WaitText = true, "waiting for a new reading"
	}
	return m
}

// when words a reset time: clock today, weekday within 6 days, else date.
func when(at, now time.Time) string {
	at, now = at.In(local), now.In(local)
	ay, am, ad := at.Date()
	ny, nm, nd := now.Date()
	today := time.Date(ny, nm, nd, 0, 0, 0, 0, time.UTC)
	day := time.Date(ay, am, ad, 0, 0, 0, 0, time.UTC)
	days := int(day.Sub(today).Hours() / 24)
	switch {
	case days == 0:
		return at.Format("3:04 PM")
	case days > 0 && days <= 6:
		return at.Format("Mon")
	}
	return at.Format("Jan 2")
}

// Meter draws one line: rich with a bar, plain as a sentence.
func (t *Term) Meter(m MeterLine, now time.Time) string {
	if !t.Rich {
		if m.Waiting {
			return m.Name + ": " + m.WaitText
		}
		return fmt.Sprintf("%s: %d%% left (%s, resets %s)", m.Name, pct(m.Left), m.Label, when(m.ResetsAt, now))
	}
	name := fmt.Sprintf("%-9s", m.Name)
	if m.Waiting {
		return name + t.Dim(strings.Repeat("░", barCells)) + "  " + t.Dim(m.WaitText)
	}
	bar := Bar(m.Left, barCells)
	switch {
	case m.Left < 20:
		warn := warnDarkHex
		if t.Light {
			warn = warnLightHex
		}
		bar = t.Hex(warn, bar)
	case m.Tool == "claude":
		bar = t.Hex(claudeHex, bar)
	}
	tail := m.Label + " · resets " + when(m.ResetsAt, now)
	if m.ReadText != "" {
		tail = m.ReadText
	}
	return name + bar + fmt.Sprintf("  %d%% left   ", pct(m.Left)) + t.Dim(tail)
}

func pct(left float64) int {
	return int(math.Floor(math.Max(0, math.Min(100, left)) + 0.5))
}
