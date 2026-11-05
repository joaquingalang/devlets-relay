package ui

import (
	"context"
	"time"
)

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Spin shows a spinner with msg until work returns (true) or ctx ends (false).
// On cancel, work keeps running in its goroutine. Plain prints msg once.
func (t *Term) Spin(ctx context.Context, msg string, work func()) bool {
	if !t.Rich {
		t.Println(msg)
		work()
		return true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				t.Printf("\x1b[?25h")
				panic(r)
			}
		}()
		work()
	}()
	t.Printf("\x1b[?25l")
	defer t.Printf("\x1b[?25h")
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	clear := func() { t.Printf("\r\x1b[2K") }
	for i := 0; ; i++ {
		// "  X " is 4 columns; keep the line under the width so it never wraps.
		t.Printf("\r  %s %s", t.Grey(250, spinFrames[i%len(spinFrames)]), Clip(msg, t.Width-1-4))
		select {
		case <-done:
			clear()
			return true
		case <-ctx.Done():
			clear()
			return false
		case <-tick.C:
		}
	}
}
