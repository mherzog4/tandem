package term

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mherzog4/tandem/internal/machine"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/term/sshtest"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestLocalTerminalIOAndScrollback(t *testing.T) {
	m := NewManager(Options{})
	t.Cleanup(m.CloseAll)
	lv, err := m.Start(StartSpec{
		Meta:  model.Terminal{Name: "local"},
		Shell: []string{"/bin/sh", "-c", "printf 'LOCAL-READY\\n'; cat"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, lv, "LOCAL-READY")
	if err := lv.WriteHost([]byte("hello-local\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, lv, "hello-local")

	ch := lv.Subscribe()
	defer lv.Unsubscribe(ch)
	ev := <-ch
	if ev.Type != "replay" || ev.Seq == 0 {
		t.Fatalf("replay %+v", ev)
	}
}

func TestSSHTerminalAttachIOResizeAndHostKey(t *testing.T) {
	srv := sshtest.Start(t)
	target := machine.Target{
		Host: srv.Host, Port: srv.Port, User: srv.User,
		IdentityFile: srv.Identity, KnownHosts: srv.KnownHosts,
	}
	if err := machine.Validate(&target); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DialTimeout: 3 * time.Second})
	t.Cleanup(m.CloseAll)
	lv, err := m.Start(StartSpec{Meta: model.Terminal{Name: "ssh", Cols: 100, Rows: 30}, Target: &target})
	if err != nil {
		t.Fatal(err)
	}
	if err := lv.WriteHost([]byte("printf 'SSH-READY\\n'\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, lv, "SSH-READY")
	if err := lv.Resize(90, 28); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cols, rows := srv.LastSize()
		if cols == 90 && rows == 28 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cols, rows := srv.LastSize()
	if cols != 90 || rows != 28 {
		t.Fatalf("resize = %dx%d", cols, rows)
	}

	// Detach is just unsubscribing; the PTY stays up and a new
	// subscriber receives the scrollback snapshot.
	ch1 := lv.Subscribe()
	<-ch1
	lv.Unsubscribe(ch1)
	if err := lv.WriteHost([]byte("printf 'AFTER-DETACH\\n'\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, lv, "AFTER-DETACH")
	ch2 := lv.Subscribe()
	defer lv.Unsubscribe(ch2)
	replay := <-ch2
	if replay.Type != "replay" {
		t.Fatalf("reconnect %+v", replay)
	}
	if !strings.Contains(string(lv.Scrollback()), "AFTER-DETACH") {
		t.Fatalf("scrollback missed detach output: %q", lv.Scrollback())
	}
}

func TestSSHHostKeyRejection(t *testing.T) {
	srv := sshtest.Start(t)
	other := sshtest.Start(t)
	target := machine.Target{
		Host: srv.Host, Port: srv.Port, User: srv.User,
		IdentityFile: srv.Identity, KnownHosts: other.KnownHosts,
	}
	if err := machine.Validate(&target); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DialTimeout: 3 * time.Second})
	t.Cleanup(m.CloseAll)
	_, err := m.Start(StartSpec{Meta: model.Terminal{Name: "badkey"}, Target: &target})
	if err == nil {
		t.Fatal("accepted a host key that is not in known_hosts")
	}
}

func TestLocalCloseDoesNotHangOnBackgroundJob(t *testing.T) {
	m := NewManager(Options{})
	t.Cleanup(m.CloseAll)
	lv, err := m.Start(StartSpec{
		Meta:  model.Terminal{Name: "bg"},
		Shell: []string{"/bin/sh", "-c", "trap '' HUP; sleep 30 & wait"},
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		lv.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("local terminal Close hung on a background job")
	}
}

func TestSSHStartupDeadlineAfterAuth(t *testing.T) {
	srv := sshtest.StartStall(t)
	target := machine.Target{
		Host: srv.Host, Port: srv.Port, User: srv.User,
		IdentityFile: srv.Identity, KnownHosts: srv.KnownHosts,
	}
	if err := machine.Validate(&target); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DialTimeout: 400 * time.Millisecond})
	t.Cleanup(m.CloseAll)
	started := time.Now()
	_, err := m.Start(StartSpec{Meta: model.Terminal{Name: "stall"}, Target: &target})
	if err == nil {
		t.Fatal("stalled SSH setup succeeded")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("startup hung for %s", time.Since(started))
	}
}

func TestSSHClientClosesAfterShellExit(t *testing.T) {
	srv := sshtest.Start(t)
	target := machine.Target{
		Host: srv.Host, Port: srv.Port, User: srv.User,
		IdentityFile: srv.Identity, KnownHosts: srv.KnownHosts,
	}
	if err := machine.Validate(&target); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DialTimeout: 3 * time.Second})
	t.Cleanup(m.CloseAll)
	lv, err := m.Start(StartSpec{Meta: model.Terminal{Name: "exit"}, Target: &target})
	if err != nil {
		t.Fatal(err)
	}
	if err := lv.WriteHost([]byte("printf 'BYE\\n'\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, lv, "BYE")
	if err := lv.WriteHost([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lv.Done():
	case <-time.After(3 * time.Second):
		t.Fatalf("shell did not exit: %q", lv.Scrollback())
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && srv.ActiveConns() != 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.ActiveConns() != 0 {
		t.Fatalf("SSH connection still open after shell exit: %d", srv.ActiveConns())
	}
}

func TestSSHUnreachableHostTimesOutWithoutBlockingList(t *testing.T) {
	addr, closeFn := sshtest.StartSilent(t)
	defer closeFn()
	host, port := splitHostPort(t, addr)
	id := sshtestIdentity(t)
	kh := t.TempDir() + "/known_hosts"
	// A dummy known_hosts entry is enough to pass path checks; the
	// handshake never completes, so host-key verification is not reached.
	if err := writeDummyKnownHosts(kh, addr); err != nil {
		t.Fatal(err)
	}
	target := machine.Target{Host: host, Port: port, User: "tandem", IdentityFile: id, KnownHosts: kh}
	if err := machine.Validate(&target); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DialTimeout: 400 * time.Millisecond})
	t.Cleanup(m.CloseAll)

	started := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := m.Start(StartSpec{Meta: model.Terminal{Name: "hang"}, Target: &target})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	_ = m.List()
	if time.Since(started) > 300*time.Millisecond {
		t.Fatal("List blocked while SSH handshake was outstanding")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("silent host succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dial did not time out")
	}
}

func waitFor(t *testing.T, lv *Live, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(string(lv.Scrollback()), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("missing %q in %q", want, lv.Scrollback())
}

func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, ok := strings.Cut(addr, ":")
	if !ok {
		t.Fatal(addr)
	}
	port := 0
	for _, c := range portStr {
		port = port*10 + int(c-'0')
	}
	return host, port
}

func sshtestIdentity(t *testing.T) string {
	t.Helper()
	return sshtest.Start(t).Identity
}

func writeDummyKnownHosts(path, addr string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return err
	}
	line := knownhosts.Line([]string{addr}, signer.PublicKey())
	return os.WriteFile(path, []byte(line+"\n"), 0o600)
}
