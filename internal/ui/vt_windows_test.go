package ui

import "testing"

func TestRecordIsKeyPress(t *testing.T) {
	cases := []struct {
		name string
		rec  inputRecord
		want bool
	}{
		{"key down with char", inputRecord{EventType: 1, KeyDown: 1, Char: 0x1b, VKey: 0x1b}, true},
		{"key up", inputRecord{EventType: 1, KeyDown: 0, Char: 'a'}, false},
		{"focus", inputRecord{EventType: 0x10}, false},
		{"mouse", inputRecord{EventType: 2}, false},
		{"resize", inputRecord{EventType: 4}, false},
		{"arrow down has no char", inputRecord{EventType: 1, KeyDown: 1, VKey: 0x28}, true},
		{"bare shift", inputRecord{EventType: 1, KeyDown: 1, VKey: 0x10}, false},
	}
	for _, c := range cases {
		if got := recordIsKeyPress(c.rec); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
