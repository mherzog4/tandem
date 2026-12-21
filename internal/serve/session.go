package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/broker"
	"github.com/mherzog4/tandem/internal/composer"
	"github.com/mherzog4/tandem/internal/guard"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/worker"
)

func osGetwd() (string, error) { return os.Getwd() }
func timeNow() time.Time       { return time.Now().UTC() }

func (s *Server) attachHub(live *worker.Live, placeID string) {
	h := &hub{live: live, placeID: placeID, idents: map[string]access.Principal{}, locals: map[*websocket.Conn]access.Principal{}}
	if link := live.Link(); link != nil {
		b := broker.New(link)
		b.Doc = live.Doc
		b.Board = live.Board
		b.OnHello = func(from, author, identity string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if identity != "" {
				if p, err := access.Lookup(s.store.Snapshot(), identity); err == nil {
					h.idents[from] = p
					return
				}
			}
			h.idents[from] = access.GuestPrincipal()
		}
		b.Gate = func(from, msgType, author string) bool {
			return s.allowGuest(h, from, msgType)
		}
		b.OnChange = func(text string) {
			live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": live.Doc.Snapshot()})
		}
		b.OnBoardChange = func(cards []board.Card) {
			live.BroadcastJSON(map[string]any{"type": "board-state", "cards": cards})
		}
		b.OnControlSubmit = func(author string) {
			s.guestSubmit(live, author)
		}
		b.OnControlKeys = func(author, data string) {
			s.guestKeys(live, author, data)
		}
		go b.Run()
		h.broker = b
		link.OnPresence = func(event, name, conn string) {
			if event == "join" {
				h.mu.Lock()
				if _, ok := h.idents[conn]; !ok {
					h.idents[conn] = access.GuestPrincipal()
				}
				h.mu.Unlock()
				s.plugins.Hook("guest-joined", map[string]any{"name": name, "session": live.Meta.ID})
			} else {
				s.plugins.Hook("guest-left", map[string]any{"name": name, "session": live.Meta.ID})
				b.Leave(name, conn) // a leaving controller hands control back
				h.mu.Lock()
				delete(h.idents, conn)
				h.mu.Unlock()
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
	case "op", "undo", "board-add", "board-edit", "board-move", "board-del":
		return access.Can(st, p, h.placeID, "", model.TickCompose)
	case "cursor", "highlight", "react":
		return access.Can(st, p, h.placeID, "", model.TickRead)
	case "rtc":
		return access.Can(st, p, h.placeID, "", model.TickCompose)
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

func (s *Server) guestSubmit(live *worker.Live, author string) {
	text := live.Doc.Text()
	if text == "" {
		return
	}
	gd := guard.New()
	if v := gd.Check(context.Background(), text); v.Danger {
		live.BroadcastJSON(map[string]any{"type": "halted", "author": author, "reason": v.Reason})
		return
	}
	live.Injector.Submit(live.Sign.SignRaw("\r"))
	flushed, stats := flushDoc(live)
	live.BroadcastJSON(map[string]any{"type": "submitted", "stats": stats, "text": flushed})
}

func (s *Server) guestKeys(live *worker.Live, author, data string) {
	if strings.ContainsAny(data, "\r\n") {
		gd := guard.New()
		if v := gd.Check(context.Background(), live.Doc.Text()+"\n"+data); v.Danger {
			live.BroadcastJSON(map[string]any{"type": "halted", "author": author, "reason": v.Reason})
			return
		}
	}
	live.Injector.Submit(live.Sign.SignRaw(data))
}

func flushDoc(live *worker.Live) (string, map[string]int) {
	text := live.Doc.Text()
	if text == "" {
		return "", nil
	}
	stats := live.Doc.AuthorStats()
	cleared := live.Doc.Reset("host")
	live.BroadcastJSON(map[string]any{"type": "composer-op", "op": cleared})
	return text, stats
}

func (s *Server) serveSessionWS(w http.ResponseWriter, r *http.Request) {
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
	h.mu.Lock()
	h.locals[conn] = p
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.locals, conn)
		h.mu.Unlock()
	}()

	role := access.EffectiveRole(st, p, h.placeID, "")
	helloBody := map[string]any{
		"type": "hello", "role": role, "name": p.User.Name,
		"policy": policyOf(st, h.placeID),
		"status": h.live.Status().Status,
	}
	if access.Can(st, p, h.placeID, "", model.TickAdmin) {
		helloBody["joinUrl"] = h.live.Status().JoinURL
	}
	hello, _ := json.Marshal(helloBody)
	_ = conn.Write(r.Context(), websocket.MessageText, hello)

	ch := h.live.Subscribe()
	defer h.live.Unsubscribe(ch)

	errCh := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				errCh <- err
				return
			}
			s.handleLocal(h, p, data)
		}
	}()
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
			if err := conn.Write(r.Context(), websocket.MessageText, b); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleLocal(h *hub, p access.Principal, data []byte) {
	var msg struct {
		Type     string       `json:"type"`
		Author   string       `json:"author"`
		Op       *composer.Op `json:"op"`
		Text     string       `json:"text"`
		ID       string       `json:"id"`
		CardType string       `json:"cardType"`
		ToIndex  int          `json:"toIndex"`
		Keys     string       `json:"keys"`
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
	switch msg.Type {
	case "op":
		if !access.Can(st, p, h.placeID, "", model.TickCompose) || msg.Op == nil {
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
		if !access.Can(st, p, h.placeID, "", model.TickCompose) {
			return
		}
		if applied, ok := h.live.Doc.Undo(msg.Author); ok {
			h.live.BroadcastJSON(map[string]any{"type": "composer-op", "op": applied})
			h.live.BroadcastJSON(map[string]any{"type": "composer-snapshot", "snapshot": h.live.Doc.Snapshot()})
		}
	case "board-add":
		if !access.Can(st, p, h.placeID, "", model.TickCompose) {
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
			h.live.BroadcastJSON(map[string]any{"type": "board-state", "cards": h.live.Board.Cards()})
		}
	case "submit":
		if !access.Can(st, p, h.placeID, "", model.TickSubmit) {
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
		// Host/admin keystrokes into the PTY. Guests never get this path
		// unless they hold Admin (the owner) or Open-policy Editor submit.
		if !access.Can(st, p, h.placeID, "", model.TickSubmit) && !p.User.Owner {
			return
		}
		if msg.Keys == "" {
			msg.Keys = msg.Text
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
