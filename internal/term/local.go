package term

import (
	"os"

	"github.com/mherzog4/tandem/internal/ptywrap"
)

type localStream struct {
	sess *ptywrap.Session
}

func startLocal(argv []string, dir string, cols, rows uint16) (Stream, error) {
	if len(argv) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		argv = []string{shell}
	}
	sess, err := ptywrap.Start(argv, ptywrap.StartOptions{Dir: dir, Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	return &localStream{sess: sess}, nil
}

func (s *localStream) Output() <-chan []byte           { return s.sess.Output() }
func (s *localStream) WriteHost(p []byte) (int, error) { return s.sess.WriteHost(p) }
func (s *localStream) Resize(cols, rows uint16) error  { return s.sess.Resize(cols, rows) }
func (s *localStream) Wait() (int, error)              { return s.sess.Wait() }
func (s *localStream) Close() error                    { return s.sess.Close() }
