package ui

import (
	"bytes"
	"io"
	"os"
	"time"

	"golang.org/x/term"
)

// Key is one decoded key press.
type Key int

const (
	KeyUp Key = iota
	KeyDown
	KeyLeft
	KeyRight
	KeySpace
	KeyEnter
	KeyEsc
	KeyCtrlC
	KeyOther
)

// Keys yields key presses. Read returns io.EOF when input ends.
type Keys interface{ Read() (Key, error) }

// escWait is how long a lone ESC waits for the rest of a sequence.
const escWait = 50 * time.Millisecond

// OpenKeys puts f into raw mode and returns a key reader and the restore func.
// An error (a pipe, no console) means the caller should use line prompts.
// The Keys must not be read after its restore func has run.
func OpenKeys(f *os.File) (Keys, func(), error) {
	fd := int(f.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, nil, err
	}
	// x/term v0.13.0's Windows MakeRaw does not set
	// ENABLE_VIRTUAL_TERMINAL_INPUT, so arrows would arrive as scan codes.
	undoVT, err := enableVTInput(f)
	if err != nil {
		term.Restore(fd, old)
		return nil, nil, err
	}
	restore := func() {
		undoVT()
		term.Restore(fd, old)
	}
	kr := &keyReader{r: f}
	kr.wait = func(d time.Duration) (bool, error) { return waitInput(f, d) }
	return kr, restore, nil
}

// BytesKeys reads keys from b; for tests. ESC at the end of b is Esc.
func BytesKeys(b []byte) Keys { return newKeys(bytes.NewReader(b)) }

type byteRes struct {
	b   byte
	err error
}

// keyReader decodes bytes. It reads on the caller's goroutine, except for the
// byte after an ESC, which is read in a goroutine so it can time out; that
// read is kept in pending so no input is lost or stolen once the picker ends.
type keyReader struct {
	r       io.Reader
	pending chan byteRes
	// wait, when set, reports whether input is ready within d without
	// consuming it, so a timed-out peek leaves no read in flight.
	wait func(d time.Duration) (bool, error)
}

func newKeys(r io.Reader) Keys { return &keyReader{r: r} }

func (k *keyReader) readByte() byteRes {
	var one [1]byte
	for {
		n, err := k.r.Read(one[:])
		if n == 1 {
			return byteRes{one[0], nil}
		}
		if err != nil {
			return byteRes{0, err}
		}
	}
}

func (k *keyReader) next() byteRes {
	if k.pending != nil {
		res := <-k.pending
		k.pending = nil
		return res
	}
	return k.readByte()
}

// peek waits up to escWait for the next byte; ok is false on timeout.
func (k *keyReader) peek() (res byteRes, ok bool) {
	if k.wait != nil {
		ready, err := k.wait(escWait)
		if err != nil {
			return byteRes{err: err}, true
		}
		if !ready {
			return byteRes{}, false
		}
		return k.readByte(), true
	}
	if k.pending == nil {
		ch := make(chan byteRes, 1)
		go func() { ch <- k.readByte() }()
		k.pending = ch
	}
	select {
	case res = <-k.pending:
		k.pending = nil
		return res, true
	case <-time.After(escWait):
		return byteRes{}, false
	}
}

func (k *keyReader) Read() (Key, error) {
	res := k.next()
	if res.err != nil {
		return KeyOther, res.err
	}
	switch res.b {
	case ' ':
		return KeySpace, nil
	case '\r', '\n':
		return KeyEnter, nil
	case 0x03:
		return KeyCtrlC, nil
	case 0x1b:
		return k.escape(), nil
	}
	return KeyOther, nil
}

func arrow(c byte) Key {
	switch c {
	case 'A':
		return KeyUp
	case 'B':
		return KeyDown
	case 'C':
		return KeyRight
	case 'D':
		return KeyLeft
	}
	return KeyOther
}

// escape decodes what follows an ESC byte.
func (k *keyReader) escape() Key {
	res, ok := k.peek()
	if !ok || res.err != nil {
		return KeyEsc
	}
	switch res.b {
	case 'O':
		res, ok = k.peek()
		if !ok || res.err != nil {
			return KeyOther
		}
		return arrow(res.b)
	case '[':
		for {
			res, ok = k.peek()
			if !ok || res.err != nil {
				return KeyOther
			}
			if res.b >= 0x40 && res.b <= 0x7e { // final byte
				return arrow(res.b)
			}
		}
	}
	return KeyOther
}
