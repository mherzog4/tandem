// Package trigger runs host-installed scripts on session events, so an
// engineer can automate the edges of a pairing session: add a
// Co-Authored-By trailer when a guest joins, pause music, post to a
// channel, snapshot a branch when the session ends.
//
// Layout: <dir>/<pack>/<event>, where <dir> is $TANDEM_TRIGGERS_DIR or
// ~/.tandem/triggers, <pack> is any folder name, and <event> is an
// executable file named after one of the Event constants. Every pack
// that has a script for the event runs.
//
// Security: only the host installs scripts, and no guest message can
// start one with arbitrary arguments; guests can only cause the fixed
// guest-joined/left events by joining or leaving. The environment never
// carries the join URL: its # fragment is the session key.
package trigger

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type Event string

const (
	SessionStarted Event = "session-started"
	GuestJoined    Event = "guest-joined"
	GuestLeft      Event = "guest-left"
	SessionEnded   Event = "session-ended"
)

// Timeout bounds each script so a hung trigger can't pin a goroutine
// (or, for session-ended, hold the host's exit) forever.
var Timeout = 10 * time.Second

// Dir returns the triggers root: $TANDEM_TRIGGERS_DIR, else ~/.tandem/triggers.
func Dir() string {
	if d := os.Getenv("TANDEM_TRIGGERS_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".tandem", "triggers")
}

// Scripts lists the executable scripts for ev under dir, in pack order.
func Scripts(dir string, ev Event) []string {
	if dir == "" {
		return nil
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*", string(ev)))
	var out []string
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			out = append(out, m)
		}
	}
	return out
}

// Run starts every script for ev with env added as TANDEM_* variables
// (keys are given without the prefix) and TANDEM_EVENT set. Scripts run
// in the host's working directory, with output discarded so they never
// paint over the agent's TUI. Run returns a channel closed when all
// scripts have exited or timed out; callers that must not exit first
// (session-ended) wait on it, others ignore it.
func Run(dir string, ev Event, env map[string]string) <-chan struct{} {
	done := make(chan struct{})
	scripts := Scripts(dir, ev)
	if len(scripts) == 0 {
		close(done)
		return done
	}
	vars := append(os.Environ(), "TANDEM_EVENT="+string(ev))
	for k, v := range env {
		vars = append(vars, "TANDEM_"+k+"="+v)
	}
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		// ponytail: scripts in one event run sequentially; parallelize if packs grow slow.
		for _, s := range scripts {
			cmd := exec.CommandContext(ctx, s)
			cmd.Env = vars
			_ = cmd.Run() // a failing trigger must never affect the session
		}
	}()
	return done
}
