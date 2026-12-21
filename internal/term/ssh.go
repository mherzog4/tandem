package term

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/mherzog4/tandem/internal/machine"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

type sshStream struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   io.WriteCloser

	out  chan []byte
	done chan struct{}

	mu       sync.Mutex
	exitCode int
	waitErr  error
	closed   bool
}

func dialSSH(t machine.Target, cols, rows uint16, timeout time.Duration) (Stream, error) {
	if timeout <= 0 {
		timeout = DefaultDial
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cfg, agentConn, err := sshClientConfig(t, timeout)
	if err != nil {
		return nil, err
	}
	if agentConn != nil {
		defer func() { _ = agentConn.Close() }()
	}

	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", t.Addr())
	if err != nil {
		return nil, fmt.Errorf("ssh dial: %w", err)
	}
	deadline := time.Now().Add(timeout)
	_ = conn.SetDeadline(deadline)

	sshConn, chans, reqs, err := ssh.NewClientConn(conn, t.Addr(), cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake: %w", err)
	}
	// Keep the startup deadline through channel, PTY, and shell setup.
	// A server that authenticates and then stalls must not hang start.
	_ = conn.SetDeadline(deadline)
	client := ssh.NewClient(sshConn, chans, reqs)

	setupDone := make(chan struct{})
	defer close(setupDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-setupDone:
		}
	}()

	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ssh session: %w", err)
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("xterm-256color", int(rows), int(cols), modes); err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("ssh pty: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, err
	}
	// A PTY merges stderr into the terminal stream. A separate
	// StderrPipe never sees EOF on some servers and would pin readLoop.
	if err := session.Shell(); err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("ssh shell: %w", err)
	}
	if t.Cwd != "" {
		_, _ = io.WriteString(stdin, "cd -- "+shellQuote(t.Cwd)+"\n")
	}
	_ = conn.SetDeadline(time.Time{})

	s := &sshStream{
		client:  client,
		session: session,
		stdin:   stdin,
		out:     make(chan []byte, 64),
		done:    make(chan struct{}),
	}
	go s.readLoop(stdout)
	go s.keepalive()
	return s, nil
}

func sshClientConfig(t machine.Target, timeout time.Duration) (*ssh.ClientConfig, io.Closer, error) {
	kh, err := t.KnownHostsPath()
	if err != nil {
		return nil, nil, err
	}
	if _, err := os.Stat(kh); err != nil {
		return nil, nil, fmt.Errorf("known_hosts: %w", err)
	}
	cb, err := knownhosts.New(kh)
	if err != nil {
		return nil, nil, fmt.Errorf("known_hosts: %w", err)
	}

	var auths []ssh.AuthMethod
	var agentConn io.Closer
	if t.IdentityFile != "" {
		key, err := os.ReadFile(t.IdentityFile)
		if err != nil {
			return nil, nil, err
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, nil, machine.ErrIdentityParse
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	if t.UseAgent {
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" && t.IdentityFile == "" {
			return nil, nil, errors.New("SSH_AUTH_SOCK is not set and no identity file was configured")
		}
		if sock != "" {
			c, err := net.DialTimeout("unix", sock, timeout)
			if err != nil {
				if t.IdentityFile == "" {
					return nil, nil, fmt.Errorf("ssh agent: %w", err)
				}
			} else {
				agentConn = c
				ag := agent.NewClient(c)
				auths = append(auths, ssh.PublicKeysCallback(ag.Signers))
			}
		}
	}
	if len(auths) == 0 {
		return nil, nil, machine.ErrNoAuth
	}
	return &ssh.ClientConfig{
		User:            t.User,
		Auth:            auths,
		HostKeyCallback: cb,
		Timeout:         timeout,
	}, agentConn, nil
}

func (s *sshStream) readLoop(stdout io.Reader) {
	defer close(s.done)
	defer close(s.out)
	buf := make([]byte, 4096)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			select {
			case s.out <- chunk:
			default:
			}
		}
		if err != nil {
			break
		}
	}
	err := s.session.Wait()
	s.mu.Lock()
	s.waitErr = err
	if err == nil {
		s.exitCode = 0
	} else if ee, ok := err.(*ssh.ExitError); ok {
		s.exitCode = ee.ExitStatus()
	} else {
		s.exitCode = -1
	}
	sess := s.session
	client := s.client
	stdin := s.stdin
	s.closed = true
	s.mu.Unlock()
	// Close the transport after the shell exits. Do not call Close():
	// that waits on this reader's done channel.
	if stdin != nil {
		_ = stdin.Close()
	}
	if sess != nil {
		_ = sess.Close()
	}
	if client != nil {
		_ = client.Close()
	}
}

func (s *sshStream) keepalive() {
	t := time.NewTicker(keepaliveTick)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			s.mu.Lock()
			closed := s.closed
			client := s.client
			s.mu.Unlock()
			if closed || client == nil {
				return
			}
			_, _, err := client.SendRequest("keepalive@tandem", true, nil)
			if err != nil {
				return
			}
		}
	}
}

func (s *sshStream) Output() <-chan []byte { return s.out }

func (s *sshStream) WriteHost(p []byte) (int, error) {
	s.mu.Lock()
	stdin := s.stdin
	closed := s.closed
	s.mu.Unlock()
	if closed || stdin == nil {
		return 0, ErrClosed
	}
	return stdin.Write(p)
}

func (s *sshStream) Resize(cols, rows uint16) error {
	s.mu.Lock()
	sess := s.session
	closed := s.closed
	s.mu.Unlock()
	if closed || sess == nil {
		return ErrClosed
	}
	return sess.WindowChange(int(rows), int(cols))
}

func (s *sshStream) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.waitErr
}

func (s *sshStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	sess := s.session
	client := s.client
	stdin := s.stdin
	s.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if sess != nil {
		_ = sess.Close()
	}
	if client != nil {
		_ = client.Close()
	}
	_, _ = s.Wait()
	return nil
}

func shellQuote(s string) string {
	out := make([]byte, 0, len(s)+2)
	out = append(out, '\'')
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			out = append(out, '\'', '\\', '\'', '\'')
			continue
		}
		out = append(out, s[i])
	}
	out = append(out, '\'')
	return string(out)
}
