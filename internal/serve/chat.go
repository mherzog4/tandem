package serve

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/chat"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/store"
	"github.com/mherzog4/tandem/internal/worker"
)

func (s *Server) sessionRecord(id string) (model.Session, bool) {
	st := s.store.Snapshot()
	for _, sess := range st.Sessions {
		if sess.ID == id {
			if lv := s.workers.Get(id); lv != nil {
				live := lv.Status()
				sess.Status = live.Status
				sess.JoinURL = live.JoinURL
				sess.ExitCode = live.ExitCode
				sess.UpdatedAt = live.UpdatedAt
				if live.Mode != "" {
					sess.Mode = live.Mode
				}
			}
			sess.Mode = model.SessionMode(sess.Mode)
			return sess, true
		}
	}
	return model.Session{}, false
}

func (s *Server) modeOf(sessionID string) string {
	if lv := s.workers.Get(sessionID); lv != nil {
		if m := lv.Status().Mode; m != "" {
			return model.SessionMode(m)
		}
	}
	if sess, ok := s.sessionRecord(sessionID); ok {
		return sess.Mode
	}
	return model.ModeAgent
}

func (s *Server) chatHistory(sessionID string) (msgs []model.ChatMessage, seq uint64) {
	st := s.store.Snapshot()
	for _, m := range st.Chat {
		if m.SessionID != sessionID {
			continue
		}
		msgs = append(msgs, m)
		if m.Seq > seq {
			seq = m.Seq
		}
	}
	if msgs == nil {
		msgs = []model.ChatMessage{}
	}
	return msgs, seq
}

func (s *Server) chatSnapshot(sessionID string) map[string]any {
	msgs, seq := s.chatHistory(sessionID)
	return map[string]any{
		"type": "chat-snapshot", "mode": s.modeOf(sessionID),
		"seq": seq, "messages": msgs,
	}
}

func (s *Server) chatSnapshotRelay(sessionID string) map[string]any {
	snap := s.chatSnapshot(sessionID)
	msgs, _ := snap["messages"].([]model.ChatMessage)
	kept, truncated := chat.FitSnapshot(msgs, func(m model.ChatMessage) int {
		b, err := json.Marshal(m)
		if err != nil {
			return len(m.Body) + 128
		}
		return len(b)
	})
	snap["messages"] = kept
	snap["truncated"] = truncated
	return snap
}

func (s *Server) appendChat(sessionID, author, role, body string) (model.ChatMessage, error) {
	text, err := chat.NormalizeBody(body)
	if err != nil {
		return model.ChatMessage{}, err
	}
	author = chat.NormalizeAuthor(author)
	if role == "" {
		role = model.RoleParticipant
	}
	var msg model.ChatMessage
	err = s.store.Update(func(st *model.State) error {
		found := false
		for _, sess := range st.Sessions {
			if sess.ID == sessionID {
				found = true
				break
			}
		}
		if !found {
			return errString("session not found")
		}
		var seq uint64
		kept := make([]model.ChatMessage, 0, len(st.Chat)+1)
		count := 0
		for _, m := range st.Chat {
			if m.SessionID == sessionID {
				count++
				if m.Seq > seq {
					seq = m.Seq
				}
			}
		}
		drop := 0
		if count >= chat.MaxHistory {
			drop = count - chat.MaxHistory + 1
		}
		skipped := 0
		for _, m := range st.Chat {
			if m.SessionID == sessionID && skipped < drop {
				skipped++
				continue
			}
			kept = append(kept, m)
		}
		msg = model.ChatMessage{
			ID: store.NewID(), SessionID: sessionID, Seq: seq + 1,
			Author: author, Role: role, Body: text, CreatedAt: time.Now().UTC(),
		}
		st.Chat = append(kept, msg)
		return nil
	})
	return msg, err
}

func (s *Server) setSessionMode(sessionID, mode string) error {
	if !model.ValidSessionMode(mode) {
		return errString("mode must be agent or chat")
	}
	if err := s.store.Update(func(st *model.State) error {
		for i := range st.Sessions {
			if st.Sessions[i].ID == sessionID {
				st.Sessions[i].Mode = mode
				st.Sessions[i].UpdatedAt = time.Now().UTC()
				return nil
			}
		}
		return errString("session not found")
	}); err != nil {
		return err
	}
	if lv := s.workers.Get(sessionID); lv != nil {
		lv.SetMode(mode)
		lv.BroadcastJSON(map[string]any{"type": "chat-mode", "mode": mode})
	}
	return nil
}

