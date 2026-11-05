package main

import (
	"io"
	"os"
	"runtime"

	"github.com/joaquingalang/devlets-relay/internal/ui"
	"golang.org/x/term"
)

// promptInput is where `devlets link` reads answers: stdin when it is a
// terminal, else the terminal itself (/dev/tty, or CONIN$ on Windows), so a
// pipe or a closed stdin never answers for the user. It returns nil when there
// is no terminal. Tests replace it.
var promptInput = terminalInput

func terminalInput(stdin io.Reader) (in io.Reader, closeFn func()) {
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		return f, func() {}
	}
	name := "/dev/tty"
	if runtime.GOOS == "windows" {
		name = "CONIN$"
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, func() {}
	}
	if !term.IsTerminal(int(f.Fd())) {
		f.Close()
		return nil, func() {}
	}
	return f, func() { f.Close() }
}

// isTerminal is a console or tty, or (on Windows) a Git Bash/MSYS terminal,
// which hands programs a named pipe instead of a console.
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd())) || ui.IsMsysPty(f)
}

// lookFor is the look for a public command's output (RL2).
func lookFor(stdout io.Writer, yes bool) *ui.Term {
	return ui.Detect(stdout, yes, os.Getenv)
}

// keysFor opens the raw key reader for the pickers, or is nil when the input
// is not a real console: a pipe, a test reader, or a Git Bash pipe, where raw
// mode can't be switched on and line prompts are used instead.
func keysFor(in io.Reader) func() (ui.Keys, func(), error) {
	f, ok := in.(*os.File)
	if !ok || f == nil || ui.IsMsysPty(f) {
		return nil
	}
	return func() (ui.Keys, func(), error) { return ui.OpenKeys(f) }
}
