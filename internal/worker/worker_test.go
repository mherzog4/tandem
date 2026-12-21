package worker

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"os"
	"path/filepath"

	"github.com/mherzog4/tandem/internal/model"
)

func TestStartPreloadsMarkdownOnlyBoard(t *testing.T) {
	dir := t.TempDir()
	md := "# Domain model\n\n## Domain Events (process order)\n\n- Claim Filed\n"
	if err := os.WriteFile(filepath.Join(dir, "DOMAIN.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager("")
	defer m.CloseAll()
	lv, err := m.Start(model.Session{ID: "md", Command: []string{"sh", "-c", "sleep 0.2"}, Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	cards := lv.Board.Cards()
	if len(cards) != 1 || cards[0].Text != "Claim Filed" {
		t.Fatalf("markdown-only preload = %+v", cards)
	}
}

func TestStartRejectsEscapingDomainYAML(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "domain.yaml"), []byte("version: 1\nevents:\n  - id: \"x\"\n    name: \"Secret\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "domain.yaml"), filepath.Join(dir, "domain.yaml")); err != nil {
		t.Fatal(err)
	}
	m := NewManager("")
	defer m.CloseAll()
	lv, err := m.Start(model.Session{ID: "esc", Command: []string{"sh", "-c", "sleep 0.2"}, Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(lv.Board.Cards()) != 0 {
		t.Fatalf("escaped yaml was loaded: %+v", lv.Board.Cards())
	}
}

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

func TestSubscribeSeqNoOverlap(t *testing.T) {
	m := NewManager("")
	defer m.CloseAll()
	lv, err := m.Start(model.Session{ID: "s", Command: []string{"sh", "-c", "i=0; while [ $i -lt 12 ]; do printf 'N%02d\\n' $i; i=$((i+1)); sleep 0.03; done; sleep 0.2"}})
	if err != nil {
		t.Fatal(err)
	}
	waitOutput(t, lv, "N03")
	ch := lv.Subscribe()
	defer lv.Unsubscribe(ch)
	var got []byte
	var last uint64
	sawReplay := false
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("subscriber lagged during modest output")
			}
			raw, _ := base64.StdEncoding.DecodeString(ev.Data)
			switch ev.Type {
			case "replay":
				got = append([]byte(nil), raw...)
				last = ev.Seq
				sawReplay = true
			case "pty":
				if ev.Seq <= last {
					t.Fatalf("pty seq %d overlapped replay seq %d", ev.Seq, last)
				}
				got = append(got, raw...)
				last = ev.Seq
			}
			if strings.Contains(string(got), "N11") {
				if !sawReplay {
					t.Fatal("missing replay")
				}
				if string(got) != string(lv.Scrollback()) && !strings.Contains(string(lv.Scrollback()), string(got)) {
					// Live scroll may have grown by the time we compare.
					if !strings.HasPrefix(string(lv.Scrollback()), string(got)) && string(got) != string(lv.Scrollback()) {
						t.Fatalf("reconstructed %q scroll %q", got, lv.Scrollback())
					}
				}
				return
			}
		case <-deadline:
			t.Fatalf("timeout reconstructed=%q scroll=%q", got, lv.Scrollback())
		}
	}
}

func TestSubscribeDuringBurstDoesNotPanic(t *testing.T) {
	m := NewManager("")
	defer m.CloseAll()
	lv, err := m.Start(model.Session{ID: "s", Command: []string{"sh", "-c", "i=0; while [ $i -lt 80 ]; do printf 'B%03d\\n' $i; i=$((i+1)); done; sleep 0.3"}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		ch := lv.Subscribe()
		select {
		case ev, ok := <-ch:
			if !ok {
				lv.Unsubscribe(ch)
				continue
			}
			if ev.Type != "replay" {
				t.Fatalf("first event %s", ev.Type)
			}
		case <-time.After(time.Second):
			lv.Unsubscribe(ch)
			t.Fatal("subscribe produced no replay")
		}
		lv.Unsubscribe(ch)
		if strings.Contains(string(lv.Scrollback()), "B079") {
			return
		}
	}
	t.Fatal("burst did not finish")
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
