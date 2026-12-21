package serve

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
	"github.com/mherzog4/tandem/internal/store"
	"github.com/mherzog4/tandem/internal/term"
)

func (s *Server) apiStartTerminal(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body struct {
		PlaceID string `json:"placeId"`
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Cols    uint16 `json:"cols"`
		Rows    uint16 `json:"rows"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	st := s.store.Snapshot()
	if body.PlaceID == "" {
		body.PlaceID = globalID(st)
	}
	if !access.Can(st, p, body.PlaceID, "", model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if _, ok := places.FromState(st).Place(body.PlaceID); !ok {
		writeErr(w, 404, places.ErrNotFound)
		return
	}
	if body.Name == "" {
		body.Name = "terminal"
	}
	if !validTerminalName(body.Name) {
		writeErr(w, 400, places.ErrBadName)
		return
	}

	spec := term.StartSpec{
		Meta: model.Terminal{
			ID: store.NewID(), PlaceID: body.PlaceID, Name: body.Name,
			Cols: body.Cols, Rows: body.Rows, Status: "idle",
		},
	}
	th, target, configured, machineErr := resolveMachine(st, body.PlaceID)
	kind := strings.ToLower(strings.TrimSpace(body.Kind))
	switch kind {
	case "", "auto":
		if configured {
			if machineErr != nil {
				writeErr(w, 400, machineErr)
				return
			}
			if !access.Can(st, p, body.PlaceID, th.ID, model.TickAdmin) {
				writeErr(w, 403, access.ErrForbidden)
				return
			}
			spec.Target = &target
		}
	case model.TerminalLocal:
	case model.TerminalSSH:
		if !configured {
			writeErr(w, 400, errString("place has no SSH machine target"))
			return
		}
		if machineErr != nil {
			writeErr(w, 400, machineErr)
			return
		}
		if !access.Can(st, p, body.PlaceID, th.ID, model.TickAdmin) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		spec.Target = &target
	default:
		writeErr(w, 400, errString("kind must be local, ssh, or auto"))
		return
	}
	if spec.Target == nil {
		dir, err := s.workspaceDir(body.PlaceID)
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		spec.Dir = dir
	}

	// Dial happens inside Start with no server mutex held.
	live, err := s.terminals.Start(spec)
	if err != nil {
		writeErr(w, 502, err)
		return
	}
	meta := live.Status()
	if err := s.store.Update(func(st *model.State) error {
		if _, ok := places.FromState(*st).Place(body.PlaceID); !ok {
			return places.ErrNotFound
		}
		st.Terminals = append(st.Terminals, meta)
		return nil
	}); err != nil {
		live.Close()
		s.terminals.Stop(meta.ID)
		if err == places.ErrNotFound {
			writeErr(w, 404, err)
			return
		}
		writeErr(w, 500, err)
		return
	}
	s.plugins.Hook("terminal-started", map[string]any{"id": meta.ID, "placeId": meta.PlaceID, "kind": meta.Kind})
	s.termWG.Add(1)
	go func() {
		defer s.termWG.Done()
		s.watchTerminalExit(live)
	}()
	s.notify()
	writeJSON(w, 200, meta)
}

func (s *Server) watchTerminalExit(lv *term.Live) {
	<-lv.Done()
	s.persistTerminal(lv.Status().ID)
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		s.notify()
	}
}

func (s *Server) apiTerminal(w http.ResponseWriter, r *http.Request, p access.Principal, rest string) {
	parts := strings.Split(rest, "/")
	id := parts[0]
	st := s.store.Snapshot()
	var rec model.Terminal
	for _, tm := range st.Terminals {
		if tm.ID == id {
			rec = tm
		}
	}
	if rec.ID == "" {
		writeErr(w, 404, places.ErrNotFound)
		return
	}
	if !access.Can(st, p, rec.PlaceID, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if lv := s.terminals.Get(id); lv != nil {
		rec = lv.Status()
	}
	if len(parts) == 2 && parts[1] == "presence" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{
			"terminalId": id,
			"placeId":    rec.PlaceID,
			"members":    s.rosterTerminal(p, id, rec.PlaceID),
		})
		return
	}
	if len(parts) == 2 && parts[1] == "stop" && r.Method == http.MethodPost {
		if !access.Can(st, p, rec.PlaceID, "", model.TickAdmin) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		s.terminals.Stop(id)
		s.persistTerminal(id)
		s.plugins.Hook("terminal-stopped", map[string]any{"id": id})
		s.notify()
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) persistTerminal(id string) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	lv := s.terminals.Get(id)
	if lv == nil {
		return
	}
	meta := lv.Status()
	_ = s.store.Update(func(st *model.State) error {
		for i := range st.Terminals {
			if st.Terminals[i].ID == id {
				st.Terminals[i] = meta
				return nil
			}
		}
		return nil
	})
}

func (s *Server) serveTerminalWS(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/ws/terminal/")
	p, err := s.principal(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	st := s.store.Snapshot()
	var rec model.Terminal
	for _, tm := range st.Terminals {
		if tm.ID == id {
			rec = tm
		}
	}
	if rec.ID == "" {
		http.Error(w, "terminal not found", http.StatusNotFound)
		return
	}
	if !access.Can(st, p, rec.PlaceID, "", model.TickRead) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	lv := s.terminals.Get(id)
	if lv == nil {
		http.Error(w, "terminal not live", http.StatusNotFound)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	out := &wsOut{conn: conn}
	connID := store.NewID()
	role := access.EffectiveRole(st, p, rec.PlaceID, "")
	caps := CapsFor(role, policyOf(st, rec.PlaceID))
	presID := "term:" + id + ":" + connID
	s.presence.join(presenceConnFrom(presID, p, rec.PlaceID, "", presenceInTerminal, role))
	s.presence.update(presID, func(c *presenceConn) { c.terminalID = id })
	defer func() {
		s.presence.leave(presID)
		s.broadcastPresence()
	}()

	errCh := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				errCh <- err
				return
			}
			if s.handleTerminalPing(out, r, data) {
				continue
			}
			s.handleTerminalMsg(lv, p, rec.PlaceID, data)
		}
	}()
	s.broadcastPresence()

	hello, _ := json.Marshal(map[string]any{
		"type": "hello", "role": role, "name": p.User.Name,
		"caps": caps, "status": lv.Status().Status, "seq": lv.Seq(),
		"kind": lv.Status().Kind, "cols": lv.Status().Cols, "rows": lv.Status().Rows,
		"presence": s.rosterTerminal(p, id, rec.PlaceID),
	})
	_ = out.send(r.Context(), hello)

	ch := lv.Subscribe()
	defer lv.Unsubscribe(ch)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case err := <-errCh:
			_ = err
			return
		case <-tick.C:
			s.persistTerminal(id)
			b, _ := json.Marshal(map[string]any{
				"type": "presence", "roster": s.rosterTerminal(p, id, rec.PlaceID),
			})
			_ = out.send(r.Context(), b)
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if !access.Can(s.store.Snapshot(), p, rec.PlaceID, "", model.TickRead) {
				return
			}
			b, _ := json.Marshal(ev)
			if err := out.send(r.Context(), b); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleTerminalPing(out *wsOut, r *http.Request, data []byte) bool {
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

func (s *Server) handleTerminalMsg(lv *term.Live, p access.Principal, placeID string, data []byte) {
	var msg struct {
		Type string `json:"type"`
		Keys string `json:"keys"`
		Text string `json:"text"`
		Cols uint16 `json:"cols"`
		Rows uint16 `json:"rows"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, placeID, "", model.TickRead) {
		return
	}
	caps := CapsFor(access.EffectiveRole(st, p, placeID, ""), policyOf(st, placeID))
	switch msg.Type {
	case "keys":
		if !caps.TerminalInput {
			return
		}
		keys := msg.Keys
		if keys == "" {
			keys = msg.Text
		}
		if keys == "" || len(keys) > 4096 {
			return
		}
		_ = lv.WriteHost([]byte(keys))
	case "resize":
		if !caps.TerminalResize {
			return
		}
		_ = lv.Resize(msg.Cols, msg.Rows)
	}
}

// sameOrigin allows requests with no Origin (non-browser clients) and
// rejects a browser Origin whose host does not match this request.
func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func validTerminalName(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}
