package ptywrap

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// Session is a detached PTY: the child runs without taking over the
// host process's terminal. The serve daemon uses one Session per live
// wrapped CLI agent so many sessions can run at once.
type Session struct {
	cmd  *exec.Cmd
	ptmx *os.File

	out  chan []byte
	done chan struct{}

	mu       sync.Mutex
	exitCode int
	waitErr  error
	closed   bool
}

// StartOptions tune a detached session.
type StartOptions struct {
	Dir      string
	Cols     uint16
	Rows     uint16
	Injector *Injector
	Env      []string
}

// Start launches argv in a new PTY and returns immediately. Output is
// delivered on Output(); Wait blocks until the child exits.
func Start(argv []string, opts StartOptions) (*Session, error) {
	if len(argv) == 0 {
		return nil, errEmptyArgv
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	cols, rows := opts.Cols, opts.Rows
	if cols == 0 {
		cols = 120
	}
	if rows == 0 {
		rows = 40
	}
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	s := &Session{
		cmd:  cmd,
		ptmx: ptmx,
		out:  make(chan []byte, 64),
		done: make(chan struct{}),
	}
	if opts.Injector != nil {
		go opts.Injector.serve(ptmx)
	}
	go s.readLoop()
	return s, nil
}

var errEmptyArgv = errString("empty argv")

type errString string

func (e errString) Error() string { return string(e) }

func (s *Session) readLoop() {
	defer close(s.done)
	defer close(s.out)
	buf := make([]byte, 4096)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			select {
			case s.out <- chunk:
			default:
				// Slow consumer: drop rather than stall the PTY.
			}
		}
		if err != nil {
			break
		}
	}
	err := s.cmd.Wait()
	s.mu.Lock()
	s.waitErr = err
	if err == nil {
		s.exitCode = 0
	} else if ee, ok := err.(*exec.ExitError); ok {
		s.exitCode = ee.ExitCode()
	} else {
		s.exitCode = -1
	}
	s.mu.Unlock()
	_ = s.ptmx.Close()
}

// Output is the live PTY byte stream. Closed when the child exits.
func (s *Session) Output() <-chan []byte { return s.out }

// WriteHost writes host-originated bytes to the child's stdin. Network
// input must go through the signed Injector, never this method.
func (s *Session) WriteHost(p []byte) (int, error) {
	return s.ptmx.Write(p)
}

// Resize updates the PTY window.
func (s *Session) Resize(cols, rows uint16) error {
	return pty.Setsize(s.ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

// Wait blocks until the child exits and returns its code.
func (s *Session) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.waitErr.(*exec.ExitError); ok {
		return s.exitCode, nil
	}
	return s.exitCode, s.waitErr
}

// Close kills the child's process group, closes the PTY master so a
// surviving background job cannot keep the reader blocked, and waits
// a bounded time for teardown.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ptmx := s.ptmx
	s.mu.Unlock()
	if s.cmd.Process != nil {
		pid := s.cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = s.cmd.Process.Kill()
	}
	if ptmx != nil {
		_ = ptmx.Close()
	}
	done := make(chan struct{})
	go func() {
		_, _ = s.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

// Pid is the child's process id, or 0.
func (s *Session) Pid() int {
	if s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Discard is a helper for tests that only care about exit.
func Discard(r <-chan []byte) {
	for range r {
	}
}

// Copy drains Output into w until the session ends.
func (s *Session) Copy(w io.Writer) {
	for chunk := range s.out {
		_, _ = w.Write(chunk)
	}
}
