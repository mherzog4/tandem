// Package relay implements the stateless session relay (PRD §8.1 #2).
//
// The relay forwards frames between one host and its guests and holds no
// session content: binary WebSocket messages are opaque payloads passed
// through verbatim (ciphertext once issue #4 lands). The only messages
// the relay itself originates are text-frame presence events. Nothing is
// persisted; a relay restart drops sessions and hosts reconnect (NFR3 is
// handled host-side).
package relay

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/room"
	"github.com/mherzog4/tandem/web"
)

// MaxParticipants counts the host plus guests (PRD non-goal 2: no more
// than three participants per session).
const MaxParticipants = 3

// Presence is the only relay-originated message, sent as a text frame so
// clients can distinguish it from opaque binary payloads.
type Presence struct {
	Type  string `json:"type"`  // always "presence"
	Event string `json:"event"` // "join" or "leave"
	Name  string `json:"name"`
	// Conn is the guest connection's relay-assigned ID. Only the host
	// gets it, and only when it asked for tagged frames (?tag=1).
	Conn string `json:"conn,omitempty"`
}

// HostGracePeriod is how long a session outlives a disconnected host so
// a network blip doesn't kill guest links (NFR3). The host reclaims the
// session with the resume token from its hello.
const HostGracePeriod = 2 * time.Minute

type session struct {
	mu          sync.Mutex
	host        *websocket.Conn            // nil while the host is disconnected
	guests      map[*websocket.Conn]string // conn -> display name
	resumeToken string
	reapTimer   *time.Timer // armed while host is disconnected
	// allowedEmails, when non-empty, restricts who may join (FR22).
	// Claimed, not verified — see docs/protocol.md.
	allowedEmails map[string]bool
	// approval, when set by the host, holds each new guest in a waiting
	// room until the host admits it (link-leak defense). pending tracks
	// guests awaiting a decision, keyed by a random connection id.
	approval bool
	pending  map[string]*pendingGuest
	// tagged is set when the connected host asked (?tag=1) for guest
	// frames prefixed with the sending connection's ID: one length byte,
	// the ID, then the payload verbatim. The host binds control tabs to
	// it. connID holds each guest connection's random ID.
	tagged bool
	connID map[*websocket.Conn]string
}

// pendingGuest is a guest parked in the waiting room; admit carries the
// host's decision (true = let in, false = decline).
type pendingGuest struct {
	name  string
	admit chan bool
}

// Server is an http.Handler serving the relay protocol.
type Server struct {
	mu       sync.Mutex
	sessions map[string]*session
	// BaseURL is the externally visible URL used to build join links.
	BaseURL string
	// MaxSessions caps concurrent sessions (0 = unlimited).
	MaxSessions int
	limiter     *ipLimiter
	// Logf logs operational events; defaults to the stdlib logger.
	Logf func(format string, args ...any)
	// ICEServers is the WebRTC ICE server list (JSON array) that guest
	// pages use for voice, from TANDEM_ICE_SERVERS. Add a TURN server
	// here for strict NATs. Credentials in it are public to every guest.
	ICEServers json.RawMessage
}

// defaultICE is public STUN only: enough for most home and office NATs.
var defaultICE = json.RawMessage(`[{"urls":"stun:stun.l.google.com:19302"}]`)

// parseICE accepts a JSON array of objects; anything else falls back to
// the default so a typo can't break voice for every guest.
func parseICE(v string) json.RawMessage {
	var list []map[string]any
	if v == "" || json.Unmarshal([]byte(v), &list) != nil || len(list) == 0 {
		if v != "" {
			log.Printf("relay: TANDEM_ICE_SERVERS is not a JSON array of ICE servers; using public STUN")
		}
		return defaultICE
	}
	return json.RawMessage(v)
}

