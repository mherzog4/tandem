package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/broker"
	"github.com/mherzog4/tandem/internal/composer"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/store"
	"github.com/mherzog4/tandem/internal/worker"
)

type wsOut struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (o *wsOut) send(ctx context.Context, b []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.conn.Write(ctx, websocket.MessageText, b)
}

func osGetwd() (string, error) { return os.Getwd() }
func timeNow() time.Time       { return time.Now().UTC() }

func (s *Server) attachHub(live *worker.Live, placeID string) {
	h := &hub{
		live: live, placeID: placeID,
		idents:  map[string]access.Principal{},
		locals:  map[*websocket.Conn]access.Principal{},
		connIDs: map[*websocket.Conn]string{},
		tabs:    map[string]chromeTab{},
		desk:    s.desk, desktopOn: s.desk != nil,
	}
	if link := live.Link(); link != nil {
		b := broker.New(link)
		b.Doc = live.Doc
		b.Board = live.Board
		b.Desktop = s.desk != nil
		b.OnHello = func(from, author, identity string) {
			h.mu.Lock()
			if identity != "" {
				if p, err := access.Lookup(s.store.Snapshot(), identity); err == nil {
					h.idents[from] = p
					h.mu.Unlock()
					s.noteRelayIdentity(live.Meta.ID, placeID, from, p, author)
					return
				}
			}
			h.idents[from] = access.GuestPrincipal()
			h.mu.Unlock()
		}
		b.OnTab = func(from, tabID, author string) {
			h.mu.Lock()
			p, ok := h.idents[from]
			h.mu.Unlock()
			if !ok {
				p = access.GuestPrincipal()
			}
			h.chromeHello(tabID, author, roleOf(s, h, p), "relay:"+from, false, false)
			h.publishChrome()
		}
		b.Gate = func(from, msgType, author string) bool {
			return s.allowGuest(h, from, msgType)
		}
		b.BoardGate = func(from, msgType, author, cardID string) bool {
			return s.allowGuestBoard(h, from, msgType, cardID)
		}
		b.OnChange = func(text string) {
			live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": live.Doc.Snapshot()})
		}
		b.OnBoardChange = func(cards []board.Card) {
			live.BroadcastJSON(map[string]any{"type": "board-state", "cards": cards})
			s.persistSessionDomain(placeID, cards)
		}
		b.OnControlSubmit = func(author string) {
			s.guestSubmit(live, author)
		}
		b.OnControlKeys = func(author, data string) {
			s.mu.Lock()
			hub := s.hubs[live.Meta.ID]
			s.mu.Unlock()
			if hub != nil {
				s.guardedKeys(hub, author, data)
				return
			}
			s.guestKeys(live, author, data)
		}
		b.OnControlDesktop = func(author, event string) {
			s.mu.Lock()
			hub := s.hubs[live.Meta.ID]
			s.mu.Unlock()
			if hub != nil {
				if s.modeOf(live.Meta.ID) == model.ModeChat {
					return
				}
				s.guardedDesk(hub, author, event)
			}
		}
		b.OnChat = func(from, author, text string) bool {
			return s.guestPostChat(h, from, author, text)
		}
		prevJoin := link.OnGuestJoin
		link.OnGuestJoin = func(name string) {
			if prevJoin != nil {
				prevJoin(name)
			}
		}
		b.OnRTC = func(from, author, to, signal string) {
			live.BroadcastLocal(map[string]any{"type": "rtc", "from": from, "author": author, "to": to, "signal": signal})
		}
		b.OnControl = func(id, author string) {
			live.BroadcastLocal(map[string]any{"type": "control", "id": id, "author": author})
		}
		go b.Run()
		h.broker = b
		link.OnPresence = func(event, name, conn string) {
			if event == "join" {
				h.mu.Lock()
				if _, ok := h.idents[conn]; !ok {
					h.idents[conn] = access.GuestPrincipal()
				}
				p := h.idents[conn]
				h.mu.Unlock()
				if !s.guestCanReadChat(h, conn) {
					if link := live.Link(); link != nil && conn != "" {
						link.Drop(conn)
					}
					return
				}
				s.plugins.Hook("guest-joined", map[string]any{"name": name, "session": live.Meta.ID})
				s.joinRelayPresence(live.Meta.ID, placeID, conn, name, p)
				s.sendGuestChatSnapshot(live)
			} else {
				s.plugins.Hook("guest-left", map[string]any{"name": name, "session": live.Meta.ID})
				b.Leave(name, conn) // a leaving controller hands control back
				h.mu.Lock()
				delete(h.idents, conn)
				h.mu.Unlock()
				h.chromeLeave("relay:" + conn)
				s.presence.leave("relay:" + live.Meta.ID + ":" + conn)
				s.broadcastPresence()
			}
		}
	}
	s.mu.Lock()
	s.hubs[live.Meta.ID] = h
	s.mu.Unlock()
}

