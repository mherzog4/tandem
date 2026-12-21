// Package broker is the host-side session brain: it consumes decrypted
// guest frames from the hostlink, applies composer edits to the
// authoritative document, and broadcasts authoritative state back.
//
// Everything a guest can say arrives here. The switch below is the
// message allowlist (FR8): unknown or malformed types are dropped and
// counted, never interpreted. Nothing in this package writes to the
// PTY — submission is the host daemon's job (issue #12).
package broker

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync/atomic"

	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/composer"
	"github.com/mherzog4/tandem/internal/hostlink"
)

type Broker struct {
	Doc   *composer.Doc
	Board *board.Board
	link  *hostlink.Link

	// HostToken is the capability that gates host-only board actions
	// (confirm, alias). It is printed only on the host's own link and
	// never sent to guests (FR13: host confirms).
	HostToken string

	// Dropped counts guest frames rejected by the allowlist — a spike is
	// a probe signal worth surfacing later.
	Dropped atomic.Int64

	// OnChange, if set, fires with the new buffer text after every
	// applied edit (op, undo, flush). The mirror layer subscribes.
	OnChange func(text string)

	// OnBoardChange fires with the full card list after every board
	// mutation. The serializer (issue #18) subscribes.
	OnBoardChange func(cards []board.Card)

	// OnReact fires for each accepted guest emoji reaction, so the host
	// terminal can show it too (guests render it in the browser).
	OnReact func(author, emoji string)

	// OnControlSubmit fires when the guest holding control asks to submit
	// the Composer prompt. The host daemon performs the submit through its
	// signing chokepoint; the broker itself never reaches the PTY.
	OnControlSubmit func(author string)

	// OnControlKeys fires with raw terminal input (keys and xterm mouse
	// reports) from the guest holding control. The host daemon runs the
	// guard on any Enter, then injects through its signing chokepoint.
	OnControlKeys func(author, data string)
	// OnControlDesktop receives one desktop input event (JSON, see
	// internal/desktop) from the guest holding control. Only sent when
	// Desktop is on.
	OnControlDesktop func(author, event string)
	// Desktop advertises desktop control: the control message names the
	// host's own tab so the holder knows which screen share to drive.
	Desktop bool

	// Gate, if set, is asked before a guest message is applied. The
	// host server uses it to enforce RBAC after decrypting a relay
	// frame. Returning false drops the message. Classic one-shot
	// sessions leave Gate nil and keep the original allowlist only.
	Gate func(from, msgType, author string) bool

	// BoardGate, if set, is asked before a board mutation is applied.
	// The host uses it to keep guests from deleting confirmed cards
	// that have already been written to DOMAIN.md. Classic sessions
	// leave it nil.
	BoardGate func(from, msgType, author, cardID string) bool

	// OnHello, if set, fires for every hello so the host server can
	// bind a relay connection to a signed-in identity.
	OnHello func(from, author, identity string)

	// OnTab, if set, fires after a hello commitment is accepted, with
	// the public tab ID the host server uses for control and calls.
	OnTab func(from, tabID, author string)

	// OnRTC, if set, fires after a relay guest's call signal is
	// accepted, so the host server can fan it out to local session
	// pages. Classic one-shot sessions leave it nil.
	OnRTC func(from, author, to, signal string)

	// OnControl, if set, fires whenever the control holder changes
	// (including a host-server SyncControl), so local pages stay in
	// step with relay guests.
	OnControl func(id, author string)

	// OnChat, if set, accepts a guest chat line. The host server
	// persists and broadcasts it. Returning false drops the message.
	// Classic one-shot sessions leave it nil, so chat stays unknown.
	OnChat func(from, author, text string) bool

	ctl control
}

func (b *Broker) changed() {
	if b.OnChange != nil {
		b.OnChange(b.Doc.Text())
	}
}

func New(link *hostlink.Link) *Broker {
	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		panic(err)
	}
	b := &Broker{
		Doc:       composer.NewDoc(),
		Board:     board.New(),
		link:      link,
		HostToken: base64.RawURLEncoding.EncodeToString(tok),
	}
	link.OnGuestJoin = func(string) { b.sendSnapshot(); b.sendBoard(); b.sendControl() }
	return b
}

// Run drains guest frames until the link closes. Call in a goroutine.
func (b *Broker) Run() {
	for f := range b.link.Incoming {
		b.handle(f.From, f.Data)
	}
}

