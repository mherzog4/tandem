// Package hostlink is the host daemon's connection to the relay. It
// registers a session, mints the E2E session key, and streams the PTY
// tap to guests as sealed binary frames (FR5). The relay never sees
// plaintext or the key: the key rides the join link's URL fragment.
//
// The link survives network blips (NFR3): writes never fail, output is
// buffered locally while disconnected, and the sender goroutine redials
// with the relay's resume token and replays scrollback. Guest joins and
// rejoins also trigger a scrollback replay so refreshes restore history.
package hostlink

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/e2e"
)

// Frame envelope inside the sealed plaintext: first byte tags the kind.
const (
	FramePTY    = 0x00 // raw PTY output bytes
	FrameCtrl   = 0x01 // JSON control message (resize, shutter)
	FrameReplay = 0x02 // scrollback snapshot: guest resets, then renders body
)

// ScrollbackMax bounds the replay buffer. Trimming can cut mid escape
// sequence; xterm.js tolerates a garbled first fragment.
// ponytail: byte-oriented ring, switch to line-aware trimming if the
// first-line artifacts ever bother anyone.
const ScrollbackMax = 2 << 20

const outboundBuf = 1024

type Link struct {
	relayURL  string
	roomClaim string // non-empty when hosting a stable room
	cipher    *e2e.Cipher
	JoinURL   string // includes #k=<session key> for guests

	sessionID   string
	resumeToken string
	// joinURL is the bare link from the relay hello; JoinURL adds the
	// key fragment, which the relay must never learn.
	joinURL string

	// Incoming carries decrypted guest->host frames (CRDT ops in M1).
	// Frames that fail to open are dropped: they are relay noise or
	// forgery, never trusted input.
	Incoming chan Frame

	outbound chan []byte // sealed frames awaiting send
	plainOut chan []byte // plaintext relay instructions (allowlist)
	done     chan struct{}
	closeOne sync.Once

	// OnGuestJoin, if set before the first frame arrives, fires on every
	// guest join presence event (after the automatic scrollback replay).
	// The session broker uses it to push a composer snapshot.
	OnGuestJoin func(name string)

	// OnJoinRequest, if set, fires when a guest lands in the waiting room
	// (approval mode). The host CLI surfaces it and calls Admit/Deny.
	OnJoinRequest func(name, cid string)

	// OnGuestChange, if set, fires with the live guest count whenever a
	// guest joins or leaves. The host CLI uses it for title-bar presence.
	OnGuestChange func(count int)

	// tagged reports that the relay prefixes guest frames with the
	// sender's connection ID (relay hello "tagged":"1").
	tagged bool
	// OnPresence, if set, fires with "join" or "leave", the guest's
	// relay connection ID ("" on a relay without tagging), and the guest's
	// display name after the count updates. The host CLI runs triggers.
	OnPresence func(event, name, conn string)

	mu          sync.Mutex
	scrollback  []byte
	written     int64 // total bytes ever recorded; positions for Mark/TailSince
	shuttered   bool
	allowEmails []string
	recording   bool
	approval    bool
	guestCount  int
}

// bumpGuests adjusts the live guest count and notifies OnGuestChange.
func (l *Link) bumpGuests(delta int) {
	l.mu.Lock()
	l.guestCount += delta
	if l.guestCount < 0 {
		l.guestCount = 0
	}
	n := l.guestCount
	cb := l.OnGuestChange
	l.mu.Unlock()
	if cb != nil {
		cb(n)
	}
}

// Connect dials the relay's /ws/host endpoint, waits for the session
// hello, and mints a fresh session key (a new key every session is the
// rotation policy). relayURL is the ws:// or wss:// base.
func Connect(ctx context.Context, relayURL string) (*Link, error) {
	return connect(ctx, relayURL, e2e.NewKey(), "")
}

// ConnectRoom hosts a stable room (internal/room): the relay places the
// session at the ID derived from claim, and key is the room's saved
// session key, so the join link is the same every time.
func ConnectRoom(ctx context.Context, relayURL, claim string, key []byte) (*Link, error) {
	return connect(ctx, relayURL, key, claim)
}