func (s *Server) allowGuest(h *hub, from, msgType string) bool {
	if msgType == "hello" || msgType == "ping" {
		return true
	}
	h.mu.Lock()
	p, ok := h.idents[from]
	h.mu.Unlock()
	if !ok {
		p = access.GuestPrincipal()
	}
	st := s.store.Snapshot()
	switch msgType {
	case "op", "undo", "board-add", "chat":
		return access.Can(st, p, h.placeID, "", model.TickCompose)
	case "board-edit", "board-move", "board-del":
		return access.Can(st, p, h.placeID, "", model.TickCompose)
	case "cursor", "highlight", "react", "rtc":
		return access.Can(st, p, h.placeID, "", model.TickRead)
	case "board-confirm", "board-alias":
		return access.Can(st, p, h.placeID, "", model.TickAdmin)
	case "submit", "keys", "desk":
		// Stakeholder participants still need host-granted control;
		// the broker checks the tab secret after this gate.
		return access.Can(st, p, h.placeID, "", model.TickCompose)
	default:
		return false
	}
}

func (s *Server) allowGuestBoard(h *hub, from, msgType, cardID string) bool {
	if !s.allowGuest(h, from, msgType) {
		return false
	}
	switch msgType {
	case "board-edit", "board-move", "board-del":
		if cardID == "" || h.live == nil {
			return true
		}
		for _, c := range h.live.Board.Cards() {
			if c.ID == cardID && c.State == board.StateConfirmed {
				h.mu.Lock()
				p, ok := h.idents[from]
				h.mu.Unlock()
				if !ok {
					p = access.GuestPrincipal()
				}
				return access.Can(s.store.Snapshot(), p, h.placeID, "", model.TickWrite)
			}
		}
	}
	return true
}

func (s *Server) guestSubmit(live *worker.Live, author string) {
	s.mu.Lock()
	h := s.hubs[live.Meta.ID]
	s.mu.Unlock()
	if h == nil {
		return
	}
	// Relay guests never execute in chat mode, even if they hold control.
	if s.modeOf(live.Meta.ID) == model.ModeChat {
		return
	}
	s.guardedSubmit(h, author, live.Doc.Text())
}

func (s *Server) guestKeys(live *worker.Live, author, data string) {
	s.mu.Lock()
	h := s.hubs[live.Meta.ID]
	s.mu.Unlock()
	if h == nil {
		return
	}
	if s.modeOf(live.Meta.ID) == model.ModeChat {
		return
	}
	s.guardedKeys(h, author, data)
}

func flushDoc(live *worker.Live) (string, map[string]int) {
	text := live.Doc.Text()
	if text == "" {
		return "", nil
	}
	stats := live.Doc.AuthorStats()
	cleared := live.Doc.Reset("host")
	live.BroadcastJSON(map[string]any{"type": "composer-op", "op": cleared})
	live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": live.Doc.Snapshot()})
	return text, stats
}

