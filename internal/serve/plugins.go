package serve

import (
	"net/http"
	"strings"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/plugin"
)

func (s *Server) publicPlugins(p access.Principal) []plugin.Info {
	list := s.plugins.List()
	admin := p.User.Owner || access.EffectiveRole(s.store.Snapshot(), p, globalID(s.store.Snapshot()), "") == model.RoleAdmin
	if admin {
		return list
	}
	out := make([]plugin.Info, 0, len(list))
	for _, info := range list {
		info.Dir = ""
		info.Source = ""
		info.Error = ""
		out = append(out, info)
	}
	return out
}

func (s *Server) persistDisabled() {
	_ = s.store.Update(func(st *model.State) error {
		st.Disabled = s.plugins.DisabledNames()
		return nil
	})
}

func (s *Server) apiPluginInstall(w http.ResponseWriter, r *http.Request, p access.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	var body struct {
		Path string `json:"path"`
		URL  string `json:"url"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	var (
		info plugin.Info
		err  error
	)
	switch {
	case strings.TrimSpace(body.URL) != "":
		info, err = s.plugins.InstallGit(strings.TrimSpace(body.URL))
	case strings.TrimSpace(body.Path) != "":
		info, err = s.plugins.InstallPath(strings.TrimSpace(body.Path))
	default:
		writeErr(w, 400, errNeedPathOrURL)
		return
	}
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, info)
}

func (s *Server) apiPluginReload(w http.ResponseWriter, r *http.Request, p access.Principal) {
	if !s.requireAdmin(w, p) {
		return
	}
	if err := s.plugins.Reload(); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.notify()
	writeJSON(w, 200, s.plugins.List())
}

func (s *Server) apiPlugin(w http.ResponseWriter, r *http.Request, p access.Principal, rest string) {
	parts := strings.Split(rest, "/")
	name := parts[0]
	if len(parts) == 2 && parts[1] == "disable" && r.Method == http.MethodPost {
		if !s.requireAdmin(w, p) {
			return
		}
		if err := s.plugins.Disable(name); err != nil {
			writeErr(w, 400, err)
			return
		}
		s.persistDisabled()
		s.notify()
		writeJSON(w, 200, s.plugins.List())
		return
	}
	if len(parts) == 2 && parts[1] == "enable" && r.Method == http.MethodPost {
		if !s.requireAdmin(w, p) {
			return
		}
		if err := s.plugins.Enable(name); err != nil {
			writeErr(w, 400, err)
			return
		}
		s.persistDisabled()
		s.notify()
		writeJSON(w, 200, s.plugins.List())
		return
	}
	if len(parts) == 2 && parts[1] == "reload" && r.Method == http.MethodPost {
		if !s.requireAdmin(w, p) {
			return
		}
		if err := s.plugins.ReloadOne(name); err != nil {
			writeErr(w, 400, err)
			return
		}
		s.notify()
		writeJSON(w, 200, s.plugins.List())
		return
	}
	if len(parts) == 2 && parts[1] == "remove" && r.Method == http.MethodPost {
		if !s.requireAdmin(w, p) {
			return
		}
		if err := s.plugins.Remove(name); err != nil {
			writeErr(w, 400, err)
			return
		}
		s.persistDisabled()
		s.notify()
		writeJSON(w, 200, s.plugins.List())
		return
	}
	if len(parts) == 3 && parts[1] == "panel" && r.Method == http.MethodGet {
		placeID := r.URL.Query().Get("placeId")
		st := s.store.Snapshot()
		if placeID == "" {
			placeID = globalID(st)
		}
		if !access.Can(st, p, placeID, "", model.TickRead) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		if activityPanel(name) && !s.isAdmin(p) {
			writeErr(w, 403, access.ErrForbidden)
			return
		}
		html, err := s.plugins.PanelHTMLAt(name, parts[2], map[string]any{"placeId": placeID})
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]string{"html": html})
		return
	}
	http.NotFound(w, r)
}

func activityPanel(name string) bool {
	return name == "tandem.activity" || name == "activity-log"
}

func (s *Server) isAdmin(p access.Principal) bool {
	st := s.store.Snapshot()
	return p.User.Owner || access.EffectiveRole(st, p, globalID(st), "") == model.RoleAdmin
}

var errNeedPathOrURL = errString("install needs a folder path or a git URL")

type errString string

func (e errString) Error() string { return string(e) }
