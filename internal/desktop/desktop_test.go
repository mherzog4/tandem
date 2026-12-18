package desktop

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseRejectsHostileInput(t *testing.T) {
	bad := []string{
		`{"t":"move","x":1.5,"y":0}`,
		`{"t":"down","x":0.5,"y":0.5,"button":7}`,
		`{"t":"key","code":"PowerOff","down":true}`,
		`{"t":"exec","x":0}`,
		`not json`,
		`{"t":"wheel","dy":99999}`,
	}
	for _, s := range bad {
		if _, err := Parse(s); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	if _, err := Parse(`{"t":"key","code":"KeyA","down":true,"meta":true}`); err != nil {
		t.Fatal(err)
	}
}

func TestTextForGuard(t *testing.T) {
	type tc struct {
		e    Event
		want string
	}
	for _, c := range []tc{
		{Event{T: "key", Code: "KeyR", Down: true}, "r"},
		{Event{T: "key", Code: "KeyR", Down: true, Shift: true}, "R"},
		{Event{T: "key", Code: "Digit1", Down: true, Shift: true}, "!"},
		{Event{T: "key", Code: "Minus", Down: true}, "-"},
		{Event{T: "key", Code: "KeyC", Down: true, Meta: true}, ""}, // shortcut, not text
		{Event{T: "key", Code: "KeyR", Down: false}, ""},
	} {
		if got := c.e.Text(); got != c.want {
			t.Errorf("%+v -> %q, want %q", c.e, got, c.want)
		}
	}
	for _, e := range []Event{
		{T: "key", Code: "Enter", Down: true},
		{T: "key", Code: "KeyJ", Down: true, Ctrl: true},
		{T: "key", Code: "KeyM", Down: true, Ctrl: true},
		{T: "key", Code: "KeyO", Down: true, Ctrl: true},
		{T: "key", Code: "KeyX", Down: true, Ctrl: true, Shift: true},
		{T: "key", Code: "Tab", Down: true, Shift: true},
	} {
		if !e.IsSubmit() {
			t.Errorf("submit not recognized: %+v", e)
		}
	}
	for _, e := range []Event{
		{T: "key", Code: "KeyJ", Down: true},
		{T: "key", Code: "Enter"}, // key up
		{T: "down", Button: 1},
		{T: "key", Code: "Tab", Down: true},
	} {
		if e.IsSubmit() {
			t.Errorf("not a submit: %+v", e)
		}
	}
	if !(Event{T: "down", Button: 1}).Unguardable() || !(Event{T: "key", Code: "KeyV", Down: true, Meta: true}).Unguardable() ||
		(Event{T: "key", Code: "KeyA", Down: true, Shift: true}).Unguardable() || (Event{T: "move"}).Unguardable() {
		t.Fatal("Unguardable classification wrong")
	}
}

func TestXdotoolLines(t *testing.T) {
	cases := map[string]Event{
		"mousemove 959 539 mousedown 3": {T: "down", X: 0.5, Y: 0.5, Button: 2},
		"click --repeat 3 5":            {T: "wheel", DY: 100},
		"key shift+ctrl+t":              {T: "key", Code: "KeyT", Down: true, Ctrl: true, Shift: true},
		"keyup t":                       {T: "key", Code: "KeyT", Ctrl: true}, // never releases (or holds) ctrl
		"keydown t":                     {T: "key", Code: "KeyT", Down: true},
		"keyup Return":                  {T: "key", Code: "Enter"},
	}
	for want, e := range cases {
		if got := xdotoolLine(e, 1920, 1080); got != want {
			t.Errorf("%+v -> %q, want %q", e, got, want)
		}
	}
}

// TestHelperProtocolAndRelease: a custom helper receives JSON lines, and
// ReleaseAll lets go of a button held when control is revoked.
func TestHelperProtocolAndRelease(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "events")
	helper := filepath.Join(dir, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat > "+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TANDEM_DESKTOP_HELPER", helper)
	d, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Send(Event{T: "down", X: 0.25, Y: 0.75, Button: 0})
	_ = d.Send(Event{T: "key", Code: "KeyA", Down: true})
	d.Close() // releases the held button and key, then stops the helper

	var lines []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if f, err := os.Open(out); err == nil {
			lines = nil
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
			f.Close()
			if len(lines) >= 4 {
				break
			}
		}
	}
	if len(lines) != 4 || !strings.Contains(lines[0], `"t":"down"`) || !strings.Contains(lines[2], `"t":"up"`) || !strings.Contains(lines[2], `"x":0.25`) ||
		!strings.Contains(lines[3], `"code":"KeyA","down":false`) {
		t.Fatalf("helper got %q", lines)
	}
}

// TestRunsLine: only keys that run the line clear the guard's buffer, so
// "rm -r" Ctrl-X "f /" Enter is checked as one line.
func TestRunsLine(t *testing.T) {
	runs := []Event{{T: "key", Code: "Enter", Down: true}, {T: "key", Code: "KeyJ", Down: true, Ctrl: true}, {T: "key", Code: "KeyM", Down: true, Ctrl: true}}
	keeps := []Event{{T: "key", Code: "KeyX", Down: true, Ctrl: true}, {T: "key", Code: "Tab", Down: true, Shift: true}, {T: "key", Code: "KeyO", Down: true, Ctrl: true}}
	for _, e := range runs {
		if !e.RunsLine() {
			t.Errorf("should run the line: %+v", e)
		}
	}
	for _, e := range keeps {
		if e.RunsLine() || !e.IsSubmit() {
			t.Errorf("should be checked but keep the line: %+v", e)
		}
	}
}