func (s *Server) serveSessionWS(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/ws/session/")
	p, err := s.principal(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	h := s.hubs[id]
	s.mu.Unlock()
	if h == nil {
		http.Error(w, "session not live", http.StatusNotFound)
		return
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, h.placeID, "", model.TickRead) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	out := &wsOut{conn: conn}
	connID := store.NewID()
	h.mu.Lock()
	h.locals[conn] = p
	h.connIDs[conn] = connID
	h.mu.Unlock()
	role := access.EffectiveRole(st, p, h.placeID, "")
	presID := "local:" + id + ":" + connID
	s.presence.join(presenceConnFrom(presID, p, h.placeID, id, presenceInSession, role))
	defer func() {
		h.chromeLeave("local:" + connID)
		h.mu.Lock()
		delete(h.locals, conn)
		delete(h.connIDs, conn)
		h.mu.Unlock()
		s.presence.leave(presID)
		s.broadcastPresence()
	}()

	// Read immediately so a tab hello cannot race a slow presence fan-out.
	errCh := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				errCh <- err
				return
			}
			if s.handleSessionPing(out, r, data) {
				continue
			}
			s.handleLocal(h, p, conn, data)
		}
	}()

	s.broadcastPresence()

	_, chatSeq := s.chatHistory(id)
	helloBody := map[string]any{
		"type": "hello", "role": role, "name": p.User.Name,
		"policy":   policyOf(st, h.placeID),
		"status":   h.live.Status().Status,
		"mode":     s.modeOf(id),
		"caps":     CapsFor(role, policyOf(st, h.placeID)),
		"chrome":   h.chromeSnapshot(),
		"presence": s.sessionPresencePayload(p, h),
		"seq":      h.live.Seq(),
		"chatSeq":  chatSeq,
	}
	if access.Can(st, p, h.placeID, "", model.TickAdmin) {
		helloBody["joinUrl"] = h.live.Status().JoinURL
	}
	hello, _ := json.Marshal(helloBody)
	_ = out.send(r.Context(), hello)
	snap, _ := json.Marshal(s.chatSnapshot(id))
	_ = out.send(r.Context(), snap)

	ch := h.live.Subscribe()
	defer h.live.Unsubscribe(ch)
	for {
		select {
		case <-r.Context().Done():
			return
		case err := <-errCh:
			_ = err
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if !access.Can(s.store.Snapshot(), p, h.placeID, "", model.TickRead) {
				return
			}
			b, _ := json.Marshal(ev)
			if err := out.send(r.Context(), b); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleSessionPing(out *wsOut, r *http.Request, data []byte) bool {
	var msg struct {
		Type string  `json:"type"`
		T    float64 `json:"t"`
	}
	if json.Unmarshal(data, &msg) != nil || msg.Type != "ping" {
		return false
	}
	b, _ := json.Marshal(map[string]any{"type": "pong", "t": msg.T})
	_ = out.send(r.Context(), b)
	return true
}

func (s *Server) joinRelayPresence(sessionID, placeID, conn, name string, p access.Principal) {
	agg := p.Subject
	if p.Guest || p.Subject == "" || p.Subject == model.GuestSubject {
		// Keep GuestPrincipal for RBAC: the shared "guest" grant is
		// what gives anonymous visitors Participant. A per-connection
		// subject is only for roster aggregation so two guests stay
		// distinct people.
		p = access.GuestPrincipal()
		if name != "" {
			p.User.Name = name
		}
		agg = "guest:" + sessionID + ":" + conn
	}
	role := access.EffectiveRole(s.store.Snapshot(), p, placeID, "")
	if role == model.RoleNone {
		return
	}
	c := presenceConnFrom("relay:"+sessionID+":"+conn, p, placeID, sessionID, presenceInSession, role)
	c.subject = agg
	if p.Guest {
		c.memberID = agg
	}
	if name != "" {
		c.name = name
	}
	s.presence.join(c)
	s.broadcastPresence()
}

func (s *Server) noteRelayIdentity(sessionID, placeID, conn string, p access.Principal, author string) {
	role := access.EffectiveRole(s.store.Snapshot(), p, placeID, "")
	id := "relay:" + sessionID + ":" + conn
	if _, ok := s.presence.get(id); !ok {
		s.joinRelayPresence(sessionID, placeID, conn, author, p)
		return
	}
	s.presence.update(id, func(c *presenceConn) {
		c.principal = p
		c.subject = p.Subject
		c.memberID = memberIDOf(p)
		c.kind = kindOf(p)
		c.role = role
		if p.User.Name != "" {
			c.name = p.User.Name
		} else if author != "" {
			c.name = author
		}
	})
	s.broadcastPresence()
}

func (s *Server) handleLocal(h *hub, p access.Principal, conn *websocket.Conn, data []byte) {
	var msg struct {
		Type     string       `json:"type"`
		Author   string       `json:"author"`
		Op       *composer.Op `json:"op"`
		Text     string       `json:"text"`
		ID       string       `json:"id"`
		CardType string       `json:"cardType"`
		ToIndex  int          `json:"toIndex"`
		Keys     string       `json:"keys"`
		Token    string       `json:"token"`
		To       string       `json:"to"`
		Mode     string       `json:"mode"`
		Body     string       `json:"body"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, h.placeID, "", model.TickRead) {
		return
	}
	if msg.Author == "" {
		msg.Author = p.User.Name
	}
	caps := capsOf(st, p, h.placeID)
	h.mu.Lock()
	connID := h.connIDs[conn]
	h.mu.Unlock()
	localConn := "local:" + connID
	running := h.live.Status().Status == "running"

	switch msg.Type {
	case "hello":
		host := caps.PassControl
		if !h.chromeHello(msg.Token, msg.Author, access.EffectiveRole(st, p, h.placeID, ""), localConn, true, host) {
			return
		}
		h.publishChrome()
	case "rtc":
		if !caps.Call {
			return
		}
		tab, ok := h.tabBySecret(msg.Token, localConn)
		if !ok {
			return
		}
		h.fanRTC(tab.id, tab.author, msg.To, msg.Text)
	case "control-request":
		if !caps.RequestControl {
			return
		}
		tab, ok := h.tabBySecret(msg.Token, localConn)
		if !ok {
			return
		}
		if h.requestControl(tab) {
			h.publishChrome()
		}
	case "control-pass":
		if !caps.PassControl {
			return
		}
		if msg.ID == "" {
			h.cycleControl()
			h.publishChrome()
			return
		}
		if _, ok := h.grantControl(msg.ID); ok {
			h.publishChrome()
		}
	case "control-revoke":
		if !caps.PassControl {
			return
		}
		h.revokeControl()
		h.publishChrome()
	case "control-deny":
		if !caps.PassControl {
			return
		}
		if h.denyRequest(msg.ID) {
			h.publishChrome()
		}
	case "guard-approve":
		if !caps.GuardOverride {
			return
		}
		s.approveHalt(h, msg.ID)
	case "guard-reject":
		if !caps.GuardOverride {
			return
		}
		h.mu.Lock()
		cur := ""
		if h.halt != nil {
			cur = h.halt.ID
		}
		h.mu.Unlock()
		if msg.ID != "" && cur != "" && msg.ID != cur {
			return
		}
		h.clearHalt()
	case "desk":
		if !running || !caps.HoldControl || h.desk == nil {
			return
		}
		if s.chatModeBlocksLocal(h, p) {
			return
		}
		tab, ok := h.holdsControl(msg.Token, localConn)
		if !ok || len(msg.Text) > maxDeskEvent {
			return
		}
		s.guardedDesk(h, tab.author, msg.Text)
	case "op":
		if !caps.Compose || msg.Op == nil {
			return
		}
		msg.Op.Author = msg.Author
		applied, err := h.live.Doc.Apply(*msg.Op)
		if err != nil {
			return
		}
		h.live.BroadcastJSON(map[string]any{"type": "composer-op", "op": applied})
		h.live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": h.live.Doc.Snapshot()})
	case "undo":
		if !caps.Compose {
			return
		}
		if applied, ok := h.live.Doc.Undo(msg.Author); ok {
			h.live.BroadcastJSON(map[string]any{"type": "composer-op", "op": applied})
			h.live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": h.live.Doc.Snapshot()})
		}
	case "board-add":
		if !caps.Compose {
			return
		}
		if _, ok := h.live.Board.Add(msg.CardType, msg.Text, msg.Author); ok {
			h.live.BroadcastJSON(map[string]any{"type": "board-state", "cards": h.live.Board.Cards()})
		}
	case "board-confirm":
		if !access.Can(st, p, h.placeID, "", model.TickAdmin) {
			return
		}
		if h.live.Board.Confirm(msg.ID) {
			cards := h.live.Board.Cards()
			h.live.BroadcastJSON(map[string]any{"type": "board-state", "cards": cards})
			s.persistSessionDomain(h.placeID, cards)
		}
	case "chat":
		if !caps.ChatPost {
			return
		}
		text := msg.Text
		if text == "" {
			text = msg.Body
		}
		_, _ = s.postChat(h.live.Meta.ID, p, h.placeID, text)
	case "chat-mode":
		if !caps.ChatMode {
			return
		}
		_ = s.setSessionMode(h.live.Meta.ID, msg.Mode)
		s.notify()
	case "chat-send":
		if !caps.ChatSend {
			return
		}
		s.promoteChat(h, msg.ID)
	case "submit":
		if !running {
			return
		}
		if s.chatModeBlocksLocal(h, p) {
			return
		}
		if tab, ok := h.holdsControl(msg.Token, localConn); ok && caps.HoldControl {
			s.guardedSubmit(h, tab.author, h.live.Doc.Text())
			return
		}
		if !caps.Submit {
			return
		}
		text := h.live.Doc.Text()
		if text == "" {
			return
		}
		h.live.SubmitSigned(text)
		_, stats := flushDoc(h.live)
		h.live.BroadcastJSON(map[string]any{"type": "submitted", "stats": stats})
	case "keys":
		if msg.Keys == "" {
			msg.Keys = msg.Text
		}
		if !running {
			return
		}
		if s.chatModeBlocksLocal(h, p) {
			return
		}
		if tab, ok := h.holdsControl(msg.Token, localConn); ok && caps.HoldControl {
			if len(msg.Keys) > maxKeyBurst {
				return
			}
			s.guardedKeys(h, tab.author, msg.Keys)
			return
		}
		// Host/admin keystrokes into the PTY. Guests never get this path
		// unless they hold Admin (the owner) or Open-policy Editor submit.
		if !caps.Keys && !p.User.Owner {
			return
		}
		h.live.WriteSigned([]byte(msg.Keys))
	case "resize":
		// ignored in this slice; PTY stays at the start size
	}
}

func policyOf(st model.State, placeID string) string {
	for _, p := range st.Places {
		if p.ID == placeID && p.Policy != "" {
			return p.Policy
		}
	}
	return model.PolicyStakeholder
}
