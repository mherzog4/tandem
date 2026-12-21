package term

import (
	"os"

	"github.com/mherzog4/tandem/internal/ptywrap"
	"github.com/mherzog4/tandem/internal/signer"
)

type localStream struct {
	sess *ptywrap.Session
	inj  *ptywrap.Injector
	sign *signer.Signer
}

func startLocal(argv []string, dir string, cols, rows uint16, sign *signer.Signer) (Stream, error) {
	if len(argv) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		argv = []string{shell}
	}
	inj := ptywrap.NewInjector(signer.NewVerifier(sign.Public()))
	sess, err := ptywrap.Start(argv, ptywrap.StartOptions{Dir: dir, Cols: cols, Rows: rows, Injector: inj})
	if err != nil {
		return nil, err
	}
	return &localStream{sess: sess, inj: inj, sign: sign}, nil
}

func (s *localStream) Output() <-chan []byte { return s.sess.Output() }

// WriteHost signs network-derived bytes and injects them through the
// host-local verifier. Direct PTY writes stay off this path.
func (s *localStream) WriteHost(p []byte) (int, error) {
	if s.inj == nil || s.sign == nil {
		return 0, ErrClosed
	}
	s.inj.Submit(s.sign.SignRaw(string(p)))
	return len(p), nil
}

func (s *localStream) Resize(cols, rows uint16) error { return s.sess.Resize(cols, rows) }
func (s *localStream) Wait() (int, error)             { return s.sess.Wait() }
func (s *localStream) Close() error                   { return s.sess.Close() }
