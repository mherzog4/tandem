// Package desktop drives the host machine's real mouse and keyboard for
// the guest holding control (Tuple-style full remote control), with no
// native app and no cgo:
//
//   - macOS: a long-running osascript (JXA) helper posts CoreGraphics
//     events. The terminal app running tandem needs Accessibility
//     permission (System Settings > Privacy & Security > Accessibility).
//   - Linux X11: `xdotool -` reads commands from stdin.
//   - TANDEM_DESKTOP_HELPER=/path runs any program that reads the JSON
//     event lines below on stdin (Wayland ydotool wrappers, tests).
//
// Coordinates arrive as fractions of the shared screen and map onto the
// main display. ponytail: main display only, US key layout; add a
// display picker and layout maps if pairs need them.
//
// Off by default: the host opts in with --desktop-control, then still
// has to pass control (Ctrl-]) to a guest.
package desktop

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Event is one input event from the controlling guest.
type Event struct {
	T      string  `json:"t"` // move | down | up | wheel | key
	X      float64 `json:"x"` // 0..1 across the shared screen
	Y      float64 `json:"y"`
	Button int     `json:"button"` // 0 left, 1 middle, 2 right (DOM numbering)
	DY     float64 `json:"dy"`     // wheel delta, pixels, positive = down
	Code   string  `json:"code"`   // DOM KeyboardEvent.code, e.g. "KeyA"
	Down   bool    `json:"down"`
	Shift  bool    `json:"shift"`
	Ctrl   bool    `json:"ctrl"`
	Alt    bool    `json:"alt"`
	Meta   bool    `json:"meta"`
}

// Parse decodes and validates one event from untrusted JSON.
func Parse(raw string) (Event, error) {
	var e Event
	if len(raw) > 512 || json.Unmarshal([]byte(raw), &e) != nil {
		return e, errors.New("bad event")
	}
	inUnit := func(v float64) bool { return v >= 0 && v <= 1 }
	switch e.T {
	case "move":
		if !inUnit(e.X) || !inUnit(e.Y) {
			return e, errors.New("position out of range")
		}
	case "down", "up":
		if !inUnit(e.X) || !inUnit(e.Y) || e.Button < 0 || e.Button > 2 {
			return e, errors.New("bad button event")
		}
	case "wheel":
		if e.DY < -2000 || e.DY > 2000 {
			return e, errors.New("wheel delta out of range")
		}
	case "key":
		if _, ok := keys[e.Code]; !ok {
			return e, errors.New("unsupported key")
		}
	default:
		return e, errors.New("unknown event type")
	}
	return e, nil
}

// key is one physical key: macOS virtual keycode, X11 keysym, and the
// characters it types (unshifted, shifted) for the guard's line buffer.
type key struct {
	mac       int
	x11       string
	low, high string
}

var keys = func() map[string]key {
	m := map[string]key{
		"Enter": {36, "Return", "\r", "\r"}, "Tab": {48, "Tab", "", ""}, "Space": {49, "space", " ", " "},
		"Backspace": {51, "BackSpace", "\x7f", "\x7f"}, "Escape": {53, "Escape", "", ""}, "Delete": {117, "Delete", "", ""},
		"Home": {115, "Home", "", ""}, "End": {119, "End", "", ""}, "PageUp": {116, "Prior", "", ""}, "PageDown": {121, "Next", "", ""},
		"ArrowLeft": {123, "Left", "", ""}, "ArrowRight": {124, "Right", "", ""}, "ArrowDown": {125, "Down", "", ""}, "ArrowUp": {126, "Up", "", ""},
		"Minus": {27, "minus", "-", "_"}, "Equal": {24, "equal", "=", "+"}, "BracketLeft": {33, "bracketleft", "[", "{"},
		"BracketRight": {30, "bracketright", "]", "}"}, "Backslash": {42, "backslash", "\\", "|"}, "Semicolon": {41, "semicolon", ";", ":"},
		"Quote": {39, "apostrophe", "'", "\""}, "Backquote": {50, "grave", "`", "~"}, "Comma": {43, "comma", ",", "<"},
		"Period": {47, "period", ".", ">"}, "Slash": {44, "slash", "/", "?"},
	}
	for l, kc := range map[string]int{"A": 0, "S": 1, "D": 2, "F": 3, "H": 4, "G": 5, "Z": 6, "X": 7, "C": 8, "V": 9, "B": 11, "Q": 12,
		"W": 13, "E": 14, "R": 15, "Y": 16, "T": 17, "O": 31, "U": 32, "I": 34, "P": 35, "L": 37, "J": 38, "K": 40, "N": 45, "M": 46} {
		m["Key"+l] = key{kc, strings.ToLower(l), strings.ToLower(l), l}
	}
	shifted := ")!@#$%^&*("
	for d, kc := range []int{29, 18, 19, 20, 21, 23, 22, 26, 28, 25} {
		ds := strconv.Itoa(d)
		m["Digit"+ds] = key{kc, ds, ds, shifted[d : d+1]}
	}
	for i, kc := range []int{122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111} {
		f := "F" + strconv.Itoa(i+1)
		m[f] = key{kc, f, "", ""}
	}
	return m
}()

