package main

import (
	"strings"
	"testing"
)

func TestContainsSubmitKey(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{name: "plain text", in: []byte("hello"), want: false},
		{name: "carriage return", in: []byte{'\r'}, want: true},
		{name: "line feed", in: []byte{'\n'}, want: true},
		{name: "mixed chunk", in: []byte("prompt\rnext"), want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := containsSubmitKey(tc.in); got != tc.want {
				t.Fatalf("containsSubmitKey(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestTitleSafeStripsEscapes(t *testing.T) {
	if got := titleSafe("🔥\x07\x1b]0;pwned\u009c"); got != "🔥]0;pwned" {
		t.Fatalf("got %q", got)
	}
	if got := titleSafe(strings.Repeat("a", 80)); len(got) != 64 {
		t.Fatalf("not capped: %d", len(got))
	}
}

func TestSubmitKeyIndex(t *testing.T) {
	cases := []struct {
		data     string
		approval bool
		want     int
	}{
		{"ls\r", false, 2},
		{"ls", false, -1},
		{"1", false, -1},
		{"1", true, 0},
		{"\x1b[<0;12;3M", true, -1}, // SGR mouse report: digits inside must not count
		{"\x1b[A\r", false, 3},
		{"x\x1bOAy", true, 4},
		{"\x1b[M 1y", true, -1}, // X10 mouse: raw coordinate bytes must not count
		{"\x1b[M 1y\r", false, 6},
		{"ls\n", false, 2},       // Ctrl-J submits too
		{"ls\x0f", false, 2},     // Ctrl-O (operate-and-get-next)
		{"\x18\x05", false, 0},   // Ctrl-X Ctrl-E (edit-and-execute)
		{"\x1b\r", false, 1},     // ESC must not swallow the Enter after it
		{"\x1b[1;\rA", false, 4}, // nor a malformed CSI hide one
		{"\x1b[M\r!!", false, 3}, // nor a fake X10 mouse report
		{"ab\x1b[Z", false, 2},   // Shift-Tab switches the permission mode
		{"\x1b[A\x1a", false, 3}, // Ctrl-Z after an arrow
		{"a\x1b[1;2Z", false, 1}, // Shift-Tab with parameters
		{"\x1b[9;2u", false, 0},  // kitty-protocol Shift-Tab
		{"\x1b[M Zu", false, -1}, // X10 coordinates that look like Z/u
	}
	for _, c := range cases {
		if got := submitKeyIndex(c.data, c.approval); got != c.want {
			t.Errorf("submitKeyIndex(%q, %v) = %d, want %d", c.data, c.approval, got, c.want)
		}
	}
}

// TestEscPending: an unfinished escape sequence at the end of a burst is
// held for the next one, so "ESC [" + "Z" can't slip past the scanner.
func TestEscPending(t *testing.T) {
	for in, want := range map[string]int{
		"ls":         -1,
		"ls\x1b":     2,
		"ls\x1b[":    2,
		"ls\x1b[1;2": 2,
		"\x1bO":      0,
		"\x1b[M ":    0, // X10 report missing bytes
		"\x1b[M !!":  -1,
		"\x1b[A":     -1,
		"\x1b[Ax":    -1,
		"\x1bOA":     -1,
	} {
		if got := escPending(in); got != want {
			t.Errorf("escPending(%q) = %d, want %d", in, got, want)
		}
	}
}
