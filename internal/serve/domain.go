package serve

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/domainfile"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
	"github.com/mherzog4/tandem/internal/plugin"
)

// workspaceDir is the directory whose DOMAIN.md belongs to placeID.
// Session places use the worker cwd. A defaults/workspace thing may
// point a workspace at an existing absolute directory. Otherwise the
// host keeps a private folder under the data dir.
func (s *Server) workspaceDir(placeID string) (string, error) {
	st := s.store.Snapshot()
	tr := places.FromState(st)
	if _, ok := tr.Place(placeID); !ok {
		return "", places.ErrNotFound
	}
	if dir, ok := sessionCwd(st, placeID); ok {
		return dir, nil
	}
	for _, th := range tr.Resolve(placeID) {
		if th.Kind == model.ThingDefaults && th.Name == "workspace" {
			dir := strings.TrimSpace(th.Content)
			if dir == "" {
				continue
			}
			if !filepath.IsAbs(dir) {
				return "", errors.New("workspace path must be absolute")
			}
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				return "", errors.New("workspace path is not a directory")
			}
			return dir, nil
		}
	}
	for _, anc := range tr.Path(placeID) {
		if dir, ok := sessionCwd(st, anc.ID); ok {
			return dir, nil
		}
	}
	dir := filepath.Join(s.store.DirPath(), "places", placeID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func sessionCwd(st model.State, placeID string) (string, bool) {
	for _, sess := range st.Sessions {
		if sess.PlaceID == placeID && sess.Cwd != "" {
			return sess.Cwd, true
		}
	}
	return "", false
}

func (s *Server) apiPlaceDomain(w http.ResponseWriter, r *http.Request, p access.Principal, placeID string) {
	st := s.store.Snapshot()
	if !access.Can(st, p, placeID, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if s.domain == nil {
		writeErr(w, 500, errors.New("domain board unavailable"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		snap, err := s.domain.Read(placeID)
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		snap.CanWrite = access.Can(st, p, placeID, "", model.TickWrite)
		snap.Workspace = "" // do not leak host paths to readers
		writeJSON(w, 200, snap)
	case http.MethodPost:
		if !access.Can(st, p, placeID, "", model.TickWrite) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		var body struct {
			Op       string `json:"op"`
			ID       string `json:"id"`
			CardType string `json:"cardType"`
			Text     string `json:"text"`
			CodeName string `json:"codeName"`
			ToIndex  int    `json:"toIndex"`
		}
		if err := readJSON(r, &body); err != nil {
			writeErr(w, 400, err)
			return
		}
		author := p.User.Name
		if author == "" {
			author = "host"
		}
		var (
			snap plugin.Snapshot
			err  error
		)
		switch body.Op {
		case "add":
			snap, err = s.domain.Add(placeID, body.CardType, body.Text, author)
		case "edit":
			snap, err = s.domain.Edit(placeID, body.ID, body.Text, author)
		case "confirm":
			snap, err = s.domain.Confirm(placeID, body.ID)
		case "delete":
			snap, err = s.domain.Delete(placeID, body.ID)
		case "move":
			snap, err = s.domain.Move(placeID, body.ID, body.ToIndex)
		case "alias":
			snap, err = s.domain.Alias(placeID, body.ID, body.CodeName)
		default:
			writeErr(w, 400, errors.New("unknown domain op"))
			return
		}
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		s.syncSessionBoard(placeID, snap.Cards)
		if s.domain != nil {
			if merged, err := s.domain.Cards(placeID); err == nil {
				s.syncSessionBoard(placeID, merged)
			}
		}
		s.plugins.Hook("domain-updated", map[string]any{"placeId": placeID})
		s.notify()
		snap.CanWrite = true
		snap.Workspace = ""
		writeJSON(w, 200, snap)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

func (s *Server) apiPlaceWorkspace(w http.ResponseWriter, r *http.Request, p access.Principal, placeID string) {
	st := s.store.Snapshot()
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !access.Can(st, p, placeID, "", model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	for _, existing := range st.Things {
		if existing.PlaceID == placeID && existing.Kind == model.ThingDefaults && existing.Name == "workspace" {
			if !access.Can(st, p, placeID, existing.ID, model.TickWrite) {
				writeErr(w, 403, access.ErrForbidden)
				return
			}
		}
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	dir := strings.TrimSpace(body.Path)
	if dir == "" || !filepath.IsAbs(dir) {
		writeErr(w, 400, errors.New("workspace path must be absolute"))
		return
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		writeErr(w, 400, errors.New("workspace path is not a directory"))
		return
	}
	if err := s.store.Update(func(st *model.State) error {
		_, err := places.PutThing(st, placeID, model.ThingDefaults, "workspace", dir, false, "")
		return err
	}); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) persistSessionDomain(placeID string, cards []board.Card) {
	dir, err := s.workspaceDir(placeID)
	if err != nil {
		return
	}
	_, _ = domainfile.WriteConfined(dir, cards)
	if s.domain != nil {
		_, _ = s.domain.Replace(placeID, cards)
	}
}

func (s *Server) syncSessionBoard(placeID string, cards []board.Card) {
	st := s.store.Snapshot()
	for _, sess := range st.Sessions {
		if sess.PlaceID != placeID {
			continue
		}
		if lv := s.workers.Get(sess.ID); lv != nil {
			merged := plugin.MergeCards(cards, proposedCards(lv.Board.Cards()))
			lv.Board.Load(merged)
			lv.BroadcastJSON(map[string]any{"type": "board-state", "cards": merged})
		}
	}
}

func proposedCards(cards []board.Card) []board.Card {
	var out []board.Card
	for _, c := range cards {
		if c.State == board.StateProposed {
			out = append(out, c)
		}
	}
	return out
}
