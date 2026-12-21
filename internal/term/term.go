// Package term runs persistent detached terminals bound to a place.
// A terminal survives browser disconnects. Local terminals use a host
// PTY; SSH terminals speak golang.org/x/crypto/ssh directly so PTY
// allocation, resize, keepalives, and teardown stay in-process.
package term

import (
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"github.com/mherzog4/tandem/internal/machine"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/signer"
	"github.com/mherzog4/tandem/internal/store"
)

const (
	scrollMax     = 2 << 20
	subBuf        = 256
	defaultCols   = 120
	defaultRows   = 40
	DefaultDial   = 8 * time.Second
	keepaliveTick = 15 * time.Second
)

var (
	ErrNotFound = errors.New("terminal not found")
	ErrClosed   = errors.New("terminal is closed")
)

// Stream is a live PTY, local or SSH.
type Stream interface {
	Output() <-chan []byte
	WriteHost(p []byte) (int, error)
	Resize(cols, rows uint16) error
	Wait() (int, error)
	Close() error
}

// Event is a live update pushed to attached browsers.
type Event struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	JSON any    `json:"json,omitempty"`
	Seq  uint64 `json:"seq,omitempty"`
}

// Live is one running (or recently exited) terminal.
type Live struct {
	Meta model.Terminal

	mu     sync.Mutex
	stream Stream
	sign   *signer.Signer
	verify *signer.Verifier
	scroll []byte
	seq    uint64
	subs   map[chan Event]struct{}
	closed bool
	done   chan struct{}
}

// Manager tracks live terminals. Dial and handshake happen outside mu
// so an unreachable SSH host cannot stall List, Get, or /api/state.
type Manager struct {
	mu      sync.Mutex
	live    map[string]*Live
	timeout time.Duration
}

// Options tune a Manager.
type Options struct {
	DialTimeout time.Duration
}

func NewManager(opt Options) *Manager {
	to := opt.DialTimeout
	if to <= 0 {
		to = DefaultDial
	}
	return &Manager{live: map[string]*Live{}, timeout: to}
}

// StartSpec describes a new terminal.
type StartSpec struct {
	Meta   model.Terminal
	Target *machine.Target // nil = local PTY
	Dir    string          // local working directory
	Shell  []string        // local argv; empty = $SHELL or /bin/sh
}

// Start launches a local or SSH terminal. SSH dial runs with no manager
// lock held.
func (m *Manager) Start(spec StartSpec) (*Live, error) {
	cols, rows := spec.Meta.Cols, spec.Meta.Rows
	if cols == 0 {
		cols = defaultCols
	}
	if rows == 0 {
		rows = defaultRows
	}
	spec.Meta.Cols, spec.Meta.Rows = cols, rows

	sign, err := signer.New()
	if err != nil {
		return nil, err
	}
	var stream Stream
	if spec.Target != nil {
		stream, err = dialSSH(*spec.Target, cols, rows, m.timeout)
		spec.Meta.Kind = model.TerminalSSH
	} else {
		stream, err = startLocal(spec.Shell, spec.Dir, cols, rows, sign)
		spec.Meta.Kind = model.TerminalLocal
	}
	if err != nil {
		return nil, err
	}

	if spec.Meta.ID == "" {
		spec.Meta.ID = store.NewID()
	}
	spec.Meta.Status = "running"
	now := time.Now().UTC()
	if spec.Meta.CreatedAt.IsZero() {
		spec.Meta.CreatedAt = now
	}
	spec.Meta.UpdatedAt = now

	lv := &Live{
		Meta:   spec.Meta,
		stream: stream,
		sign:   sign,
		verify: signer.NewVerifier(sign.Public()),
		subs:   map[chan Event]struct{}{},
		done:   make(chan struct{}),
	}

	m.mu.Lock()
	m.live[lv.Meta.ID] = lv
	m.mu.Unlock()

	go lv.pump()
	return lv, nil
}

