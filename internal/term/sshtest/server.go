// Package sshtest is an in-process SSH server for terminal tests.
// It speaks real SSH, allocates a PTY, and runs a shell so attach,
// I/O, resize, and host-key checks exercise the production client.
package sshtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Server is a listening SSH daemon bound to 127.0.0.1.
type Server struct {
	Addr       string
	Host       string
	Port       int
	User       string
	HostKey    ssh.Signer
	HostPub    ssh.PublicKey
	ClientKey  ssh.Signer
	Identity   string
	KnownHosts string
	Dir        string

	ln         net.Listener
	cfg        *ssh.ServerConfig
	mu         sync.Mutex
	closed     bool
	lastW      int
	lastH      int
	stall      bool
	delay      time.Duration
	connCount  int
	activeConn int
}

// Start launches a server that accepts ClientKey for User. Files land
// in t.TempDir so identity and known_hosts paths are absolute.
func Start(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	hostSigner, _ := mustKey(t)
	clientSigner, clientPriv := mustKey(t)
	identity := filepath.Join(dir, "id_ed25519")
	writeKey(t, identity, clientPriv)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port := 0
	for _, c := range portStr {
		if c < '0' || c > '9' {
			break
		}
		port = port*10 + int(c-'0')
	}

	known := filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{ln.Addr().String()}, hostSigner.PublicKey())
	if err := os.WriteFile(known, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := clientSigner.PublicKey()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(want.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unknown public key")
		},
	}
	cfg.AddHostKey(hostSigner)

	s := &Server{
		Addr: ln.Addr().String(), Host: host, Port: port, User: "tandem",
		HostKey: hostSigner, HostPub: hostSigner.PublicKey(),
		ClientKey: clientSigner, Identity: identity, KnownHosts: known,
		Dir: dir, ln: ln, cfg: cfg,
	}
	go s.serve()
	t.Cleanup(s.Close)
	return s
}

// StartStall authenticates clients and then never opens a session
// channel, so client setup must hit its startup deadline.
func StartStall(t *testing.T) *Server {
	t.Helper()
	s := Start(t)
	s.mu.Lock()
	s.stall = true
	s.mu.Unlock()
	return s
}

// StartDelayed waits delay before accepting each session channel.
func StartDelayed(t *testing.T, delay time.Duration) *Server {
	t.Helper()
	s := Start(t)
	s.mu.Lock()
	s.delay = delay
	s.mu.Unlock()
	return s
}

// ConnCount is the number of accepted TCP connections still tracked
// loosely as successful SSH handshakes started.
func (s *Server) ConnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connCount
}

// StartSilent accepts TCP and never speaks SSH, so handshake times out.
func StartSilent(t *testing.T) (addr string, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				<-done
				_ = c.Close()
			}(c)
		}
	}()
	return ln.Addr().String(), func() {
		close(done)
		_ = ln.Close()
	}
}

// WriteKnownHosts writes a known_hosts file for addr and key.
func WriteKnownHosts(t *testing.T, path, addr string, key ssh.PublicKey) {
	t.Helper()
	line := knownhosts.Line([]string{addr}, key)
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *Server) ActiveConns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeConn
}

func (s *Server) handle(c net.Conn) {
	s.mu.Lock()
	s.activeConn++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.activeConn--
		s.mu.Unlock()
		_ = c.Close()
	}()
	_, chans, reqs, err := ssh.NewServerConn(c, s.cfg)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.connCount++
	stall := s.stall
	delay := s.delay
	s.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	if stall {
		time.Sleep(30 * time.Second)
		return
	}
	for newCh := range chans {
		if delay > 0 {
			time.Sleep(delay)
		}
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, requests)
	}
}

func (s *Server) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	var (
		ptmx *os.File
		cmd  *exec.Cmd
	)
	defer func() {
		if ptmx != nil {
			_ = ptmx.Close()
		}
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}()
	for req := range reqs {
		switch req.Type {
		case "pty-req":
			cols, rows := parsePtyReq(req.Payload)
			if cols == 0 {
				cols = 80
			}
			if rows == 0 {
				rows = 24
			}
			var err error
			cmd = exec.Command("/bin/sh")
			ptmx, err = pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
			if err != nil {
				_ = req.Reply(false, nil)
				return
			}
			s.mu.Lock()
			s.lastW, s.lastH = cols, rows
			s.mu.Unlock()
			_ = req.Reply(true, nil)
		case "shell":
			if ptmx == nil {
				_ = req.Reply(false, nil)
				return
			}
			_ = req.Reply(true, nil)
			go func() { _, _ = io.Copy(ch, ptmx) }()
			go func() { _, _ = io.Copy(ptmx, ch) }()
			go func() {
				err := cmd.Wait()
				status := uint32(0)
				if err != nil {
					if ee, ok := err.(*exec.ExitError); ok {
						status = uint32(ee.ExitCode())
					} else {
						status = 1
					}
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct {
					Status uint32
				}{status}))
				_ = ch.Close()
			}()
		case "window-change":
			cols, rows := parseWindow(req.Payload)
			if ptmx != nil && cols > 0 && rows > 0 {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
				s.mu.Lock()
				s.lastW, s.lastH = cols, rows
				s.mu.Unlock()
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

// LastSize is the last PTY size the server applied.
func (s *Server) LastSize() (cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastW, s.lastH
}

func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.ln.Close()
}

func parsePtyReq(p []byte) (cols, rows int) {
	if len(p) < 4 {
		return 0, 0
	}
	n := int(p[0])<<24 | int(p[1])<<16 | int(p[2])<<8 | int(p[3])
	if n < 0 || 4+n+8 > len(p) {
		return 0, 0
	}
	off := 4 + n
	cols = int(p[off])<<24 | int(p[off+1])<<16 | int(p[off+2])<<8 | int(p[off+3])
	rows = int(p[off+4])<<24 | int(p[off+5])<<16 | int(p[off+6])<<8 | int(p[off+7])
	return cols, rows
}

func parseWindow(p []byte) (cols, rows int) {
	if len(p) < 8 {
		return 0, 0
	}
	cols = int(p[0])<<24 | int(p[1])<<16 | int(p[2])<<8 | int(p[3])
	rows = int(p[4])<<24 | int(p[5])<<16 | int(p[6])<<8 | int(p[7])
	return cols, rows
}

func mustKey(t *testing.T) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, priv
}

func writeKey(t *testing.T, path string, priv ed25519.PrivateKey) {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}
