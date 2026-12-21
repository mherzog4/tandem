// Package serve is the persistent host server: places, identities,
// RBAC, multi-session workers, plugins, and the web app shell. The
// encrypted relay stays optional ciphertext transport; this process
// is the authority for auth and roles.
package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/broker"
	"github.com/mherzog4/tandem/internal/desktop"
	"github.com/mherzog4/tandem/internal/guard"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
	"github.com/mherzog4/tandem/internal/plugin"
	"github.com/mherzog4/tandem/internal/store"
	"github.com/mherzog4/tandem/internal/term"
	"github.com/mherzog4/tandem/internal/worker"
	"github.com/mherzog4/tandem/web"
)

// Options configure a Server.
type Options struct {
	Addr           string
	DataDir        string
	Relay          string
	BaseURL        string
	DesktopControl bool
	StrictControl  bool
	SSHDialTimeout time.Duration
}

// Server is the host daemon.
type Server struct {
	opt       Options
	store     *store.Store
	workers   *worker.Manager
	terminals *term.Manager
	plugins   *plugin.Manager
	domain    *plugin.DomainBoard
	http      *http.Server

	mu       sync.Mutex
	hubs     map[string]*hub // session id -> live wiring
	watchers map[*watcher]struct{}
	presence *presenceState
	ownerTok string
	guard    *guard.Guard
	desk     *desktop.Driver
	termWG   sync.WaitGroup
	closed   bool
}

type watcher struct {
	id   string
	ch   chan []byte
	p    access.Principal
	conn *websocket.Conn
}

type hub struct {
	live    *worker.Live
	broker  *broker.Broker
	placeID string
	idents  map[string]access.Principal // relay conn -> principal
	locals  map[*websocket.Conn]access.Principal
	connIDs map[*websocket.Conn]string
	mu      sync.Mutex

	tabs        map[string]chromeTab
	tabOrder    []string
	holder      string
	holderName  string
	hostTab     string
	hostSharing bool
	requests    []chromeRequest
	halt        *chromeHalt
	desktopOn   bool
	desk        *desktop.Driver
	deskLine    guard.LineBuf
	keyLine     guard.LineBuf
}

// New opens durable state and prepares plugins. Call ListenAndServe to run.
func New(opt Options) (*Server, error) {
	if opt.Addr == "" {
		opt.Addr = "127.0.0.1:8787"
	}
	st, ownerTok, err := store.Open(opt.DataDir)
	if err != nil {
		return nil, err
	}
	if opt.DataDir == "" {
		opt.DataDir = st.DirPath()
	}
	pluginDir := filepath.Join(st.DirPath(), "plugins")
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		st.Close()
		return nil, err
	}
	if err := plugin.InstallExample(pluginDir); err != nil {
		st.Close()
		return nil, err
	}
	domain := plugin.NewDomainBoard(nil)
	pm := plugin.NewManager([]string{pluginDir}, plugin.NewActivityLog(), domain)
	pm.SetDisabled(st.Snapshot().Disabled)
	if err := pm.Reload(); err != nil {
		// A broken optional plugin must not keep the host from starting.
		fmt.Fprintf(os.Stderr, "tandem serve: plugin reload: %v\n", err)
	}
	s := &Server{
		opt:       opt,
		store:     st,
		workers:   worker.NewManager(opt.Relay),
		terminals: term.NewManager(term.Options{DialTimeout: opt.SSHDialTimeout}),
		plugins:   pm,
		domain:    domain,
		hubs:      map[string]*hub{},
		watchers:  map[*watcher]struct{}{},
		presence:  newPresence(),
		ownerTok:  ownerTok,
		guard:     guard.New(),
	}
	if opt.DesktopControl {
		d, err := desktop.Start()
		if err != nil {
			fmt.Fprintf(os.Stderr, "tandem serve: desktop control: %v\n", err)
		} else {
			s.desk = d
		}
	}
	if s.ownerTok == "" {
		s.ownerTok = store.OwnerTokenFile(st.DirPath())
	}
	domain.SetResolver(s.workspaceDir)
	return s, nil
}

// OwnerToken is the bootstrap owner bearer token (also saved on disk).
func (s *Server) OwnerToken() string { return s.ownerTok }

// DataDir is the private state directory.
func (s *Server) DataDir() string { return s.store.DirPath() }

