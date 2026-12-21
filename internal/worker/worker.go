// Package worker multiplexes concurrent wrapped CLI agent sessions.
// Each live session owns a detached PTY, a composer, a domain board,
// and an optional encrypted relay link. Sessions are isolated: one
// child's output never reaches another session's clients.
package worker

import (
	"context"
	"encoding/base64"
	"sync"
	"time"

	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/composer"
	"github.com/mherzog4/tandem/internal/domainfile"
	"github.com/mherzog4/tandem/internal/hostlink"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/ptywrap"
	"github.com/mherzog4/tandem/internal/redact"
	"github.com/mherzog4/tandem/internal/signer"
	"github.com/mherzog4/tandem/internal/store"
)

const (
	scrollMax = 2 << 20
	subBuf    = 256
)

// Live is one running (or recently exited) session.
type Live struct {
	Meta     model.Session
	Doc      *composer.Doc
	Board    *board.Board
	Sign     *signer.Signer
	Injector *ptywrap.Injector

	mu        sync.Mutex
	pty       *ptywrap.Session
	scroll    []byte
	seq       uint64
	subs      map[chan Event]struct{}
	link      *hostlink.Link
	hostToken string
	closed    bool
	redact    *redact.Redactor
}

// Event is a live update pushed to local subscribers.
// Seq is the PTY chunk sequence: replay carries the last included
// chunk, and later pty events are strictly greater. Clients reset on
// replay and ignore pty frames whose seq is not newer.
type Event struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"` // base64 PTY bytes
	JSON any    `json:"json,omitempty"`
	Seq  uint64 `json:"seq,omitempty"`
}

// Manager tracks live sessions.
type Manager struct {
	mu    sync.Mutex
	live  map[string]*Live
	relay string
}

func NewManager(relay string) *Manager {
	return &Manager{live: map[string]*Live{}, relay: relay}
}

// Start launches command as a new live session bound to meta.
func (m *Manager) Start(meta model.Session) (*Live, error) {
	sign, err := signer.New()
	if err != nil {
		return nil, err
	}
	inj := ptywrap.NewInjector(signer.NewVerifier(sign.Public()))
	argv := meta.Command
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	pt, err := ptywrap.Start(argv, ptywrap.StartOptions{Dir: meta.Cwd, Injector: inj})
	if err != nil {
		return nil, err
	}
	tok := store.NewID()
	lv := &Live{
		Meta:      meta,
		Doc:       composer.NewDoc(),
		Board:     board.New(),
		Sign:      sign,
		Injector:  inj,
		pty:       pt,
		subs:      map[chan Event]struct{}{},
		hostToken: tok,
	}
	if meta.Cwd != "" {
		if cards, _, err := domainfile.LoadWorkspace(meta.Cwd); err == nil && len(cards) > 0 {
			lv.Board.Load(cards)
		}
	}
	lv.redact = redact.New(writerFunc(func(p []byte) (int, error) {
		lv.mu.Lock()
		lv.scroll = append(lv.scroll, p...)
		if over := len(lv.scroll) - scrollMax; over > 0 {
			lv.scroll = lv.scroll[over:]
		}
		lv.seq++
		seq := lv.seq
		link := lv.link
		// Fan out under the same lock as the append so a subscriber
		// that snapshots scrollback cannot also receive this chunk live.
		lv.broadcastLocked(Event{Type: "pty", Data: base64.StdEncoding.EncodeToString(p), Seq: seq})
		lv.mu.Unlock()
		if link != nil {
			_, _ = link.Write(p)
		}
		return len(p), nil
	}))
	lv.Meta.Status = "running"
	lv.Meta.UpdatedAt = time.Now().UTC()

	if m.relay != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		link, err := hostlink.Connect(ctx, m.relay)
		cancel()
		if err == nil {
			lv.link = link
			lv.Meta.JoinURL = link.JoinURL
		}
	}

	m.mu.Lock()
	m.live[meta.ID] = lv
	m.mu.Unlock()

	go lv.pump()
	return lv, nil
}

