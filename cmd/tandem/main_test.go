package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveInstallPathMakesRelativeAbsolute(t *testing.T) {
	got, err := resolveInstallPath("relative-plugin")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("path %q is not absolute", got)
	}
	url, err := resolveInstallPath("https://github.com/example/plugin.git")
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/example/plugin.git" {
		t.Fatalf("git URL rewritten: %s", url)
	}
}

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
		{"ls\n", false, 2},           // Ctrl-J submits too
		{"ls\x0f", false, 2},         // Ctrl-O (operate-and-get-next)
		{"\x18\x05", false, 0},       // Ctrl-X Ctrl-E (edit-and-execute)
		{"\x1b\r", false, 1},         // ESC must not swallow the Enter after it
		{"\x1b[1;\rA", false, 0},     // a malformed CSI is itself checked
		{"\x1b[M\r!!", false, 0},     // a fake X10 report is itself checked
		{"ab\x1b[Z", false, 2},       // Shift-Tab switches the permission mode
		{"\x1b[A\x1a", false, 3},     // Ctrl-Z after an arrow
		{"a\x1b[1;2Z", false, 1},     // Shift-Tab with parameters
		{"\x1b[9;2u", false, 0},      // kitty-protocol Shift-Tab
		{"\x1b[M Zu", false, -1},     // X10 coordinates that look like Z/u
		{"\x1b[27;5;13~", false, 0},  // modifyOtherKeys Ctrl+Enter
		{"x\x1bOM", false, 1},        // keypad Enter (SS3 M)
		{"\x1b[13;2u", false, 0},     // kitty Shift+Enter
		{"\x1b[027;5;13~", false, 0}, // modifyOtherKeys with a leading zero
		{"\x1b[200~", false, 0},      // bracketed paste start
		{"\x1b[3;5;9~", false, 0},    // three params
		{"\x1bm", false, 0},          // Alt+M (a mode binding in some agents)
		{"\x1by", false, 0},          // Alt+Y
		{"\x1b\x7f\x1bb", false, -1}, // Alt+Backspace, Alt+B
		{"\x1b[3~\x1b[1;5C\x1bOP\x1b[I\x1b[<64;3;4M\x1bb", false, -1}, // delete, Ctrl-right, F1, focus, wheel, Alt-b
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

// TestEscCarry: split sequences are scanned whole, a guest change keeps
// only what already reached the agent, and an overlong partial is dropped.
func TestEscCarry(t *testing.T) {
	var c escCarry
	if d, s, held := c.next("ben", "ab\x1b["); d != "ab" || s != 0 || !held {
		t.Fatalf("hold: %q %d %v", d, s, held)
	}
	if d, s, _ := c.next("ben", "Z"); d != "\x1b[Z" || s != 0 {
		t.Fatalf("join: %q %d", d, s)
	}

	// A lone ESC goes out on timeout and is still scanned with "[Z",
	// even when another guest sends it.
	c.next("ben", "\x1b")
	if c.timeout() != "\x1b" || c.timeout() != "" {
		t.Fatal("lone ESC must go out once")
	}
	if d, s, _ := c.next("cy", "[Z"); d != "\x1b[Z" || s != 1 {
		t.Fatalf("sent prefix across guests: %q %d", d, s)
	}

	// An unsent partial from one guest is not glued onto another's keys.
	c.next("ben", "\x1b[1;")
	if d, s, _ := c.next("cy", "2Z"); d != "2Z" || s != 0 {
		t.Fatalf("unsent partial crossed guests: %q %d", d, s)
	}

	// Overlong partial: unsent bytes dropped, the sent ESC kept open.
	c = escCarry{}
	c.next("ben", "\x1b")
	c.timeout()
	long := "[" + strings.Repeat("1;", 40)
	if d, s, held := c.next("ben", long); d != "" || s != 0 || !held || c.buf != "\x1b" || c.sent != 1 {
		t.Fatalf("overlong: %q %d %v carry %q/%d", d, s, held, c.buf, c.sent)
	}
}