// Handler is the HTTP handler (tests use this with httptest).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/ice", s.serveICE)
	mux.HandleFunc("/api/", s.serveAPI)
	mux.HandleFunc("/ws", s.serveWatch)
	mux.HandleFunc("/ws/session/", s.serveSessionWS)
	mux.HandleFunc("/ws/terminal/", s.serveTerminalWS)
	mux.HandleFunc("/static/", func(w http.ResponseWriter, r *http.Request) {
		http.StripPrefix("/static/", http.FileServerFS(web.Assets)).ServeHTTP(w, r)
	})
	mux.HandleFunc("/session/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web.Assets, "session.html")
	})
	mux.HandleFunc("/terminal/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web.Assets, "terminal.html")
	})
	mux.HandleFunc("/invite/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web.Assets, "roam.html")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, web.Assets, "roam.html")
	})
	return mux
}

// ListenAndServe binds Addr and serves until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opt.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve serves on ln until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.http = &http.Server{Handler: s.Handler()}
	_ = s.store.WritePID(os.Getpid())
	errCh := make(chan error, 1)
	go func() { errCh <- s.http.Serve(ln) }()
	select {
	case <-ctx.Done():
		shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.http.Shutdown(shCtx)
		s.Close()
		return nil
	case err := <-errCh:
		s.Close()
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

// Close stops workers and plugins.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.workers.CloseAll()
	s.terminals.CloseAll()
	s.termWG.Wait()
	s.plugins.Close()
	if s.desk != nil {
		s.desk.Close()
		s.desk = nil
	}
	s.store.ClearPID()
	s.store.Close()
}

var defaultICE = []byte(`[{"urls":"stun:stun.l.google.com:19302"}]`)

func (s *Server) serveICE(w http.ResponseWriter, r *http.Request) {
	if _, err := s.principal(r); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(parseICE(os.Getenv("TANDEM_ICE_SERVERS")))
}

func parseICE(v string) []byte {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultICE
	}
	var arr []map[string]any
	if json.Unmarshal([]byte(v), &arr) != nil {
		return defaultICE
	}
	return []byte(v)
}

// AddrHint is the URL a local browser should open.
func (s *Server) AddrHint() string {
	if s.opt.BaseURL != "" {
		return strings.TrimSuffix(s.opt.BaseURL, "/")
	}
	return "http://" + s.opt.Addr
}

