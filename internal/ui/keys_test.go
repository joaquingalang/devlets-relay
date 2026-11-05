package ui

import (
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeysParse(t *testing.T) {
	k := BytesKeys([]byte("\x1b[A\x1b[B\x1b[C\x1b[D \r\x03\x1b"))
	want := []Key{KeyUp, KeyDown, KeyRight, KeyLeft, KeySpace, KeyEnter, KeyCtrlC, KeyEsc}
	for i, w := range want {
		got, err := k.Read()
		if err != nil || got != w {
			t.Fatalf("key %d: got %v, %v; want %v", i, got, err, w)
		}
	}
	if _, err := k.Read(); err != io.EOF {
		t.Fatalf("want io.EOF at end, got %v", err)
	}
}

func TestKeysSS3AndUnknown(t *testing.T) {
	k := BytesKeys([]byte("\x1bOA\x1b[3~x"))
	want := []Key{KeyUp, KeyOther, KeyOther}
	for i, w := range want {
		if got, _ := k.Read(); got != w {
			t.Fatalf("key %d: got %v want %v", i, got, w)
		}
	}
}

func TestKeysSplitEscapeSequence(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("\x1b"))
		time.Sleep(10 * time.Millisecond)
		pw.Write([]byte("[A"))
		pw.Close()
	}()
	k := newKeys(pr)
	got, err := k.Read()
	if err != nil || got != KeyUp {
		t.Fatalf("got %v, %v; want KeyUp", got, err)
	}
	if _, err := k.Read(); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestKeysLoneEscTimesOut(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("\x1b"))
	k := newKeys(pr)
	if got, err := k.Read(); err != nil || got != KeyEsc {
		t.Fatalf("got %v, %v; want KeyEsc", got, err)
	}
}

// A timed-out peek must not leave a read in flight: the next byte written
// after a lone Esc is delivered to the next Read on the same reader.
func TestKeysLoneEscLeavesNoPendingRead(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	var avail, reads atomic.Int32
	kr := &keyReader{r: countReader{pr, &reads, &avail}}
	kr.wait = func(d time.Duration) (bool, error) {
		time.Sleep(d)
		return avail.Load() > 0, nil
	}
	go func() { avail.Store(1); pw.Write([]byte("\x1b")) }()
	if got, err := kr.Read(); err != nil || got != KeyEsc {
		t.Fatalf("got %v, %v; want KeyEsc", got, err)
	}
	before := reads.Load()
	time.Sleep(20 * time.Millisecond)
	if reads.Load() != before || kr.pending != nil {
		t.Fatalf("a read is still in flight after the Esc timeout")
	}
	go func() { avail.Store(1); pw.Write([]byte(" ")) }()
	if got, err := kr.Read(); err != nil || got != KeySpace {
		t.Fatalf("next key = %v, %v; want KeySpace", got, err)
	}
}

type countReader struct {
	r io.Reader
	n *atomic.Int32
	// avail is the count of written-but-unread bytes the fake wait reports.
	avail *atomic.Int32
}

func (c countReader) Read(p []byte) (int, error) {
	c.n.Add(1)
	n, err := c.r.Read(p)
	if n > 0 {
		c.avail.Add(-int32(n))
	}
	return n, err
}