func connect(ctx context.Context, relayURL string, key []byte, claim string) (*Link, error) {
	cipher, err := e2e.NewCipher(key)
	if err != nil {
		return nil, err
	}
	l := &Link{
		relayURL:  relayURL,
		roomClaim: claim,
		cipher:    cipher,
		Incoming:  make(chan Frame, 64),
		outbound:  make(chan []byte, outboundBuf),
		plainOut:  make(chan []byte, 8),
		done:      make(chan struct{}),
	}
	conn, err := l.dial(ctx, false)
	if err != nil {
		return nil, err
	}
	l.JoinURL = l.joinURL + "#" + e2e.FragmentParam + "=" + e2e.EncodeKey(key)
	go l.run(conn)
	return l, nil
}

// dial connects (or reconnects) and processes the hello. resume=true
// reclaims the existing session ID with the resume token.
func (l *Link) dial(ctx context.Context, resume bool) (*websocket.Conn, error) {
	// tag=1 asks for guest frames tagged with their connection ID, so
	// control binds to a connection; a relay that predates it ignores it.
	url := l.relayURL + "/ws/host?tag=1"
	if resume {
		url += "&resume=" + l.sessionID + "&token=" + l.resumeToken
	} else if l.roomClaim != "" {
		url += "&room=" + l.roomClaim // base64url: no escaping needed
	}
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, fmt.Errorf("dial relay: %w", err)
	}
	_, data, err := conn.Read(ctx)
	if err != nil {
		conn.Close(websocket.StatusProtocolError, "no hello")
		return nil, fmt.Errorf("read session hello: %w", err)
	}
	var hello struct {
		Type        string `json:"type"`
		ID          string `json:"id"`
		JoinURL     string `json:"joinURL"`
		ResumeToken string `json:"resumeToken"`
		Tagged      string `json:"tagged"`
	}
	if err := json.Unmarshal(data, &hello); err != nil || hello.Type != "session" {
		conn.Close(websocket.StatusProtocolError, "bad hello")
		return nil, fmt.Errorf("bad session hello %q", data)
	}
	l.sessionID = hello.ID
	l.resumeToken = hello.ResumeToken
	l.joinURL = hello.JoinURL
	l.mu.Lock()
	l.tagged = hello.Tagged == "1"
	l.mu.Unlock()
	return conn, nil
}

var errClosed = fmt.Errorf("hostlink closed")