func (s *Server) principal(r *http.Request) (access.Principal, error) {
	tok := bearer(r)
	if tok == "" {
		return access.Principal{}, access.ErrUnauthorized
	}
	return access.Lookup(s.store.Snapshot(), tok)
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	if c, err := r.Cookie("tandem_token"); err == nil {
		return c.Value
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func readJSON(r *http.Request, v any) error {
	defer func() { _ = r.Body.Close() }()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func (s *Server) notify() {
	s.dropRevokedGuests()
	s.refreshPresenceRoles()
	s.mu.Lock()
	watchers := make([]*watcher, 0, len(s.watchers))
	for w := range s.watchers {
		watchers = append(watchers, w)
	}
	s.mu.Unlock()
	for _, w := range watchers {
		b, _ := json.Marshal(map[string]any{"type": "state", "state": s.publicState(w.p)})
		s.pushWatch(w, b)
		snap, _ := json.Marshal(s.presenceSnapshot(w.p))
		s.pushWatch(w, snap)
	}
	s.pushSessionPresence()
}

func (s *Server) pushWatch(w *watcher, b []byte) {
	select {
	case w.ch <- b:
	default:
		// Slow watcher: drop the frame. The next notify or presence
		// snapshot restores the roster; the watch loop also refilters.
	}
}

func (s *Server) refreshPresenceRoles() {
	st := s.store.Snapshot()
	s.presence.each(func(c presenceConn) {
		if c.placeID == "" {
			return
		}
		role := access.EffectiveRole(st, c.principal, c.placeID, "")
		if role != c.role {
			s.presence.update(c.id, func(pc *presenceConn) { pc.role = role })
		}
	})
}

func (s *Server) dropRevokedGuests() {
	st := s.store.Snapshot()
	s.mu.Lock()
	hubs := make([]*hub, 0, len(s.hubs))
	for _, h := range s.hubs {
		hubs = append(hubs, h)
	}
	s.mu.Unlock()
	for _, h := range hubs {
		link := h.live.Link()
		if link == nil {
			continue
		}
		h.mu.Lock()
		for conn, p := range h.idents {
			if !access.Can(st, p, h.placeID, "", model.TickRead) {
				link.Drop(conn)
			}
		}
		for conn, p := range h.locals {
			if !access.Can(st, p, h.placeID, "", model.TickRead) {
				_ = conn.Close(websocket.StatusPolicyViolation, "access revoked")
			}
		}
		h.mu.Unlock()
	}
}

func (s *Server) serveWatch(w http.ResponseWriter, r *http.Request) {
	p, err := s.principal(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	wt := &watcher{id: store.NewID(), ch: make(chan []byte, 32), p: p, conn: conn}
	s.mu.Lock()
	s.watchers[wt] = struct{}{}
	s.mu.Unlock()
	placeID := ""
	if gid := globalID(s.store.Snapshot()); gid != "" && s.canSeePresence(p, gid) {
		placeID = gid
	}
	role := model.RoleNone
	if placeID != "" {
		role = access.EffectiveRole(s.store.Snapshot(), p, placeID, "")
	}
	s.presence.join(presenceConnFrom("watch:"+wt.id, p, placeID, "", presenceWatching, role))
	s.broadcastPresence()
	defer func() {
		s.mu.Lock()
		delete(s.watchers, wt)
		s.mu.Unlock()
		s.presence.leave("watch:" + wt.id)
		s.broadcastPresence()
	}()

	hello, _ := json.Marshal(map[string]any{"type": "state", "state": s.publicState(p)})
	_ = conn.Write(r.Context(), websocket.MessageText, hello)
	snap, _ := json.Marshal(s.presenceSnapshot(p))
	_ = conn.Write(r.Context(), websocket.MessageText, snap)

	errCh := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				errCh <- err
				return
			}
			s.handleWatch(wt, data)
		}
	}()
	for {
		select {
		case <-r.Context().Done():
			return
		case err := <-errCh:
			_ = err
			return
		case msg := <-wt.ch:
			out := msg
			var peek map[string]any
			if json.Unmarshal(msg, &peek) == nil {
				switch peek["type"] {
				case "state":
					filtered, _ := json.Marshal(map[string]any{"type": "state", "state": s.publicState(p)})
					out = filtered
				case "presence-snapshot", "presence":
					// Recompute so a queued roster cannot outlive a revoke.
					filtered, _ := json.Marshal(s.presenceSnapshot(p))
					out = filtered
				}
			}
			if err := conn.Write(r.Context(), websocket.MessageText, out); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleWatch(wt *watcher, data []byte) {
	var msg struct {
		Type    string  `json:"type"`
		PlaceID string  `json:"placeId"`
		T       float64 `json:"t"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	switch msg.Type {
	case "ping":
		b, _ := json.Marshal(map[string]any{"type": "pong", "t": msg.T})
		s.pushWatch(wt, b)
	case "here":
		if msg.PlaceID == "" || !s.canSeePresence(wt.p, msg.PlaceID) {
			return
		}
		role := access.EffectiveRole(s.store.Snapshot(), wt.p, msg.PlaceID, "")
		s.presence.update("watch:"+wt.id, func(c *presenceConn) {
			c.placeID = msg.PlaceID
			c.sessionID = ""
			c.status = presenceWatching
			c.role = role
		})
		s.broadcastPresence()
	}
}

func (s *Server) publicState(p access.Principal) map[string]any {
	st := s.store.Snapshot()
	var placesOut []model.Place
	for _, pl := range st.Places {
		if access.Can(st, p, pl.ID, "", model.TickRead) {
			placesOut = append(placesOut, pl)
		}
	}
	var sessions []model.Session
	for _, sess := range st.Sessions {
		if access.Can(st, p, sess.PlaceID, "", model.TickRead) {
			if lv := s.workers.Get(sess.ID); lv != nil {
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
			sessions = append(sessions, sess)
		}
	}
	var terminals []model.Terminal
	for _, tm := range st.Terminals {
		if access.Can(st, p, tm.PlaceID, "", model.TickRead) {
			if lv := s.terminals.Get(tm.ID); lv != nil {
				tm = lv.Status()
			}
			terminals = append(terminals, tm)
		}
	}
	return map[string]any{
		"places":    placesOut,
		"sessions":  sessions,
		"terminals": terminals,
		"plugins":   s.publicPlugins(p),
		"me": map[string]any{
			"id": p.User.ID, "name": p.User.Name, "owner": p.User.Owner,
			"admin": p.User.Owner || access.EffectiveRole(st, p, globalID(st), "") == model.RoleAdmin,
		},
	}
}

func globalID(st model.State) string {
	if g, ok := places.FromState(st).Global(); ok {
		return g.ID
	}
	return ""
}
