package worker

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/mherzog4/tandem/internal/model"
)

func TestStartTwoSessionsIsolated(t *testing.T) {
	m := NewManager("")
	defer m.CloseAll()
	a, err := m.Start(model.Session{ID: "a", Command: []string{"sh", "-c", "printf ALPHA; sleep 0.3"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Start(model.Session{ID: "b", Command: []string{"sh", "-c", "printf BRAVO; sleep 0.3"}})
	if err != nil {
		t.Fatal(err)
	}
	waitOutput(t, a, "ALPHA")
	waitOutput(t, b, "BRAVO")
	if strings.Contains(string(a.Scrollback()), "BRAVO") {
		t.Fatal("session A saw B's output")
	}
	if strings.Contains(string(b.Scrollback()), "ALPHA") {
		t.Fatal("session B saw A's output")
	}
}

func TestSubscribeReceivesReplayAndLive(t *testing.T) {
	m := NewManager("")
	defer m.CloseAll()
	lv, err := m.Start(model.Session{ID: "s", Command: []string{"sh", "-c", "printf first; sleep 0.4; printf second"}})
	if err != nil {
		t.Fatal(err)
	}
	waitOutput(t, lv, "first")
	ch := lv.Subscribe()
	defer lv.Unsubscribe(ch)
	deadline := time.After(3 * time.Second)
	sawReplay, sawSecond := false, false
	for !sawSecond {
		select {
		case ev := <-ch:
			raw, _ := base64.StdEncoding.DecodeString(ev.Data)
			if ev.Type == "replay" && strings.Contains(string(raw), "first") {
				sawReplay = true
			}
			if strings.Contains(string(raw), "second") {
				sawSecond = true
			}
		case <-deadline:
			t.Fatalf("replay=%v second=%v scroll=%q", sawReplay, sawSecond, lv.Scrollback())
		}
	}
	if !sawReplay {
		t.Fatal("late subscriber missed replay")
	}
}

func TestStopEndsSession(t *testing.T) {
	m := NewManager("")
	lv, err := m.Start(model.Session{ID: "s", Command: []string{"sh", "-c", "sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	m.Stop("s")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if lv.Status().Status == "exited" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("session did not exit after stop")
}

func waitOutput(t *testing.T, lv *Live, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(string(lv.Scrollback()), want) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("missing %q in %q", want, lv.Scrollback())
}
