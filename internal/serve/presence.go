package serve

import (
	"encoding/json"
	"sort"
	"sync"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
)

const (
	presenceWatching   = "watching"
	presenceInSession  = "in-session"
	presenceInTerminal = "in-terminal"
	kindUser           = "user"
	kindGuest          = "guest"
)

// PresenceMember is one person currently in a place or session.
// Tabs counts live sockets so closing one tab does not drop a user
// who still has another tab open.
type PresenceMember struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	Kind       string `json:"kind"`
	Tabs       int    `json:"tabs"`
	Status     string `json:"status"`
	PlaceID    string `json:"placeId,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	TerminalID string `json:"terminalId,omitempty"`
}

type presenceConn struct {
	id         string
	subject    string
	memberID   string
	name       string
	role       string
	kind       string
	placeID    string
	sessionID  string
	terminalID string
	status     string
	principal  access.Principal
}

type presenceState struct {
	mu    sync.Mutex
	conns map[string]*presenceConn
}

func newPresence() *presenceState {
	return &presenceState{conns: map[string]*presenceConn{}}
}

func memberIDOf(p access.Principal) string {
	if p.User.ID != "" {
		return p.User.ID
	}
	if p.Subject != "" {
		return p.Subject
	}
	return "guest"
}

func kindOf(p access.Principal) string {
	if p.Guest {
		return kindGuest
	}
	return kindUser
}

func (ps *presenceState) join(c presenceConn) (PresenceMember, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	cp := c
	ps.conns[c.id] = &cp
	first := ps.tabCountLocked(c.subject) == 1
	return memberFromConn(&cp, 1), first
}

func (ps *presenceState) leave(id string) (presenceConn, PresenceMember, bool, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	c, ok := ps.conns[id]
	if !ok {
		return presenceConn{}, PresenceMember{}, false, false
	}
	delete(ps.conns, id)
	left := *c
	tabs := ps.tabCountLocked(left.subject)
	return left, memberFromConn(&left, tabs), tabs == 0, true
}

func (ps *presenceState) update(id string, fn func(*presenceConn)) (presenceConn, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	c, ok := ps.conns[id]
	if !ok {
		return presenceConn{}, false
	}
	fn(c)
	return *c, true
}

func (ps *presenceState) get(id string) (presenceConn, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	c, ok := ps.conns[id]
	if !ok {
		return presenceConn{}, false
	}
	return *c, true
}

func (ps *presenceState) snapshotConns() []presenceConn {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	out := make([]presenceConn, 0, len(ps.conns))
	for _, c := range ps.conns {
		out = append(out, *c)
	}
	return out
}

func (ps *presenceState) each(fn func(presenceConn)) {
	for _, c := range ps.snapshotConns() {
		fn(c)
	}
}

func (ps *presenceState) tabCountLocked(subject string) int {
	n := 0
	for _, c := range ps.conns {
		if c.subject == subject {
			n++
		}
	}
	return n
}

func memberFromConn(c *presenceConn, tabs int) PresenceMember {
	if tabs < 1 {
		tabs = 1
	}
	return PresenceMember{
		ID: c.memberID, Name: c.name, Role: c.role, Kind: c.kind,
		Tabs: tabs, Status: c.status, PlaceID: c.placeID, SessionID: c.sessionID,
		TerminalID: c.terminalID,
	}
}

func underPlace(st model.State, ancestor, placeID string) bool {
	if ancestor == "" || placeID == "" {
		return false
	}
	if ancestor == placeID {
		return true
	}
	for _, p := range places.FromState(st).Path(placeID) {
		if p.ID == ancestor {
			return true
		}
	}
	return false
}

func (s *Server) canSeePresence(p access.Principal, placeID string) bool {
	if placeID == "" {
		return false
	}
	return access.Can(s.store.Snapshot(), p, placeID, "", model.TickRead)
}

func (s *Server) rosterPlace(viewer access.Principal, placeID string) []PresenceMember {
	st := s.store.Snapshot()
	if !access.Can(st, viewer, placeID, "", model.TickRead) {
		return nil
	}
	return s.collectRoster(st, viewer, func(c presenceConn) bool {
		return underPlace(st, placeID, c.placeID)
	}, placeID)
}

func (s *Server) rosterTerminal(viewer access.Principal, terminalID, placeID string) []PresenceMember {
	st := s.store.Snapshot()
	if !access.Can(st, viewer, placeID, "", model.TickRead) {
		return nil
	}
	return s.collectRoster(st, viewer, func(c presenceConn) bool {
		return c.terminalID == terminalID
	}, placeID)
}

func (s *Server) rosterSession(viewer access.Principal, sessionID, placeID string) []PresenceMember {
	st := s.store.Snapshot()
	if !access.Can(st, viewer, placeID, "", model.TickRead) {
		return nil
	}
	return s.collectRoster(st, viewer, func(c presenceConn) bool {
		return c.sessionID == sessionID
	}, placeID)
}

func (s *Server) collectRoster(st model.State, viewer access.Principal, keep func(presenceConn) bool, rolePlace string) []PresenceMember {
	type agg struct {
		m    PresenceMember
		tabs int
	}
	by := map[string]*agg{}
	s.presence.each(func(c presenceConn) {
		if !keep(c) {
			return
		}
		if c.placeID != "" && !access.Can(st, viewer, c.placeID, "", model.TickRead) {
			return
		}
		memberPlace := c.placeID
		if memberPlace == "" {
			memberPlace = rolePlace
		}
		role := access.EffectiveRole(st, c.principal, memberPlace, "")
		if role == model.RoleNone {
			return
		}
		a, ok := by[c.subject]
		if !ok {
			m := memberFromConn(&c, 1)
			m.Role = role
			by[c.subject] = &agg{m: m, tabs: 1}
			return
		}
		a.tabs++
		a.m.Tabs = a.tabs
		if c.status == presenceInSession {
			a.m.Status = presenceInSession
			a.m.SessionID = c.sessionID
			a.m.PlaceID = c.placeID
		}
		if c.status == presenceInTerminal {
			a.m.Status = presenceInTerminal
			a.m.TerminalID = c.terminalID
			a.m.PlaceID = c.placeID
		}
		if model.Rank(role) > model.Rank(a.m.Role) {
			a.m.Role = role
		}
		if c.name != "" {
			a.m.Name = c.name
		}
	})
	out := make([]PresenceMember, 0, len(by))
	for _, a := range by {
		a.m.Tabs = a.tabs
		out = append(out, a.m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Server) presenceSnapshot(viewer access.Principal) map[string]any {
	st := s.store.Snapshot()
	placeRosters := map[string][]PresenceMember{}
	for _, pl := range st.Places {
		if !access.Can(st, viewer, pl.ID, "", model.TickRead) {
			continue
		}
		placeRosters[pl.ID] = s.rosterPlace(viewer, pl.ID)
	}
	sessionRosters := map[string][]PresenceMember{}
	for _, sess := range st.Sessions {
		if !access.Can(st, viewer, sess.PlaceID, "", model.TickRead) {
			continue
		}
		sessionRosters[sess.ID] = s.rosterSession(viewer, sess.ID, sess.PlaceID)
	}
	terminalRosters := map[string][]PresenceMember{}
	for _, tm := range st.Terminals {
		if !access.Can(st, viewer, tm.PlaceID, "", model.TickRead) {
			continue
		}
		terminalRosters[tm.ID] = s.rosterTerminal(viewer, tm.ID, tm.PlaceID)
	}
	return map[string]any{
		"type":      "presence-snapshot",
		"places":    placeRosters,
		"sessions":  sessionRosters,
		"terminals": terminalRosters,
	}
}

func (s *Server) broadcastPresence() {
	s.mu.Lock()
	watchers := make([]*watcher, 0, len(s.watchers))
	for w := range s.watchers {
		watchers = append(watchers, w)
	}
	s.mu.Unlock()
	for _, w := range watchers {
		b, _ := json.Marshal(s.presenceSnapshot(w.p))
		s.pushWatch(w, b)
	}
	s.pushSessionPresence()
}

func (s *Server) pushSessionPresence() {
	s.mu.Lock()
	hubs := make([]*hub, 0, len(s.hubs))
	for _, h := range s.hubs {
		hubs = append(hubs, h)
	}
	s.mu.Unlock()
	for _, h := range hubs {
		h.mu.Lock()
		var viewer access.Principal
		for _, p := range h.locals {
			viewer = p
			break
		}
		n := len(h.locals)
		h.mu.Unlock()
		if n == 0 {
			continue
		}
		// Every local on this hub already passed TickRead on the
		// session place, so they share the same session roster.
		h.live.BroadcastLocal(map[string]any{
			"type": "presence", "event": "update",
			"placeId": h.placeID, "sessionId": h.live.Meta.ID,
			"roster": s.rosterSession(viewer, h.live.Meta.ID, h.placeID),
			"place":  s.rosterPlace(viewer, h.placeID),
		})
	}
}

func (s *Server) sessionPresencePayload(p access.Principal, h *hub) map[string]any {
	return map[string]any{
		"session": s.rosterSession(p, h.live.Meta.ID, h.placeID),
		"place":   s.rosterPlace(p, h.placeID),
	}
}

func presenceConnFrom(id string, p access.Principal, placeID, sessionID, status, role string) presenceConn {
	name := p.User.Name
	if name == "" {
		name = "guest"
	}
	return presenceConn{
		id: id, subject: p.Subject, memberID: memberIDOf(p),
		name: name, role: role, kind: kindOf(p),
		placeID: placeID, sessionID: sessionID, status: status,
		principal: p,
	}
}