// Text is what a key-down event types, for the guard's line buffer.
func (e Event) Text() string {
	k := keys[e.Code]
	if e.T != "key" || !e.Down || e.Ctrl || e.Alt || e.Meta {
		return ""
	}
	if e.Shift {
		return k.high
	}
	return k.low
}

// IsSubmit reports a key press that can run a line in a terminal or
// shell: Return, and Ctrl-J/M/O/X (LF, CR, operate-and-get-next, and the
// edit-and-execute prefix), with or without other modifiers.
func (e Event) IsSubmit() bool {
	if e.T != "key" || !e.Down {
		return false
	}
	switch e.Code {
	case "Enter":
		return true
	case "KeyJ", "KeyM", "KeyO", "KeyX", "KeyZ":
		return e.Ctrl
	case "Tab":
		return e.Shift // back-tab switches an agent's permission mode
	}
	return false
}

// RunsLine reports a key that runs the current line, after which the
// shell's input line is empty: Return, Ctrl-J, Ctrl-M.
func (e Event) RunsLine() bool {
	return e.T == "key" && e.Down && (e.Code == "Enter" || (e.Ctrl && (e.Code == "KeyJ" || e.Code == "KeyM")))
}

// IsPaste reports a paste shortcut (Ctrl-V or Cmd-V).
func (e Event) IsPaste() bool {
	return e.T == "key" && e.Down && e.Code == "KeyV" && (e.Ctrl || e.Meta)
}

// Unguardable reports an event whose effect the guard can't read from
// typed text: a mouse button (a click can press "Run" or paste a line)
// or a shortcut with Ctrl, Alt, or Meta. --strict-control halts these.
func (e Event) Unguardable() bool {
	return e.T == "down" || e.T == "up" || (e.T == "key" && e.Down && (e.Ctrl || e.Alt || e.Meta))
}

//go:embed mac.js
var macScript string

// Driver feeds events to the OS helper.
type Driver struct {
	mu       sync.Mutex
	w        io.WriteCloser
	cmd      *exec.Cmd
	format   func(Event) string
	pressed  map[int]bool    // mouse buttons held down
	keysDown map[string]bool // plain keys held down (DOM code)
	x, y     float64
	tmp      string
}

// Start launches the helper for this OS.
func Start() (*Driver, error) {
	d := &Driver{pressed: map[int]bool{}, keysDown: map[string]bool{}}
	switch helper := os.Getenv("TANDEM_DESKTOP_HELPER"); {
	case helper != "":
		d.cmd = exec.Command(helper)
		d.format = jsonLine
	case runtime.GOOS == "darwin":
		f, err := os.CreateTemp("", "tandem-desktop-*.js")
		if err != nil {
			return nil, err
		}
		if _, err := f.WriteString(macScript); err != nil {
			f.Close()
			return nil, err
		}
		f.Close()
		d.tmp = f.Name()
		d.cmd = exec.Command("/usr/bin/osascript", "-l", "JavaScript", d.tmp)
		d.format = func(e Event) string { e.Code = strconv.Itoa(keys[e.Code].mac); return jsonLine(e) }
	case runtime.GOOS == "linux":
		path, err := exec.LookPath("xdotool")
		if err != nil {
			return nil, errors.New("desktop control on Linux needs xdotool (X11); install it, or set TANDEM_DESKTOP_HELPER")
		}
		out, err := exec.Command(path, "getdisplaygeometry").Output()
		var w, h int
		if err != nil || func() bool { _, e := fmt.Sscan(string(out), &w, &h); return e != nil }() || w <= 0 || h <= 0 {
			return nil, errors.New("xdotool could not read the display size (is DISPLAY set?)")
		}
		d.cmd = exec.Command(path, "-")
		d.format = func(e Event) string { return xdotoolLine(e, w, h) }
	default:
		return nil, fmt.Errorf("desktop control is not supported on %s; set TANDEM_DESKTOP_HELPER", runtime.GOOS)
	}
	w, err := d.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	d.cmd.Stdout = io.Discard
	d.cmd.Stderr = io.Discard // never paint over the agent's TUI
	if err := d.cmd.Start(); err != nil {
		return nil, err
	}
	d.w = w
	return d, nil
}