// NewServer builds a relay. Caps are read from the environment for a
// public deployment: TANDEM_MAX_SESSIONS, TANDEM_CONN_PER_MIN,
// TANDEM_CONN_BURST (all optional).
func NewServer(baseURL string) *Server {
	return &Server{
		sessions:    make(map[string]*session),
		BaseURL:     strings.TrimSuffix(baseURL, "/"),
		MaxSessions: envInt(os.Getenv, "TANDEM_MAX_SESSIONS", DefaultMaxSessions),
		limiter: newIPLimiter(
			envInt(os.Getenv, "TANDEM_CONN_PER_MIN", DefaultConnPerMinIP),
			envInt(os.Getenv, "TANDEM_CONN_BURST", DefaultConnBurstIP),
		),
		Logf:       log.Printf,
		ICEServers: parseICE(os.Getenv("TANDEM_ICE_SERVERS")),
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Per-IP connection rate limit on the WebSocket endpoints (a public
	// relay is an open endpoint). Static assets and /healthz are exempt.
	if strings.HasPrefix(r.URL.Path, "/ws/") {
		if ip := clientIP(r); !s.limiter.allow(ip) {
			s.logf("relay: rate-limited %s from %s", r.URL.Path, ip)
			http.Error(w, "too many connections, slow down", http.StatusTooManyRequests)
			return
		}
	}

	switch {
	case r.URL.Path == "/ws/host":
		s.serveHost(w, r)
	case strings.HasPrefix(r.URL.Path, "/ws/join/"):
		s.serveGuest(w, r, strings.TrimPrefix(r.URL.Path, "/ws/join/"))
	case strings.HasPrefix(r.URL.Path, "/s/"):
		// Guest client page. The session key rides the URL fragment,
		// which the browser never sends here.
		http.ServeFileFS(w, r, web.Assets, "index.html")
	case r.URL.Path == "/player":
		// Local replay tool: loads a .cast file the host opens; no
		// session state involved.
		http.ServeFileFS(w, r, web.Assets, "player.html")
	case strings.HasPrefix(r.URL.Path, "/static/"):
		http.StripPrefix("/static/", http.FileServerFS(web.Assets)).ServeHTTP(w, r)
	case strings.HasPrefix(r.URL.Path, "/live/"):
		// Room links can be opened before the host starts; the guest page
		// polls this instead of failing its socket. IDs are 128-bit
		// random (or hashed), so this reveals nothing guessable.
		s.mu.Lock()
		sess := s.sessions[strings.TrimPrefix(r.URL.Path, "/live/")]
		s.mu.Unlock()
		if sess == nil {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, "live")
	case r.URL.Path == "/ice":
		// Voice config for guest pages (TURN/STUN list).
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(s.ICEServers)
	case r.URL.Path == "/healthz":
		fmt.Fprintln(w, "ok")
	default:
		http.NotFound(w, r)
	}
}

func newSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) serveHost(w http.ResponseWriter, r *http.Request) {
	resumeID := r.URL.Query().Get("resume")
	resumeToken := r.URL.Query().Get("token")
	tagged := r.URL.Query().Get("tag") == "1"

	var (
		id   string
		sess *session
	)
	if resumeID != "" {
		// Reclaim an existing session within the grace period. Token
		// must match: the session ID alone is in every guest's URL and
		// must not grant host powers.
		s.mu.Lock()
		cand := s.sessions[resumeID]
		s.mu.Unlock()
		if cand == nil {
			http.Error(w, "no such session", http.StatusNotFound)
			return
		}
		cand.mu.Lock()
		ok := cand.host == nil && cand.resumeToken == resumeToken && resumeToken != ""
		cand.mu.Unlock()
		if !ok {
			http.Error(w, "resume rejected", http.StatusForbidden)
			return
		}
		id, sess = resumeID, cand
	} else if claim := r.URL.Query().Get("room"); claim != "" {
		// Stable room (internal/room): the ID is derived from the claim,
		// so only the claim's holder can host it. A live host keeps the
		// room; one in its grace period is replaced by the returning
		// owner (who proved ownership with the claim).
		if len(claim) < room.MinClaimLen || len(claim) > 256 {
			http.Error(w, "bad room claim", http.StatusBadRequest)
			return
		}
		id = room.ID(claim)
		s.mu.Lock()
		cand := s.sessions[id]
		s.mu.Unlock()
		if cand != nil {
			cand.mu.Lock()
			live := cand.host != nil
			cand.mu.Unlock()
			if live {
				http.Error(w, "room already has a live host", http.StatusConflict)
				return
			}
			sess = cand
		}
	}

	// Global session cap, checked before accepting a NEW session (resumes
	// reclaim an existing one and are exempt).
	if sess == nil && s.MaxSessions > 0 {
		s.mu.Lock()
		full := len(s.sessions) >= s.MaxSessions
		s.mu.Unlock()
		if full {
			s.logf("relay: session cap %d reached, rejecting host from %s", s.MaxSessions, clientIP(r))
			http.Error(w, "relay at capacity, try again later", http.StatusServiceUnavailable)
			return
		}
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	// Host frames include scrollback replays (up to ~2 MiB plaintext
	// plus seal overhead); the library default of 32 KiB would kill the
	// connection mid-replay. Guests keep the small default — they only
	// ever send composer ops.
	conn.SetReadLimit(4 << 20)
	// Keepalive: detect a dead host (network gone, no TCP FIN) so its
	// session doesn't linger. A live-but-quiet host (agent thinking)
	// answers pings and is not reaped.
	go keepalive(conn)

	if sess == nil {
		if id == "" {
			id = newSessionID()
		}
		sess = &session{host: conn, guests: make(map[*websocket.Conn]string), pending: make(map[string]*pendingGuest), connID: make(map[*websocket.Conn]string), resumeToken: newSessionID()}
		s.mu.Lock()
		s.sessions[id] = sess
		s.mu.Unlock()
		s.logf("relay: session %s created from %s", id, clientIP(r))
	} else {
		sess.mu.Lock()
		if sess.reapTimer != nil {
			sess.reapTimer.Stop()
			sess.reapTimer = nil
		}
		sess.host = conn
		sess.mu.Unlock()
	}

	// On disconnect, keep the session for the grace period instead of
	// tearing it down; only reap (and drop guests) if the host never
	// comes back.
	defer func() {
		sess.mu.Lock()
		sess.host = nil
		sess.reapTimer = time.AfterFunc(HostGracePeriod, func() {
			s.mu.Lock()
			delete(s.sessions, id)
			s.mu.Unlock()
			sess.mu.Lock()
			for g := range sess.guests {
				g.Close(websocket.StatusGoingAway, "host left")
			}
			sess.mu.Unlock()
			s.logf("relay: session %s reaped (host did not return)", id)
		})
		sess.mu.Unlock()
		conn.Close(websocket.StatusNormalClosure, "")
	}()

	// Tell the host its session ID, join link, and resume token.
	sess.mu.Lock()
	token := sess.resumeToken
	sess.tagged = tagged
	sess.mu.Unlock()
	hm := map[string]string{"type": "session", "id": id, "joinURL": s.BaseURL + "/s/" + id, "resumeToken": token}
	if tagged {
		hm["tagged"] = "1" // older hosts ignore it; older relays never send it
	}
	hello, _ := json.Marshal(hm)
	ctx := r.Context()
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		return
	}

	// Host -> all guests, verbatim. One exception: a text frame of type
	// "allowlist" is a host->relay instruction (FR22), consumed here.
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			var msg struct {
				Type   string   `json:"type"`
				Emails []string `json:"emails"`
				On     bool     `json:"on"`
				CID    string   `json:"cid"`
			}
			if json.Unmarshal(data, &msg) == nil {
				switch msg.Type {
				case "allowlist":
					allowed := make(map[string]bool, len(msg.Emails))
					for _, e := range msg.Emails {
						allowed[strings.ToLower(strings.TrimSpace(e))] = true
					}
					sess.mu.Lock()
					sess.allowedEmails = allowed
					sess.mu.Unlock()
					continue
				case "approval":
					sess.mu.Lock()
					sess.approval = msg.On
					sess.mu.Unlock()
					continue
				case "admit", "deny":
					sess.mu.Lock()
					pg := sess.pending[msg.CID]
					sess.mu.Unlock()
					if pg != nil {
						// Buffered channel; never blocks the host read loop.
						select {
						case pg.admit <- msg.Type == "admit":
						default:
						}
					}
					continue
				case "drop":
					sess.mu.Lock()
					for g, id := range sess.connID {
						if id == msg.CID {
							_ = g.Close(websocket.StatusPolicyViolation, "access revoked")
							break
						}
					}
					sess.mu.Unlock()
					continue
				}
			}
		}
		sess.mu.Lock()
		for g := range sess.guests {
			_ = writeTimeout(g, typ, data)
		}
		sess.mu.Unlock()
	}
}