// guestMsg is the superset of fields any allowed guest message carries.
type guestMsg struct {
	Type   string       `json:"type"`
	Author string       `json:"author"`
	Pos    int          `json:"pos"`
	Op     *composer.Op `json:"op"`
	X      float64      `json:"x"`
	Y      float64      `json:"y"`
	Emoji  string       `json:"emoji"`
	// Board fields (issue #17).
	ID       string `json:"id"`
	CardType string `json:"cardType"`
	Text     string `json:"text"`
	ToIndex  int    `json:"toIndex"`
	Token    string `json:"token"`
	// Voice signaling (WebRTC): target tab ID, or "*" for every tab.
	To string `json:"to"`
	// Identity is an optional host-issued bearer token. Classic guest
	// links omit it and stay anonymous; the host server maps it to a
	// user when present.
	Identity string `json:"identity"`
}

// handle applies one guest frame. from is the sender's relay connection
// ID ("" from a relay that doesn't tag frames).
func (b *Broker) handle(from string, frame []byte) {
	if len(frame) < 2 || frame[0] != hostlink.FrameCtrl {
		b.Dropped.Add(1)
		return
	}
	var msg guestMsg
	if err := json.Unmarshal(frame[1:], &msg); err != nil {
		b.Dropped.Add(1)
		return
	}
	if b.Gate != nil && !b.Gate(from, msg.Type, msg.Author) {
		b.Dropped.Add(1)
		return
	}
	if b.BoardGate != nil && strings.HasPrefix(msg.Type, "board-") && !b.BoardGate(from, msg.Type, msg.Author, msg.ID) {
		b.Dropped.Add(1)
		return
	}
	switch msg.Type {
	case "op":
		if msg.Op == nil || msg.Op.Author == "" {
			b.Dropped.Add(1)
			return
		}
		// Size caps: a hostile guest must not be able to balloon host
		// memory through the composer. 16 KiB per insert, 256 KiB doc.
		if len(msg.Op.Ins) > 16<<10 || len(b.Doc.Text())+len(msg.Op.Ins) > 256<<10 {
			b.Dropped.Add(1)
			return
		}
		applied, err := b.Doc.Apply(*msg.Op)
		if err != nil {
			b.Dropped.Add(1)
			return
		}
		_ = b.link.WriteControl(map[string]any{"type": "composer-op", "op": applied})
		b.changed()
	case "undo":
		if msg.Author == "" {
			b.Dropped.Add(1)
			return
		}
		if applied, ok := b.Doc.Undo(msg.Author); ok {
			_ = b.link.WriteControl(map[string]any{"type": "composer-op", "op": applied})
			b.changed()
		}
	case "cursor":
		if msg.Author == "" {
			b.Dropped.Add(1)
			return
		}
		// Relay cursor positions to everyone for colored carets.
		_ = b.link.WriteControl(map[string]any{"type": "cursor", "author": msg.Author, "pos": msg.Pos})
	case "highlight":
		// Temporary pointer ring on the terminal (FR10). Coordinates are
		// fractions of the terminal box; clamp so a hostile guest can't
		// paint outside it.
		if msg.Author == "" || msg.X < 0 || msg.X > 1 || msg.Y < 0 || msg.Y > 1 {
			b.Dropped.Add(1)
			return
		}
		_ = b.link.WriteControl(map[string]any{"type": "highlight", "author": msg.Author, "x": msg.X, "y": msg.Y})
	case "react":
		// Emoji reactions (FR10). Length-capped; content is rendered as
		// text by clients, never as markup.
		if msg.Author == "" || msg.Emoji == "" || len([]rune(msg.Emoji)) > 8 {
			b.Dropped.Add(1)
			return
		}
		_ = b.link.WriteControl(map[string]any{"type": "react", "author": msg.Author, "emoji": msg.Emoji})
		if b.OnReact != nil {
			b.OnReact(msg.Author, msg.Emoji)
		}
	case "hello":
		// Control commitment: Token carries SHA-256(tab secret), hex.
		// Text may carry the host capability, marking the host's own tab
		// (its screen share is the desktop a controller drives).
		if b.OnHello != nil {
			b.OnHello(from, msg.Author, msg.Identity)
		}
		host := msg.Text != "" && b.isHost(msg.Text)
		if !b.hello(msg.Token, msg.Author, host, from) {
			b.Dropped.Add(1)
		} else {
			if b.OnTab != nil {
				b.OnTab(from, msg.Token, msg.Author)
			}
			if host && b.Desktop {
				b.sendControl() // tell everyone which screen share is the desktop
			}
		}
	case "submit":
		// Only the tab the host granted control can submit, by
		// presenting the preimage of its hello commitment.
		who, ok := b.controlSubmit(msg.Token, from)
		if !ok || b.OnControlSubmit == nil {
			b.Dropped.Add(1)
			return
		}
		b.OnControlSubmit(who)
	case "keys":
		// Remote keyboard/mouse from the guest holding control. Same
		// proof as submit: the tab's secret must open the granted
		// commitment. 4 KiB caps one paste-sized burst.
		who, ok := b.controlSubmit(msg.Token, from)
		if !ok || msg.Text == "" || len(msg.Text) > 4<<10 || b.OnControlKeys == nil {
			b.Dropped.Add(1)
			return
		}
		b.OnControlKeys(who, msg.Text)
	case "desk":
		// Desktop mouse/keyboard event from the guest holding control.
		who, ok := b.controlSubmit(msg.Token, from)
		if !ok || !b.Desktop || msg.Text == "" || len(msg.Text) > 512 || b.OnControlDesktop == nil {
			b.Dropped.Add(1)
			return
		}
		b.OnControlDesktop(who, msg.Text)
	case "chat":
		// In-session talk. Never a PTY write: the host callback
		// persists the line. Classic sessions leave OnChat nil.
		if b.OnChat == nil || msg.Text == "" || !b.OnChat(from, msg.Author, msg.Text) {
			b.Dropped.Add(1)
		}
	case "rtc":
		// Voice signaling (SDP/ICE) between browser tabs. Guests can't
		// reach each other, so the host forwards it. The sender proves its
		// tab with the secret (never forwarded); receivers get only the
		// public tab ID and the name registered with it, so no guest can
		// speak as another. Media itself flows peer to peer (DTLS-SRTP).
		from, ok := b.tabOf(msg.Token, from)
		if !ok || len(msg.Text) > 16<<10 || (msg.To != "*" && !validTabID(msg.To)) {
			b.Dropped.Add(1)
			return
		}
		_ = b.link.WriteControl(map[string]any{"type": "rtc", "from": from.id, "author": from.author, "to": msg.To, "signal": msg.Text})
		if b.OnRTC != nil {
			b.OnRTC(from.id, from.author, msg.To, msg.Text)
		}
	case "board-add":
		// Cards capped at 2 KiB of text and 200 cards total.
		if len(msg.Text) > 2<<10 || len(b.Board.Cards()) >= 200 {
			b.Dropped.Add(1)
			return
		}
		if _, ok := b.Board.Add(msg.CardType, msg.Text, msg.Author); !ok {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	case "board-edit":
		if len(msg.Text) > 2<<10 || !b.Board.Edit(msg.ID, msg.Text, msg.Author) {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	case "board-move":
		if !b.Board.Move(msg.ID, msg.ToIndex) {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	case "board-del":
		if !b.Board.Delete(msg.ID) {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	case "board-confirm":
		if !b.isHost(msg.Token) || !b.Board.Confirm(msg.ID) {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	case "board-alias":
		if !b.isHost(msg.Token) || len(msg.Text) > 128 || !b.Board.SetAlias(msg.ID, msg.Text) {
			b.Dropped.Add(1)
			return
		}
		b.sendBoard()
	default:
		b.Dropped.Add(1)
	}
}

// isHost checks the capability token in constant time.
func (b *Broker) isHost(token string) bool {
	return len(token) == len(b.HostToken) &&
		subtle.ConstantTimeCompare([]byte(token), []byte(b.HostToken)) == 1
}

func (b *Broker) sendBoard() {
	_ = b.link.WriteControl(map[string]any{"type": "board-state", "cards": b.Board.Cards()})
	if b.OnBoardChange != nil {
		b.OnBoardChange(b.Board.Cards())
	}
}

func (b *Broker) sendSnapshot() {
	_ = b.link.WriteControl(map[string]any{"type": "composer-snapshot", "snapshot": b.Doc.Snapshot()})
}

// ProposeCards adds extractor proposals to the board and broadcasts.
// Cards land in the normal proposed state — the confirm flow is
// unchanged (FR12: proposals reuse the #18 lifecycle, no parallel path).
func (b *Broker) ProposeCards(cards []board.Card) {
	added := false
	for _, c := range cards {
		if len(b.Board.Cards()) >= 200 {
			break
		}
		if _, ok := b.Board.Propose(c); ok {
			added = true
		}
	}
	if added {
		b.sendBoard()
	}
}

// Flush returns the buffer for submission, records per-author stats,
// clears the document, and tells every client it was sent. Only the
// host daemon calls this — there is no guest message that reaches it.
func (b *Broker) Flush() (text string, stats map[string]int) {
	text = b.Doc.Text()
	if text == "" {
		return "", nil
	}
	stats = b.Doc.AuthorStats()
	cleared := b.Doc.Reset("host")
	_ = b.link.WriteControl(map[string]any{"type": "composer-op", "op": cleared})
	_ = b.link.WriteControl(map[string]any{"type": "submitted", "stats": stats})
	return text, stats
}