// Send performs one event.
func (d *Driver) Send(e Event) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch e.T {
	case "move", "down", "up":
		d.x, d.y = e.X, e.Y
	}
	switch e.T {
	case "down":
		d.pressed[e.Button] = true
	case "up":
		delete(d.pressed, e.Button)
	case "key":
		if e.Down && !e.Ctrl && !e.Alt && !e.Meta {
			d.keysDown[e.Code] = true
		} else if !e.Down {
			delete(d.keysDown, e.Code)
		}
	}
	line := d.format(e)
	if line == "" {
		return nil
	}
	_, err := io.WriteString(d.w, line+"\n")
	return err
}

// ReleaseAll lets go of any mouse button the guest still holds, so
// revoking control mid-drag can't leave a button stuck down.
func (d *Driver) ReleaseAll() {
	d.mu.Lock()
	held := make([]int, 0, len(d.pressed))
	for b := range d.pressed {
		held = append(held, b)
	}
	x, y := d.x, d.y
	keys := make([]string, 0, len(d.keysDown))
	for k := range d.keysDown {
		keys = append(keys, k)
	}
	d.mu.Unlock()
	for _, b := range held {
		_ = d.Send(Event{T: "up", Button: b, X: x, Y: y})
	}
	for _, k := range keys {
		_ = d.Send(Event{T: "key", Code: k})
	}
}

// Close stops the helper.
func (d *Driver) Close() {
	d.ReleaseAll()
	_ = d.w.Close()
	// The helper should exit on EOF; never let a stuck one hang tandem's
	// exit.
	done := make(chan struct{})
	go func() { _ = d.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = d.cmd.Process.Kill()
		<-done
	}
	if d.tmp != "" {
		_ = os.Remove(d.tmp)
	}
}

func jsonLine(e Event) string {
	b, _ := json.Marshal(e)
	return string(b)
}

// xdotoolLine renders one event as an xdotool command.
func xdotoolLine(e Event, w, h int) string {
	px := func() string { return fmt.Sprintf("mousemove %d %d", int(e.X*float64(w-1)), int(e.Y*float64(h-1))) }
	btn := [...]int{1, 2, 3}
	switch e.T {
	case "move":
		return px()
	case "down":
		return fmt.Sprintf("%s mousedown %d", px(), btn[e.Button])
	case "up":
		return fmt.Sprintf("%s mouseup %d", px(), btn[e.Button])
	case "wheel":
		b := 5
		if e.DY < 0 {
			b = 4
		}
		n := int(abs(e.DY)/40) + 1
		return fmt.Sprintf("click --repeat %d %d", n, b)
	case "key":
		sym := keys[e.Code].x11
		chord := e.Ctrl || e.Alt || e.Meta || (e.Shift && e.Down)
		if !e.Down {
			return "keyup " + sym // never a modifier: those are only pressed inside a chord
		}
		for _, m := range []struct {
			on   bool
			name string
		}{{e.Meta, "super"}, {e.Alt, "alt"}, {e.Ctrl, "ctrl"}, {e.Shift, "shift"}} {
			if m.on {
				sym = m.name + "+" + sym
			}
		}
		if chord {
			// Press and release modifiers with the key in one step, so
			// no modifier stays held for later events to inherit.
			return "key " + sym
		}
		return "keydown " + sym
	}
	return ""
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
