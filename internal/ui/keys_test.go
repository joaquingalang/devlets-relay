package ui

import (
	"io"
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
