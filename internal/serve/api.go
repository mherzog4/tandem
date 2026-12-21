package serve

import (
	"net/http"
	"strings"
	"time"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
	"github.com/mherzog4/tandem/internal/store"
)

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	switch {
	case path == "auth/redeem" && r.Method == http.MethodPost:
		s.apiRedeem(w, r)
		return
	case path == "auth/owner" && r.Method == http.MethodPost:
		s.apiOwnerLogin(w, r)
		return
	}

	p, err := s.principal(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	switch {
	case path == "me" && r.Method == http.MethodGet:
		writeJSON(w, 200, map[string]any{"id": p.User.ID, "name": p.User.Name, "owner": p.User.Owner})
	case path == "state" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.publicState(p))
	case path == "places" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.publicState(p)["places"])
	case path == "places" && r.Method == http.MethodPost:
		s.apiCreatePlace(w, r, p)
	case strings.HasPrefix(path, "places/"):
		s.apiPlace(w, r, p, strings.TrimPrefix(path, "places/"))
	case path == "things" && r.Method == http.MethodPost:
		s.apiPutThing(w, r, p)
	case strings.HasPrefix(path, "things/") && r.Method == http.MethodDelete:
		s.apiDeleteThing(w, r, p, strings.TrimPrefix(path, "things/"))
	case path == "users" && r.Method == http.MethodGet:
		s.apiUsers(w, r, p)
	case path == "groups" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.store.Snapshot().Groups)
	case path == "groups" && r.Method == http.MethodPost:
		s.apiCreateGroup(w, r, p)
	case strings.HasPrefix(path, "groups/") && r.Method == http.MethodPatch:
		s.apiPatchGroup(w, r, p, strings.TrimPrefix(path, "groups/"))
	case path == "invites" && r.Method == http.MethodGet:
		s.apiListInvites(w, r, p)
	case path == "invites" && r.Method == http.MethodPost:
		s.apiCreateInvite(w, r, p)
	case strings.HasPrefix(path, "invites/") && strings.HasSuffix(path, "/revoke") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(path, "invites/"), "/revoke")
		s.apiRevokeInvite(w, r, p, id)
	case path == "grants" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.store.Snapshot().Grants)
	case path == "grants" && r.Method == http.MethodPost:
		s.apiPutGrant(w, r, p)
	case strings.HasPrefix(path, "grants/") && r.Method == http.MethodDelete:
		s.apiDeleteGrant(w, r, p, strings.TrimPrefix(path, "grants/"))
	case path == "sessions" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.publicState(p)["sessions"])
	case path == "sessions" && r.Method == http.MethodPost:
		s.apiStartSession(w, r, p)
	case strings.HasPrefix(path, "sessions/"):
		s.apiSession(w, r, p, strings.TrimPrefix(path, "sessions/"))
	case path == "terminals" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.publicState(p)["terminals"])
	case path == "terminals" && r.Method == http.MethodPost:
		s.apiStartTerminal(w, r, p)
	case strings.HasPrefix(path, "terminals/"):
		s.apiTerminal(w, r, p, strings.TrimPrefix(path, "terminals/"))
	case path == "plugins" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.publicPlugins(p))
	case path == "plugins/reload" && r.Method == http.MethodPost:
		s.apiPluginReload(w, r, p)
	case path == "plugins/install" && r.Method == http.MethodPost:
		s.apiPluginInstall(w, r, p)
	case strings.HasPrefix(path, "plugins/"):
		s.apiPlugin(w, r, p, strings.TrimPrefix(path, "plugins/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) apiRedeem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Invite string `json:"invite"`
		Name   string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	var user model.User
	var tok string
	err := s.store.Update(func(st *model.State) error {
		u, t, err := access.RedeemInvite(st, body.Invite, body.Name)
		user, tok = u, t
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.plugins.Hook("guest-joined", map[string]any{"name": user.Name})
	s.notify()
	writeJSON(w, 200, map[string]any{"token": tok, "user": map[string]any{"id": user.ID, "name": user.Name}})
}

func (s *Server) apiOwnerLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	p, err := access.Lookup(s.store.Snapshot(), body.Token)
	if err != nil || !p.User.Owner {
		writeErr(w, 401, access.ErrUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "tandem_token", Value: body.Token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	writeJSON(w, 200, map[string]any{"ok": true, "name": p.User.Name})
}

func (s *Server) apiCreatePlace(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body struct {
		ParentID string `json:"parentId"`
		Kind     string `json:"kind"`
		Name     string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	st := s.store.Snapshot()
	if body.ParentID == "" {
		body.ParentID = globalID(st)
	}
	if !access.Can(st, p, body.ParentID, "", model.TickWrite) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	var created model.Place
	err := s.store.Update(func(st *model.State) error {
		pl, err := places.CreatePlace(st, body.ParentID, body.Kind, body.Name)
		created = pl
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.plugins.Hook("place-created", map[string]any{"id": created.ID, "name": created.Name, "kind": created.Kind})
	s.notify()
	writeJSON(w, 200, created)
}

func (s *Server) apiPlace(w http.ResponseWriter, r *http.Request, p access.Principal, rest string) {
	parts := strings.Split(rest, "/")
	id := parts[0]
	st := s.store.Snapshot()
	if !access.Can(st, p, id, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if len(parts) == 2 && parts[1] == "presence" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{
			"placeId": id,
			"members": s.rosterPlace(p, id),
		})
		return
	}
	if len(parts) == 2 && parts[1] == "domain" {
		s.apiPlaceDomain(w, r, p, id)
		return
	}
	if len(parts) == 2 && parts[1] == "workspace" {
		s.apiPlaceWorkspace(w, r, p, id)
		return
	}
	if len(parts) == 2 && parts[1] == "machine" {
		s.apiPlaceMachine(w, r, p, id)
		return
	}
	if len(parts) == 2 && parts[1] == "terminals" && r.Method == http.MethodGet {
		var out []model.Terminal
		for _, tm := range st.Terminals {
			if tm.PlaceID != id {
				continue
			}
			if lv := s.terminals.Get(tm.ID); lv != nil {
				tm = lv.Status()
			}
			out = append(out, tm)
		}
		writeJSON(w, 200, out)
		return
	}
	if len(parts) == 2 && parts[1] == "things" && r.Method == http.MethodGet {
		resolved := places.FromState(st).Resolve(id)
		var out []places.Resolved
		for _, th := range resolved {
			if access.Can(st, p, id, th.ID, model.TickRead) {
				out = append(out, redactThing(st, p, id, th))
			}
		}
		writeJSON(w, 200, out)
		return
	}
	switch r.Method {
	case http.MethodGet:
		pl, ok := places.FromState(st).Place(id)
		if !ok {
			writeErr(w, 404, places.ErrNotFound)
			return
		}
		tr := places.FromState(st)
		var pathOut []model.Place
		for _, anc := range tr.Path(id) {
			if access.Can(st, p, anc.ID, "", model.TickRead) {
				pathOut = append(pathOut, anc)
			}
		}
		var kids []model.Place
		for _, ch := range tr.Children(id) {
			if access.Can(st, p, ch.ID, "", model.TickRead) {
				kids = append(kids, ch)
			}
		}
		var things []places.Resolved
		for _, th := range tr.Resolve(id) {
			if access.Can(st, p, id, th.ID, model.TickRead) {
				things = append(things, redactThing(st, p, id, th))
			}
		}
		writeJSON(w, 200, map[string]any{
			"place":    pl,
			"path":     pathOut,
			"children": kids,
			"things":   things,
			"role":     access.EffectiveRole(st, p, id, ""),
			"presence": s.rosterPlace(p, id),
			"machine":  s.machineView(st, p, id),
			"caps":     CapsFor(access.EffectiveRole(st, p, id, ""), policyOf(st, id)),
		})
	case http.MethodPatch:
		if !access.Can(st, p, id, "", model.TickAdmin) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		var body struct {
			Name    string `json:"name"`
			Private *bool  `json:"private"`
			Policy  string `json:"policy"`
		}
		if err := readJSON(r, &body); err != nil {
			writeErr(w, 400, err)
			return
		}
		var updated model.Place
		err := s.store.Update(func(st *model.State) error {
			pl, err := places.UpdatePlace(st, id, body.Name, body.Private, body.Policy)
			updated = pl
			return err
		})
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		s.notify()
		writeJSON(w, 200, updated)
	case http.MethodDelete:
		if !access.Can(st, p, id, "", model.TickAdmin) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		var stopTerms []string
		if err := s.store.Update(func(st *model.State) error {
			for _, tm := range st.Terminals {
				if tm.PlaceID == id {
					stopTerms = append(stopTerms, tm.ID)
				}
			}
			return places.DeletePlace(st, id)
		}); err != nil {
			writeErr(w, 400, err)
			return
		}
		for _, sess := range st.Sessions {
			if sess.PlaceID == id {
				s.workers.Stop(sess.ID)
			}
		}
		for _, tid := range stopTerms {
			s.terminals.Stop(tid)
		}
		s.notify()
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

func (s *Server) apiPutThing(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body struct {
		PlaceID    string `json:"placeId"`
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Content    string `json:"content"`
		Disabled   bool   `json:"disabled"`
		OverrideOf string `json:"overrideOf"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	st := s.store.Snapshot()
	need := model.TickWrite
	if isMachineKind(body.Kind) {
		need = model.TickAdmin
	}
	if !access.Can(st, p, body.PlaceID, "", need) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	for _, existing := range st.Things {
		if existing.PlaceID == body.PlaceID && existing.Kind == body.Kind && existing.Name == body.Name {
			if !access.Can(st, p, body.PlaceID, existing.ID, need) {
				writeErr(w, 403, access.ErrForbidden)
				return
			}
		}
	}
	if isMachineKind(body.Kind) {
		target, err := machineParse(body.Content)
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		encoded, err := machineEncode(target)
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		body.Content = encoded
		if body.Name == "" {
			body.Name = "default"
		}
	}
	var th model.Thing
	err := s.store.Update(func(st *model.State) error {
		var err error
		th, err = places.PutThing(st, body.PlaceID, body.Kind, body.Name, body.Content, body.Disabled, body.OverrideOf)
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, th)
}

func (s *Server) apiDeleteThing(w http.ResponseWriter, r *http.Request, p access.Principal, id string) {
	st := s.store.Snapshot()
	var placeID string
	for _, th := range st.Things {
		if th.ID == id {
			placeID = th.PlaceID
		}
	}
	if placeID == "" {
		writeErr(w, 404, places.ErrNotFound)
		return
	}
	need := model.TickWrite
	for _, th := range st.Things {
		if th.ID == id && isMachineKind(th.Kind) {
			need = model.TickAdmin
		}
	}
	if !access.Can(st, p, placeID, id, need) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if err := s.store.Update(func(st *model.State) error { return places.DeleteThing(st, id) }); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiUsers(w http.ResponseWriter, r *http.Request, p access.Principal) {
	st := s.store.Snapshot()
	if !p.User.Owner && access.EffectiveRole(st, p, globalID(st), "") != model.RoleAdmin {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	type pub struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Owner bool   `json:"owner"`
	}
	var out []pub
	for _, u := range st.Users {
		out = append(out, pub{u.ID, u.Name, u.Owner})
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiCreateGroup(w http.ResponseWriter, r *http.Request, p access.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	var g model.Group
	err := s.store.Update(func(st *model.State) error {
		var err error
		g, err = access.CreateGroup(st, body.Name)
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, g)
}

func (s *Server) apiPatchGroup(w http.ResponseWriter, r *http.Request, p access.Principal, id string) {
	if !s.requireAdmin(w, p) {
		return
	}
	var body struct {
		Members []string `json:"members"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	var g model.Group
	err := s.store.Update(func(st *model.State) error {
		var err error
		g, err = access.SetGroupMembers(st, id, body.Members)
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, g)
}

func (s *Server) apiListInvites(w http.ResponseWriter, r *http.Request, p access.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	type pub struct {
		ID      string `json:"id"`
		PlaceID string `json:"placeId"`
		Role    string `json:"role"`
		Revoked bool   `json:"revoked"`
	}
	var out []pub
	for _, inv := range s.store.Snapshot().Invites {
		out = append(out, pub{inv.ID, inv.PlaceID, inv.Role, inv.Revoked})
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiCreateInvite(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body struct {
		PlaceID string `json:"placeId"`
		Role    string `json:"role"`
		GroupID string `json:"groupId"`
		Hours   int    `json:"hours"`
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
	if body.Role == "" {
		body.Role = model.RoleParticipant
	}
	if body.GroupID != "" && !p.User.Owner && access.EffectiveRole(st, p, globalID(st), "") != model.RoleAdmin {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	var inv model.Invite
	var raw string
	err := s.store.Update(func(st *model.State) error {
		var err error
		ttl := time.Duration(body.Hours) * time.Hour
		inv, raw, err = access.CreateInvite(st, body.PlaceID, body.Role, body.GroupID, ttl)
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]any{
		"id": inv.ID, "placeId": inv.PlaceID, "role": inv.Role,
		"token": raw, "url": s.AddrHint() + "/invite/" + raw,
	})
}

func (s *Server) apiRevokeInvite(w http.ResponseWriter, r *http.Request, p access.Principal, id string) {
	if !s.requireAdmin(w, p) {
		return
	}
	if err := s.store.Update(func(st *model.State) error { return access.RevokeInvite(st, id) }); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiPutGrant(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body model.Grant
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	st := s.store.Snapshot()
	if !access.Can(st, p, body.PlaceID, "", model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	var g model.Grant
	err := s.store.Update(func(st *model.State) error {
		var err error
		g, err = access.PutGrant(st, body.PlaceID, body.ThingID, body.Subject, body.Role)
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, g)
}

func (s *Server) apiDeleteGrant(w http.ResponseWriter, r *http.Request, p access.Principal, id string) {
	st := s.store.Snapshot()
	var placeID string
	for _, g := range st.Grants {
		if g.ID == id {
			placeID = g.PlaceID
		}
	}
	if !access.Can(st, p, placeID, "", model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if err := s.store.Update(func(st *model.State) error { return access.DeleteGrant(st, id) }); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiStartSession(w http.ResponseWriter, r *http.Request, p access.Principal) {
	var body struct {
		ParentID string   `json:"parentId"`
		Name     string   `json:"name"`
		Command  []string `json:"command"`
		Cwd      string   `json:"cwd"`
		Policy   string   `json:"policy"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	st := s.store.Snapshot()
	if body.ParentID == "" {
		body.ParentID = globalID(st)
	}
	if !access.Can(st, p, body.ParentID, "", model.TickSubmit) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if body.Name == "" {
		body.Name = "session"
	}
	if len(body.Command) == 0 {
		body.Command = defaultCommand(st, body.ParentID)
	}
	if body.Cwd == "" {
		body.Cwd, _ = osGetwd()
	}
	probe := st
	place, err := places.CreatePlace(&probe, body.ParentID, model.KindSession, body.Name)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if body.Policy != "" {
		if _, err := places.UpdatePlace(&probe, place.ID, "", nil, body.Policy); err != nil {
			writeErr(w, 400, err)
			return
		}
		place.Policy = body.Policy
	}
	now := timeNow()
	sess := model.Session{
		ID: store.NewID(), PlaceID: place.ID, Command: body.Command, Cwd: body.Cwd,
		Status: "idle", Policy: place.Policy, Mode: model.ModeAgent, CreatedAt: now, UpdatedAt: now,
	}
	live, err := s.workers.Start(sess)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	meta := live.Status()
	err = s.store.Update(func(st *model.State) error {
		st.Places = append(st.Places, place)
		access.EnsureGuestGrant(st, place.ID, model.RoleParticipant)
		st.Sessions = append(st.Sessions, meta)
		return nil
	})
	if err != nil {
		live.Close()
		writeErr(w, 500, err)
		return
	}
	s.attachHub(live, place.ID)
	s.plugins.Hook("session-started", map[string]any{"id": meta.ID, "placeId": place.ID, "command": meta.Command})
	s.notify()
	writeJSON(w, 200, meta)
}

func (s *Server) apiSession(w http.ResponseWriter, r *http.Request, p access.Principal, rest string) {
	parts := strings.Split(rest, "/")
	id := parts[0]
	st := s.store.Snapshot()
	var sess model.Session
	for _, x := range st.Sessions {
		if x.ID == id {
			sess = x
		}
	}
	if sess.ID == "" {
		writeErr(w, 404, places.ErrNotFound)
		return
	}
	if !access.Can(st, p, sess.PlaceID, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if len(parts) == 2 && parts[1] == "presence" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{
			"sessionId": id,
			"placeId":   sess.PlaceID,
			"members":   s.rosterSession(p, id, sess.PlaceID),
		})
		return
	}
	if len(parts) >= 2 && parts[1] == "chat" {
		s.apiSessionChat(w, r, p, sess, parts)
		return
	}
	if len(parts) == 2 && parts[1] == "mode" {
		s.apiSessionMode(w, r, p, sess)
		return
	}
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
	if !access.Can(st, p, sess.PlaceID, "", model.TickAdmin) {
		sess.JoinURL = ""
	}
	if len(parts) == 2 && parts[1] == "stop" && r.Method == http.MethodPost {
		if !access.Can(st, p, sess.PlaceID, "", model.TickAdmin) && !access.Can(st, p, sess.PlaceID, "", model.TickSubmit) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		s.workers.Stop(id)
		s.mu.Lock()
		h := s.hubs[id]
		s.mu.Unlock()
		if h != nil {
			h.revokeControl()
			h.clearHalt()
			h.publishChrome()
		}
		s.plugins.Hook("session-ended", map[string]any{"id": id})
		s.notify()
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, 200, sess)
}

func (s *Server) requireAdmin(w http.ResponseWriter, p access.Principal) bool {
	st := s.store.Snapshot()
	if p.User.Owner || access.EffectiveRole(st, p, globalID(st), "") == model.RoleAdmin {
		return true
	}
	writeErr(w, 403, access.ErrForbidden)
	return false
}

func defaultCommand(st model.State, placeID string) []string {
	for _, th := range places.FromState(st).Resolve(placeID) {
		if th.Kind == model.ThingAgent && th.Name == "default" && strings.TrimSpace(th.Content) != "" {
			return strings.Fields(th.Content)
		}
	}
	return []string{"sh"}
}