func (lv *Live) pump() {
	for chunk := range lv.stream.Output() {
		lv.mu.Lock()
		lv.scroll = append(lv.scroll, chunk...)
		if over := len(lv.scroll) - scrollMax; over > 0 {
			lv.scroll = lv.scroll[over:]
		}
		lv.seq++
		seq := lv.seq
		lv.broadcastLocked(Event{Type: "pty", Data: base64.StdEncoding.EncodeToString(chunk), Seq: seq})
		lv.mu.Unlock()
	}
	code, _ := lv.stream.Wait()
	lv.mu.Lock()
	lv.Meta.Status = "exited"
	lv.Meta.ExitCode = code
	lv.Meta.UpdatedAt = time.Now().UTC()
	lv.mu.Unlock()
	lv.broadcast(Event{Type: "exit", JSON: map[string]any{"code": code}})
	close(lv.done)
}

// Done is closed after the PTY exits and status is marked exited.
func (lv *Live) Done() <-chan struct{} { return lv.done }

func (m *Manager) Get(id string) *Live {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

func (m *Manager) List() []*Live {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Live, 0, len(m.live))
	for _, lv := range m.live {
		out = append(out, lv)
	}
	return out
}

func (m *Manager) Stop(id string) {
	m.mu.Lock()
	lv := m.live[id]
	m.mu.Unlock()
	if lv != nil {
		lv.Close()
	}
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.live))
	for id := range m.live {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Stop(id)
		if lv := m.Get(id); lv != nil {
			select {
			case <-lv.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// Subscribe registers for live events and queues a scrollback replay
// under the same lock, matching session reconnect catch-up.
func (lv *Live) Subscribe() chan Event {
	ch := make(chan Event, subBuf)
	lv.mu.Lock()
	lv.subs[ch] = struct{}{}
	snap := append([]byte(nil), lv.scroll...)
	ch <- Event{Type: "replay", Data: base64.StdEncoding.EncodeToString(snap), Seq: lv.seq}
	lv.mu.Unlock()
	return ch
}

func (lv *Live) Unsubscribe(ch chan Event) {
	lv.mu.Lock()
	delete(lv.subs, ch)
	lv.mu.Unlock()
}

func (lv *Live) broadcast(ev Event) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	lv.broadcastLocked(ev)
}

func (lv *Live) broadcastLocked(ev Event) {
	for ch := range lv.subs {
		select {
		case ch <- ev:
		default:
			delete(lv.subs, ch)
			close(ch)
		}
	}
}

func (lv *Live) Seq() uint64 {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.seq
}

func (lv *Live) Scrollback() []byte {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return append([]byte(nil), lv.scroll...)
}

func (lv *Live) Status() model.Terminal {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.Meta
}

func (lv *Live) WriteHost(p []byte) error {
	lv.mu.Lock()
	st := lv.stream
	closed := lv.closed
	lv.mu.Unlock()
	if closed || st == nil {
		return ErrClosed
	}
	// Network-derived terminal input is signed in-process before it
	// reaches a local injector or an SSH stdin. The signing key never
	// leaves this host process.
	if lv.Meta.Kind == model.TerminalSSH {
		if lv.sign == nil || lv.verify == nil {
			return ErrClosed
		}
		signed := lv.sign.SignRaw(string(p))
		if err := lv.verify.Verify(signed); err != nil {
			return err
		}
	}
	_, err := st.WriteHost(p)
	return err
}

func (lv *Live) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return errors.New("resize needs cols and rows")
	}
	lv.mu.Lock()
	st := lv.stream
	closed := lv.closed
	lv.mu.Unlock()
	if closed || st == nil {
		return ErrClosed
	}
	if err := st.Resize(cols, rows); err != nil {
		return err
	}
	lv.mu.Lock()
	lv.Meta.Cols, lv.Meta.Rows = cols, rows
	lv.Meta.UpdatedAt = time.Now().UTC()
	lv.mu.Unlock()
	return nil
}

func (lv *Live) Close() {
	lv.mu.Lock()
	if lv.closed {
		lv.mu.Unlock()
		return
	}
	lv.closed = true
	st := lv.stream
	lv.mu.Unlock()
	if st != nil {
		_ = st.Close()
	}
}

// DialTimeout is the bounded SSH dial/handshake limit.
func (m *Manager) DialTimeout() time.Duration { return m.timeout }
