package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/joaquingalang/devlets-relay/internal/contract"
)

func TestBar(t *testing.T) {
	for _, c := range []struct {
		left float64
		want string
	}{
		{0, strings.Repeat("░", 20)},
		{19, "███▊" + strings.Repeat("░", 16)},
		{20, "████" + strings.Repeat("░", 16)},
		{74, strings.Repeat("█", 14) + "▊" + strings.Repeat("░", 5)},
		{99, strings.Repeat("█", 19) + "▊"},
		{100, strings.Repeat("█", 20)},
		{-5, strings.Repeat("░", 20)}, {140, strings.Repeat("█", 20)},
	} {
		if got := Bar(c.left, 20); got != c.want {
			t.Errorf("Bar(%v)=%q want %q", c.left, got, c.want)
		}
	}
}

func TestWindowLabel(t *testing.T) {
	for _, c := range []struct {
		tool string
		w    contract.Window
		want string
	}{
		{"claude", contract.Window{ID: "five_hour"}, "5-hour"},
		{"claude", contract.Window{ID: "seven_day"}, "Weekly"},
		{"claude", contract.Window{ID: "seven_day_opus"}, ""},
		{"codex", contract.Window{Minutes: 300}, "5-hour"},
		{"codex", contract.Window{Minutes: 10080}, "Weekly"},
		{"codex", contract.Window{Minutes: 43200}, "30-day"},
		{"codex", contract.Window{Minutes: 90}, "2-hour"},
		{"codex", contract.Window{Minutes: 20}, "1-hour"},
		{"codex", contract.Window{Minutes: 0}, ""},
	} {
		if got := WindowLabel(c.tool, c.w); got != c.want {
			t.Errorf("WindowLabel(%s,%+v)=%q want %q", c.tool, c.w, got, c.want)
		}
	}
}

var now0 = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

func TestPickWindowLeastLeft(t *testing.T) {
	tool := &contract.Tool{Windows: []contract.Window{
		{ID: "five_hour", UsedPercent: 6, ResetsAt: now0.Add(time.Hour)},
		{ID: "seven_day", UsedPercent: 26, ResetsAt: now0.Add(48 * time.Hour)},
		{ID: "seven_day_opus", UsedPercent: 90, ResetsAt: now0.Add(48 * time.Hour)},
	}}
	m := PickWindow("claude", tool, now0)
	if m.Waiting || m.Label != "Weekly" || m.Left != 74 || m.Name != "Claude" {
		t.Errorf("got %+v", m)
	}
}

func TestMeterAfterReset(t *testing.T) {
	tool := &contract.Tool{Windows: []contract.Window{
		{ID: "x", Minutes: 43200, UsedPercent: 1, ResetsAt: now0.Add(-time.Minute)},
	}}
	m := PickWindow("codex", tool, now0)
	if !m.Waiting || m.WaitText != "waiting for a new reading" {
		t.Errorf("got %+v", m)
	}
	if m := PickWindow("codex", &contract.Tool{}, now0); !m.Waiting || m.WaitText != "waiting for the first reading" {
		t.Errorf("got %+v", m)
	}
}

func TestMeterPlain(t *testing.T) {
	local = time.UTC
	var buf bytes.Buffer
	pt := Plain(&buf)
	tool := &contract.Tool{Windows: []contract.Window{
		{ID: "x", Minutes: 43200, UsedPercent: 1, ResetsAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)},
	}}
	if got := pt.Meter(PickWindow("codex", tool, now0), now0); got != "Codex: 99% left (30-day, resets Dec 5)" {
		t.Errorf("got %q", got)
	}
	if got := pt.Meter(PickWindow("claude", nil, now0), now0); got != "Claude: waiting for the first reading" {
		t.Errorf("got %q", got)
	}
}

func TestMeterWhen(t *testing.T) {
	local = time.UTC
	if got := when(time.Date(2026, 11, 6, 15, 40, 0, 0, time.UTC), now0); got != "3:40 PM" {
		t.Errorf("today %q", got)
	}
	if got := when(time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC), now0); got != "Sun" {
		t.Errorf("weekday %q", got)
	}
}

func TestMeterWarnUnder20(t *testing.T) {
	local = time.UTC
	rt := &Term{Out: &bytes.Buffer{}, Rich: true, Truecolor: true, Sleep: func(time.Duration) {}}
	mk := func(left float64) MeterLine {
		return MeterLine{Tool: "codex", Name: "Codex", Left: left, Label: "Weekly", ResetsAt: now0.Add(time.Hour)}
	}
	if !strings.Contains(rt.Meter(mk(19), now0), "38;2;255;178;36") {
		t.Error("19 should be warn")
	}
	if strings.Contains(rt.Meter(mk(20), now0), "38;2;255;178;36") {
		t.Error("20 should not be warn")
	}
}