func (lv *Live) pump() {
	for chunk := range lv.pty.Output() {
		_, _ = lv.redact.Write(chunk)
	}
	code, _ := lv.pty.Wait()
	// Give the redactor a moment to flush a trailing partial line.
	time.Sleep(60 * time.Millisecond)
	lv.mu.Lock()
	lv.Meta.Status = "exited"
	lv.Meta.ExitCode = code
	lv.Meta.UpdatedAt = time.Now().UTC()
	lv.Meta.JoinURL = ""
	link := lv.link
	lv.link = nil
	lv.mu.Unlock()
	lv.broadcast(Event{Type: "exit", JSON: map[string]any{"code": code}})
	if link != nil {
		_ = link.WriteControl(map[string]any{"type": "exit", "code": code})
		_ = link.Close()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Get returns a live session.
func (m *Manager) Get(id string) *Live {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

// List returns live session ids.
func (m *Manager) List() []*Live {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Live, 0, len(m.live))
	for _, lv := range m.live {
		out = append(out, lv)
	}
	return out
}

// Stop kills a live session.
func (m *Manager) Stop(id string) {
	m.mu.Lock()
	lv := m.live[id]
	m.mu.Unlock()
	if lv != nil {
		lv.Close()
	}
}

// CloseAll stops every live session.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.live))
	for id := range m.live {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Stop(id)
	}
}

// Subscribe registers for live events. Caller must Unsubscribe.
// Replay is enqueued under the same lock that registers the subscriber,
// so a reconnecting client sees a contiguous snapshot followed by live
// frames with strictly greater sequence numbers — no gap, no overlap.
func (lv *Live) Subscribe() chan Event {
	ch := make(chan Event, subBuf)
	lv.mu.Lock()
	lv.subs[ch] = struct{}{}
	snap := append([]byte(nil), lv.scroll...)
	// Queue every initial snapshot before unlock so broadcast cannot
	// fill or close this channel while Subscribe is still sending.
	ch <- Event{Type: "replay", Data: base64.StdEncoding.EncodeToString(snap), Seq: lv.seq}
	ch <- Event{Type: "composer-snapshot", JSON: lv.Doc.Snapshot()}
	ch <- Event{Type: "board-state", JSON: lv.Board.Cards()}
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
			// Slow subscriber: drop it so the socket closes and the
			// client reconnects into a fresh replay instead of a
			// garbled hole in the terminal stream.
			delete(lv.subs, ch)
			close(ch)
		}
	}
}

// Seq is the last PTY chunk sequence written to scrollback.
func (lv *Live) Seq() uint64 {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.seq
}

// BroadcastJSON sends a control event to local subscribers and the relay.
func (lv *Live) BroadcastJSON(v any) {
	lv.broadcast(Event{Type: "ctrl", JSON: v})
	lv.mu.Lock()
	link := lv.link
	lv.mu.Unlock()
	if link != nil {
		if m, ok := v.(map[string]any); ok {
			_ = link.WriteControl(m)
		}
	}
}

// BroadcastLocal sends a control event to local session pages only.
// Relay guests already received the same payload from the broker.
func (lv *Live) BroadcastLocal(v any) {
	lv.broadcast(Event{Type: "ctrl", JSON: v})
}

// Scrollback returns a copy of recorded output.
func (lv *Live) Scrollback() []byte {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return append([]byte(nil), lv.scroll...)
}

// Link is the optional relay connection.
func (lv *Live) Link() *hostlink.Link {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.link
}

// HostToken is the local host capability for this session.
func (lv *Live) HostToken() string { return lv.hostToken }

// WriteHost sends host keystrokes to the PTY.
func (lv *Live) WriteHost(p []byte) error {
	lv.mu.Lock()
	pt := lv.pty
	lv.mu.Unlock()
	if pt == nil {
		return errString("session has no pty")
	}
	_, err := pt.WriteHost(p)
	return err
}

// WriteSigned sends network-derived keystrokes through the signed injector.
func (lv *Live) WriteSigned(p []byte) {
	if len(p) == 0 {
		return
	}
	lv.Injector.Submit(lv.Sign.SignRaw(string(p)))
}

// SubmitSigned writes a signed submit through the injector.
func (lv *Live) SubmitSigned(text string) {
	lv.Injector.Submit(lv.Sign.Sign(text))
}

// Status returns a copy of the session metadata.
func (lv *Live) Status() model.Session {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.Meta
}

// SetMode records the session mode on the live metadata.
func (lv *Live) SetMode(mode string) {
	lv.mu.Lock()
	lv.Meta.Mode = model.SessionMode(mode)
	lv.Meta.UpdatedAt = time.Now().UTC()
	lv.mu.Unlock()
}

// Close kills the PTY and the relay link.
func (lv *Live) Close() {
	lv.mu.Lock()
	if lv.closed {
		lv.mu.Unlock()
		return
	}
	lv.closed = true
	pt := lv.pty
	link := lv.link
	lv.mu.Unlock()
	if pt != nil {
		_ = pt.Close()
	}
	if link != nil {
		_ = link.Close()
	}
}

type errString string

func (e errString) Error() string { return string(e) }