func (s *Server) postChat(sessionID string, p access.Principal, placeID, body string) (model.ChatMessage, error) {
	st := s.store.Snapshot()
	if !access.Can(st, p, placeID, "", model.TickCompose) {
		return model.ChatMessage{}, access.ErrForbidden
	}
	role := access.EffectiveRole(st, p, placeID, "")
	msg, err := s.appendChat(sessionID, p.User.Name, role, body)
	if err != nil {
		return model.ChatMessage{}, err
	}
	if lv := s.workers.Get(sessionID); lv != nil {
		lv.BroadcastJSON(map[string]any{"type": "chat", "message": msg, "seq": msg.Seq})
	}
	return msg, nil
}

func (s *Server) guestPostChat(h *hub, from, author, body string) bool {
	h.mu.Lock()
	p, ok := h.idents[from]
	h.mu.Unlock()
	if !ok {
		p = access.GuestPrincipal()
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, h.placeID, "", model.TickCompose) {
		return false
	}
	if author == "" {
		author = p.User.Name
	}
	role := access.EffectiveRole(st, p, h.placeID, "")
	msg, err := s.appendChat(h.live.Meta.ID, author, role, body)
	if err != nil {
		return false
	}
	h.live.BroadcastJSON(map[string]any{"type": "chat", "message": msg, "seq": msg.Seq})
	return true
}

func (s *Server) guestCanReadChat(h *hub, conn string) bool {
	h.mu.Lock()
	p, ok := h.idents[conn]
	h.mu.Unlock()
	if !ok {
		p = access.GuestPrincipal()
	}
	return access.Can(s.store.Snapshot(), p, h.placeID, "", model.TickRead)
}

func (s *Server) sendGuestChatSnapshot(live *worker.Live) {
	link := live.Link()
	if link == nil {
		return
	}
	_ = link.WriteControl(s.chatSnapshotRelay(live.Meta.ID))
}

func (s *Server) chatModeBlocksLocal(h *hub, p access.Principal) bool {
	if s.modeOf(h.live.Meta.ID) != model.ModeChat {
		return false
	}
	return !access.Can(s.store.Snapshot(), p, h.placeID, "", model.TickAdmin)
}

func (s *Server) findChat(sessionID, id string) (model.ChatMessage, bool) {
	msgs, _ := s.chatHistory(sessionID)
	for _, m := range msgs {
		if m.ID == id {
			return m, true
		}
	}
	return model.ChatMessage{}, false
}

func (s *Server) promoteChat(h *hub, id string) bool {
	if h == nil || h.live == nil {
		return false
	}
	if h.live.Status().Status != "running" {
		return false
	}
	msg, ok := s.findChat(h.live.Meta.ID, id)
	if !ok || strings.TrimSpace(msg.Body) == "" {
		return false
	}
	h.live.SubmitSigned(msg.Body)
	h.live.BroadcastJSON(map[string]any{
		"type": "submitted", "text": msg.Body, "chatId": msg.ID,
	})
	return true
}

func (s *Server) apiSessionChat(w http.ResponseWriter, r *http.Request, p access.Principal, sess model.Session, parts []string) {
	st := s.store.Snapshot()
	if !access.Can(st, p, sess.PlaceID, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet {
		msgs, seq := s.chatHistory(sess.ID)
		writeJSON(w, 200, map[string]any{
			"sessionId": sess.ID, "mode": s.modeOf(sess.ID), "seq": seq, "messages": msgs,
		})
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost {
		if !access.Can(st, p, sess.PlaceID, "", model.TickCompose) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		var body struct {
			Text string `json:"text"`
			Body string `json:"body"`
		}
		if err := readJSON(r, &body); err != nil {
			writeErr(w, 400, err)
			return
		}
		text := body.Text
		if text == "" {
			text = body.Body
		}
		msg, err := s.postChat(sess.ID, p, sess.PlaceID, text)
		if err != nil {
			status := 400
			if err == access.ErrForbidden {
				status = 403
			}
			writeErr(w, status, err)
			return
		}
		writeJSON(w, 200, msg)
		return
	}
	if len(parts) == 4 && parts[3] == "send" && r.Method == http.MethodPost {
		if !access.Can(st, p, sess.PlaceID, "", model.TickAdmin) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		s.mu.Lock()
		h := s.hubs[sess.ID]
		s.mu.Unlock()
		if !s.promoteChat(h, parts[2]) {
			writeErr(w, 400, errString("cannot send chat message to the agent"))
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	http.Error(w, "method", http.StatusMethodNotAllowed)
}

func (s *Server) apiSessionMode(w http.ResponseWriter, r *http.Request, p access.Principal, sess model.Session) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, sess.PlaceID, "", model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.setSessionMode(sess.ID, body.Mode); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]any{"ok": true, "mode": body.Mode})
}