// run owns the connection: it forwards the outbound queue, restarts the
// reader per connection, and redials forever on failure.
func (l *Link) run(conn *websocket.Conn) {
	for {
		readerDone := make(chan struct{})
		go l.readLoop(conn, readerDone)

		err := l.writeLoop(conn)
		conn.Close(websocket.StatusGoingAway, "")
		<-readerDone
		if err == errClosed {
			close(l.Incoming)
			return
		}

		// Redial with resume until it works or the link is closed.
		for {
			select {
			case <-l.done:
				close(l.Incoming)
				return
			case <-time.After(time.Second):
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			c, err := l.dial(ctx, true)
			cancel()
			if err != nil {
				continue
			}
			conn = c
			l.sendAllowlist() // relay state is per-connection; restore it
			l.sendApproval()
			l.enqueueReplay() // guests may have missed frames
			break
		}
	}
}

func (l *Link) writeLoop(conn *websocket.Conn) error {
	for {
		select {
		case <-l.done:
			return errClosed
		case frame := <-l.outbound:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := conn.Write(ctx, websocket.MessageBinary, frame)
			cancel()
			if err != nil {
				// Frame stays lost from the live stream; the reconnect
				// replay covers guests.
				return err
			}
		case msg := <-l.plainOut:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := conn.Write(ctx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				return err
			}
		}
	}
}

func (l *Link) readLoop(conn *websocket.Conn, done chan struct{}) {
	defer close(done)
	for {
		typ, data, err := conn.Read(context.Background())
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			var p struct{ Type, Event, Name, CID, Conn string }
			_ = json.Unmarshal(data, &p)
			if p.Type == "join-request" {
				// A guest is in the waiting room; hand it to the host CLI.
				if l.OnJoinRequest != nil {
					l.OnJoinRequest(p.Name, p.CID)
				}
				continue
			}
			if p.Type == "presence" && p.Event == "join" {
				// New or refreshed guest: replay scrollback so they see
				// history, not a blank screen. Broadcast resets existing
				// guests too — idempotent since replay starts with reset.
				l.enqueueReplay()
				// A guest joining mid-shutter missed the state change;
				// re-broadcast so they show the paused card.
				l.mu.Lock()
				shuttered := l.shuttered
				l.mu.Unlock()
				if shuttered {
					_ = l.WriteControl(map[string]any{"type": "shutter", "on": true})
				}
				// Joiners missed any earlier recording declaration (FR24).
				l.mu.Lock()
				rec := l.recording
				l.mu.Unlock()
				if rec {
					_ = l.WriteControl(map[string]any{"type": "recording", "on": true})
				}
				if l.OnGuestJoin != nil {
					l.OnGuestJoin(p.Name)
				}
				l.bumpGuests(1)
			}
			if p.Type == "presence" && p.Event == "leave" {
				l.bumpGuests(-1)
			}
			if p.Type == "presence" && l.OnPresence != nil {
				l.OnPresence(p.Event, p.Name, p.Conn)
			}
			continue
		}
		from := ""
		l.mu.Lock()
		tagged := l.tagged
		l.mu.Unlock()
		if tagged {
			if len(data) < 1 || len(data) < 1+int(data[0]) {
				continue
			}
			n := int(data[0])
			from, data = string(data[1:1+n]), data[1+n:]
		}
		plain, err := l.cipher.Open(data)
		if err != nil {
			continue // tampered or foreign frame: drop, never deliver
		}
		// Latency pings (FR3) are echoed here so guests can measure the
		// real round trip without involving the daemon.
		if len(plain) > 1 && plain[0] == FrameCtrl {
			var ctrl struct {
				Type string          `json:"type"`
				T    json.RawMessage `json:"t"`
			}
			if json.Unmarshal(plain[1:], &ctrl) == nil && ctrl.Type == "ping" {
				_ = l.WriteControl(map[string]any{"type": "pong", "t": ctrl.T})
				continue
			}
		}
		select {
		case l.Incoming <- Frame{From: from, Data: plain}:
		default: // ponytail: drop on backpressure; revisit if M1 CRDT ops ever hit this
		}
	}
}

// Frame is one decrypted guest->host message. From is the sending
// guest's relay connection ID, or "" when the relay doesn't tag frames.
// The relay assigns it, so it is as trustworthy as the relay's routing:
// enough to keep one guest from crowding out another, not an identity.
type Frame struct {
	From string
	Data []byte
}

// Mark returns the current output position, for TailSince.
func (l *Link) Mark() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written
}

// TailSince returns a copy of the output recorded after mark, at most the
// last n bytes: exactly what guests saw (redacted, nothing from behind
// the shutter). The guard reads it to spot a still-open approval prompt;
// marking at each answer keeps an old, answered prompt from counting.
func (l *Link) TailSince(mark int64, n int) []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.written - mark
	if k > int64(len(l.scrollback)) {
		k = int64(len(l.scrollback))
	}
	if k > int64(n) {
		k = int64(n)
	}
	if k <= 0 {
		return nil
	}
	return append([]byte(nil), l.scrollback[int64(len(l.scrollback))-k:]...)
}

// Write records PTY output in the scrollback and queues one sealed
// frame. It never fails and never blocks on the network, so the PTY
// tee keeps flowing during relay outages (NFR3). Satisfies io.Writer.
//
// While the privacy shutter is on (FR4), output is discarded entirely:
// not sent, not recorded. Shuttered content can therefore never leak
// through a later scrollback replay.
func (l *Link) Write(p []byte) (int, error) {
	l.mu.Lock()
	if l.shuttered {
		l.mu.Unlock()
		return len(p), nil
	}
	l.scrollback = append(l.scrollback, p...)
	l.written += int64(len(p))
	if over := len(l.scrollback) - ScrollbackMax; over > 0 {
		l.scrollback = l.scrollback[over:]
	}
	l.mu.Unlock()
	l.enqueue(FramePTY, p)
	return len(p), nil
}