func (s *Server) serveGuest(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		http.Error(w, "no such session", http.StatusNotFound)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "guest"
	}

	// Email allowlist (FR22): rejected before the WebSocket upgrade.
	sess.mu.Lock()
	allowed := sess.allowedEmails
	sess.mu.Unlock()
	if len(allowed) > 0 {
		email := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("email")))
		if !allowed[email] {
			http.Error(w, "not on this session's guest list", http.StatusForbidden)
			return
		}
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	go keepalive(conn) // reap a dead guest conn

	// Waiting room (FR): when the host has enabled approval, hold this
	// guest until the host admits it. Until then it is not in sess.guests,
	// so no host frame ever reaches it.
	sess.mu.Lock()
	approval := sess.approval
	host := sess.host
	sess.mu.Unlock()
	if approval {
		if !s.awaitAdmission(r.Context(), sess, conn, name, host) {
			return // declined, timed out, or disconnected while waiting
		}
	}

	sess.mu.Lock()
	if 1+len(sess.guests) >= MaxParticipants {
		sess.mu.Unlock()
		conn.Close(websocket.StatusPolicyViolation, "session full")
		return
	}
	sess.guests[conn] = name
	cid := newSessionID()
	sess.connID[conn] = cid
	// Presence events only flow forward, so tell the newcomer who is
	// already here (including itself) before announcing the join.
	names := make([]string, 0, len(sess.guests))
	for _, n := range sess.guests {
		names = append(names, n)
	}
	if rmsg, err := json.Marshal(map[string]any{"type": "roster", "names": names}); err == nil {
		_ = writeTimeout(conn, websocket.MessageText, rmsg)
	}
	s.broadcastPresenceLocked(sess, Presence{Type: "presence", Event: "join", Name: name, Conn: cid})
	sess.mu.Unlock()
	s.logf("relay: guest %q joined %s", name, id)

	defer func() {
		sess.mu.Lock()
		delete(sess.guests, conn)
		delete(sess.connID, conn)
		s.broadcastPresenceLocked(sess, Presence{Type: "presence", Event: "leave", Name: name, Conn: cid})
		sess.mu.Unlock()
		conn.Close(websocket.StatusNormalClosure, "")
		s.logf("relay: guest %q left %s", name, id)
	}()

	// Guest -> host only, verbatim. Guests never reach each other directly.
	ctx := r.Context()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		sess.mu.Lock()
		host, tag := sess.host, sess.tagged
		sess.mu.Unlock()
		if tag && typ == websocket.MessageBinary {
			data = append(append([]byte{byte(len(cid))}, cid...), data...)
		}
		if host != nil {
			_ = writeTimeout(host, typ, data)
		}
	}
}

