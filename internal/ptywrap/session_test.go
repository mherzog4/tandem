package ptywrap

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/mherzog4/tandem/internal/signer"
)

func TestStartCapturesOutputAndExit(t *testing.T) {
	s, err := Start([]string{"sh", "-c", "printf hello-detached; exit 9"}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		s.Copy(&buf)
		close(done)
	}()
	code, err := s.Wait()
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if code != 9 {
		t.Fatalf("exit = %d, want 9", code)
	}
	if !strings.Contains(buf.String(), "hello-detached") {
		t.Fatalf("output %q", buf.String())
	}
}

func TestStartInjectorWritesSignedInput(t *testing.T) {
	sign, err := signer.New()
	if err != nil {
		t.Fatal(err)
	}
	inj := NewInjector(signer.NewVerifier(sign.Public()))
	s, err := Start([]string{"sh", "-c", "read line; printf 'got:%s' \"$line\""}, StartOptions{Injector: inj})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	inj.Submit(sign.SignRaw("ping\n"))
	var buf bytes.Buffer
	deadline := time.After(3 * time.Second)
	for {
		select {
		case chunk, ok := <-s.Output():
			if !ok {
				if !strings.Contains(buf.String(), "got:ping") {
					t.Fatalf("output %q", buf.String())
				}
				return
			}
			buf.Write(chunk)
			if strings.Contains(buf.String(), "got:ping") {
				return
			}
		case <-deadline:
			t.Fatalf("timed out, output %q", buf.String())
		}
	}
}

func TestTwoSessionsIsolated(t *testing.T) {
	a, err := Start([]string{"sh", "-c", "printf AAA; sleep 0.2"}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Start([]string{"sh", "-c", "printf BBB; sleep 0.2"}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var ba, bb bytes.Buffer
	done := make(chan struct{}, 2)
	go func() { a.Copy(&ba); done <- struct{}{} }()
	go func() { b.Copy(&bb); done <- struct{}{} }()
	_, _ = a.Wait()
	_, _ = b.Wait()
	<-done
	<-done
	if !strings.Contains(ba.String(), "AAA") || strings.Contains(ba.String(), "BBB") {
		t.Fatalf("session A leaked: %q", ba.String())
	}
	if !strings.Contains(bb.String(), "BBB") || strings.Contains(bb.String(), "AAA") {
		t.Fatalf("session B leaked: %q", bb.String())
	}
}

func TestCloseDoesNotHangOnBackgroundJob(t *testing.T) {
	s, err := Start([]string{"sh", "-c", "trap '' HUP; sleep 30 & wait"}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		_ = s.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung while a background job held the PTY")
	}
}