// SetAllowlist restricts joins to the given emails (FR22). Sent to the
// relay as a plaintext instruction — the relay must read it to enforce
// it — and re-sent on every reconnect.
func (l *Link) SetAllowlist(emails []string) {
	l.mu.Lock()
	l.allowEmails = emails
	l.mu.Unlock()
	l.sendAllowlist()
}

func (l *Link) sendAllowlist() {
	l.mu.Lock()
	emails := l.allowEmails
	l.mu.Unlock()
	if len(emails) == 0 {
		return
	}
	l.sendPlain(map[string]any{"type": "allowlist", "emails": emails})
}

// SetApproval turns the waiting room on or off. Like the allowlist it is a
// plaintext relay instruction (the relay must read it to enforce it),
// re-sent on every reconnect.
func (l *Link) SetApproval(on bool) {
	l.mu.Lock()
	l.approval = on
	l.mu.Unlock()
	l.sendApproval()
}

func (l *Link) sendApproval() {
	l.mu.Lock()
	on := l.approval
	l.mu.Unlock()
	if !on {
		return
	}
	l.sendPlain(map[string]any{"type": "approval", "on": true})
}

// Admit lets a waiting guest into the session; Deny turns it away. cid is
// the connection id from the OnJoinRequest callback.
func (l *Link) Admit(cid string) { l.sendPlain(map[string]any{"type": "admit", "cid": cid}) }
func (l *Link) Deny(cid string)  { l.sendPlain(map[string]any{"type": "deny", "cid": cid}) }

// Drop asks the relay to close one guest connection after the host
// revokes that guest's read access.
func (l *Link) Drop(cid string) {
	if cid == "" {
		return
	}
	l.sendPlain(map[string]any{"type": "drop", "cid": cid})
}

func (l *Link) sendPlain(v any) {
	msg, _ := json.Marshal(v)
	select {
	case l.plainOut <- msg:
	default:
	}
}

// SetRecording declares recording state (FR24). Broadcast to current
// guests; joiners get it with their join notifications.
func (l *Link) SetRecording(on bool) {
	l.mu.Lock()
	l.recording = on
	l.mu.Unlock()
	_ = l.WriteControl(map[string]any{"type": "recording", "on": on})
}

// SetShuttered toggles the privacy shutter. Guests are told the state;
// on unshutter they also get a fresh replay so their view repaints from
// the (shutter-free) scrollback.
func (l *Link) SetShuttered(on bool) {
	l.mu.Lock()
	l.shuttered = on
	l.mu.Unlock()
	_ = l.WriteControl(map[string]any{"type": "shutter", "on": on})
	if !on {
		l.enqueueReplay()
	}
}

// WriteControl seals and queues a JSON control message to guests.
func (l *Link) WriteControl(v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.enqueue(FrameCtrl, body)
	return nil
}

func (l *Link) enqueueReplay() {
	l.mu.Lock()
	snap := make([]byte, len(l.scrollback))
	copy(snap, l.scrollback)
	l.mu.Unlock()
	l.enqueue(FrameReplay, snap)
}

func (l *Link) enqueue(kind byte, body []byte) {
	frame := make([]byte, 1+len(body))
	frame[0] = kind
	copy(frame[1:], body)
	sealed := l.cipher.Seal(frame)
	select {
	case l.outbound <- sealed:
	default:
		// Queue full (long outage): drop the live frame; scrollback
		// replay on reconnect makes guests whole.
	}
}

// Close flushes any queued frames (e.g. the final recap) best-effort,
// then shuts the link down.
func (l *Link) Close() error {
	l.closeOne.Do(func() {
		// Drain the queue so the final recap frame is handed to the
		// writer, then give the in-flight conn.Write a moment to reach
		// the relay before we tear the connection down.
		deadline := time.After(2 * time.Second)
		for {
			select {
			case <-deadline:
			default:
				if len(l.outbound) > 0 || len(l.plainOut) > 0 {
					time.Sleep(20 * time.Millisecond)
					continue
				}
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
		close(l.done)
	})
	return nil
}