// approvalTimeout bounds how long a guest waits in the waiting room
// before the relay gives up and closes the connection.
const approvalTimeout = 2 * time.Minute

// awaitAdmission parks the guest until the host admits it, declines it,
// the wait times out, or the guest disconnects. It returns true only when
// the host explicitly admitted the guest. The guest is never in
// sess.guests while pending, so it receives no host frames.
func (s *Server) awaitAdmission(ctx context.Context, sess *session, conn *websocket.Conn, name string, host *websocket.Conn) bool {
	cid := newSessionID()
	pg := &pendingGuest{name: name, admit: make(chan bool, 1)}
	sess.mu.Lock()
	sess.pending[cid] = pg
	sess.mu.Unlock()
	defer func() {
		sess.mu.Lock()
		delete(sess.pending, cid)
		sess.mu.Unlock()
	}()

	// Ask the host, and tell the guest it is waiting.
	if host != nil {
		if jr, err := json.Marshal(map[string]string{"type": "join-request", "name": name, "cid": cid}); err == nil {
			_ = writeTimeout(host, websocket.MessageText, jr)
		}
	}
	if wmsg, err := json.Marshal(map[string]string{"type": "waiting"}); err == nil {
		_ = writeTimeout(conn, websocket.MessageText, wmsg)
	}

	select {
	case ok := <-pg.admit:
		if !ok {
			conn.Close(websocket.StatusPolicyViolation, "the host declined the request")
		}
		return ok
	case <-time.After(approvalTimeout):
		conn.Close(websocket.StatusPolicyViolation, "approval timed out")
		return false
	case <-ctx.Done():
		return false
	}
}

// broadcastPresenceLocked sends a presence event to the host and every
// guest. Only the host sees the connection ID, and only in tagged mode.
// Caller holds sess.mu.
func (s *Server) broadcastPresenceLocked(sess *session, p Presence) {
	if sess.host != nil {
		hp := p
		if !sess.tagged {
			hp.Conn = ""
		}
		hmsg, _ := json.Marshal(hp)
		_ = writeTimeout(sess.host, websocket.MessageText, hmsg)
	}
	p.Conn = ""
	msg, _ := json.Marshal(p)
	for g := range sess.guests {
		_ = writeTimeout(g, websocket.MessageText, msg)
	}
}

func writeTimeout(c *websocket.Conn, typ websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Write(ctx, typ, data)
}
