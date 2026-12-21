package serve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf8"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/desktop"
	"github.com/mherzog4/tandem/internal/guard"
	"github.com/mherzog4/tandem/internal/store"
)

const (
	maxChromeTabs     = 32
	maxChromeRequests = 16
	maxRTCSignal      = 16 << 10
	maxDeskEvent      = 512
	maxKeyBurst       = 4 << 10
)

// chromeTab is one announced browser tab. Control and calls bind to the
// tab commitment (SHA-256 of a secret the tab never shows), not a name.
type chromeTab struct {
	id     string
	author string
	role   string
	conn   string
	local  bool
	host   bool
}

type chromeRequest struct {
	ID     string `json:"id"`
	Tab    string `json:"tab"`
	Author string `json:"author"`
	Role   string `json:"role"`
}

type chromeHalt struct {
	ID     string `json:"id"`
	Author string `json:"author"`
	Reason string `json:"reason"`
	Kind   string `json:"kind"` // submit | keys | desk
	Text   string `json:"text,omitempty"`
	Keys   string `json:"-"`
	Desk   string `json:"-"`
}

func validTabID(id string) bool {
	if len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (h *hub) chromeHello(tabID, author, role, conn string, local, host bool) bool {
	if author == "" || utf8.RuneCountInString(author) > 64 || !validTabID(tabID) || conn == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tabs == nil {
		h.tabs = map[string]chromeTab{}
	}
	if existing, ok := h.tabs[tabID]; ok {
		return existing.author == author && existing.conn == conn
	}
	for _, t := range h.tabs {
		if t.conn == conn {
			return false
		}
	}
	if len(h.tabs) >= maxChromeTabs {
		return false
	}
	h.tabs[tabID] = chromeTab{id: tabID, author: author, role: role, conn: conn, local: local, host: host}
	if host {
		h.hostTab = tabID
	}
	return true
}

func (h *hub) chromeLeave(conn string) {
	h.mu.Lock()
	var gone chromeTab
	found := false
	for id, t := range h.tabs {
		if t.conn == conn {
			gone = t
			found = true
			delete(h.tabs, id)
			break
		}
	}
	revoked := found && h.holder == gone.id
	if revoked {
		h.holder = ""
		h.holderName = ""
	}
	if found && h.hostTab == gone.id {
		h.hostTab = ""
	}
	if found {
		kept := h.requests[:0]
		for _, r := range h.requests {
			if r.Tab != gone.id {
				kept = append(kept, r)
			}
		}
		h.requests = kept
	}
	h.mu.Unlock()
	if found {
		h.publishChrome()
		if revoked && h.desk != nil {
			h.desk.ReleaseAll()
		}
	}
}

func (h *hub) tabBySecret(secret, conn string) (chromeTab, bool) {
	if secret == "" || len(secret) > 128 {
		return chromeTab{}, false
	}
	id := hashSecret(secret)
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tabs[id]
	if !ok || t.conn != conn {
		return chromeTab{}, false
	}
	return t, true
}

func (h *hub) holdsControl(secret, conn string) (chromeTab, bool) {
	t, ok := h.tabBySecret(secret, conn)
	if !ok {
		return chromeTab{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holder == "" || h.holder != t.id {
		return chromeTab{}, false
	}
	return t, true
}

func (h *hub) requestControl(tab chromeTab) bool {
	if !CapsFor(tab.role, "").HoldControl {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holder == tab.id {
		return true
	}
	for _, r := range h.requests {
		if r.Tab == tab.id {
			return true
		}
	}
	if len(h.requests) >= maxChromeRequests {
		return false
	}
	h.requests = append(h.requests, chromeRequest{
		ID: store.NewID(), Tab: tab.id, Author: tab.author, Role: tab.role,
	})
	return true
}

func (h *hub) denyRequest(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.requests[:0]
	found := false
	for _, r := range h.requests {
		if r.ID == id || r.Tab == id {
			found = true
			continue
		}
		kept = append(kept, r)
	}
	h.requests = kept
	return found
}

func (h *hub) grantControl(tabID string) (string, bool) {
	h.mu.Lock()
	t, ok := h.tabs[tabID]
	if !ok || !CapsFor(t.role, "").HoldControl {
		h.mu.Unlock()
		return "", false
	}
	h.holder = t.id
	h.holderName = t.author
	kept := h.requests[:0]
	for _, r := range h.requests {
		if r.Tab != tabID {
			kept = append(kept, r)
		}
	}
	h.requests = kept
	h.mu.Unlock()
	if h.desk != nil {
		h.desk.ReleaseAll()
	}
	return t.author, true
}

func (h *hub) cycleControl() string {
	h.mu.Lock()
	var eligible []chromeTab
	for _, t := range h.tabs {
		if CapsFor(t.role, "").HoldControl && !t.host {
			eligible = append(eligible, t)
		}
	}
	next := ""
	name := ""
	if len(eligible) > 0 {
		i := -1
		for j, t := range eligible {
			if t.id == h.holder {
				i = j
			}
		}
		if i+1 < len(eligible) {
			next = eligible[i+1].id
			name = eligible[i+1].author
		}
	}
	h.holder = next
	h.holderName = name
	h.mu.Unlock()
	if h.desk != nil {
		h.desk.ReleaseAll()
	}
	return name
}

func (h *hub) revokeControl() {
	h.mu.Lock()
	h.holder = ""
	h.holderName = ""
	h.mu.Unlock()
	if h.desk != nil {
		h.desk.ReleaseAll()
	}
}

func (h *hub) chromeSnapshot() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	tabs := make([]map[string]any, 0, len(h.tabs))
	for _, t := range h.tabs {
		tabs = append(tabs, map[string]any{
			"id": t.id, "author": t.author, "role": t.role,
			"host": t.host, "eligible": CapsFor(t.role, "").HoldControl,
		})
	}
	reqs := append([]chromeRequest(nil), h.requests...)
	out := map[string]any{
		"type": "chrome", "holder": h.holder, "author": h.holderName,
		"tabs": tabs, "requests": reqs, "desktop": h.desktopOn,
	}
	if h.hostTab != "" && h.desktopOn {
		out["desktopTab"] = h.hostTab
	}
	if h.halt != nil {
		out["halt"] = map[string]any{
			"id": h.halt.ID, "author": h.halt.Author, "reason": h.halt.Reason, "kind": h.halt.Kind,
		}
	}
	return out
}

func (h *hub) publishChrome() {
	snap := h.chromeSnapshot()
	h.live.BroadcastJSON(snap)
	h.mu.Lock()
	id, name, deskTab, deskOn := h.holder, h.holderName, h.hostTab, h.desktopOn
	b := h.broker
	h.mu.Unlock()
	msg := map[string]any{"type": "control", "id": id, "author": name}
	if deskOn && deskTab != "" {
		msg["desktop"] = deskTab
	}
	if b != nil {
		b.SyncControl(id, name)
		h.live.BroadcastLocal(msg)
		return
	}
	h.live.BroadcastJSON(msg)
}

func (h *hub) publishHalt(halt chromeHalt) {
	h.mu.Lock()
	cp := halt
	h.halt = &cp
	h.mu.Unlock()
	h.live.BroadcastJSON(map[string]any{
		"type": "halted", "id": halt.ID, "author": halt.Author,
		"reason": halt.Reason, "kind": halt.Kind,
	})
	h.live.BroadcastJSON(h.chromeSnapshot())
}

func (h *hub) clearHalt() *chromeHalt {
	h.mu.Lock()
	halt := h.halt
	h.halt = nil
	h.mu.Unlock()
	if halt != nil {
		h.live.BroadcastJSON(map[string]any{"type": "guard-cleared", "id": halt.ID})
		h.live.BroadcastJSON(h.chromeSnapshot())
	}
	return halt
}

func (s *Server) checkGuard(text string) guard.Verdict {
	if s.opt.StrictControl {
		return guard.Verdict{Danger: true, Reason: "strict control: confirm it yourself"}
	}
	return s.guard.Check(context.Background(), text)
}

func submitClassKeys(data string) bool {
	if strings.ContainsAny(data, "\r\n\x0f\x18\x1a") {
		return true
	}
	// Shift-Tab switches Claude Code's permission mode.
	return strings.Contains(data, "\x1b[Z")
}

func (s *Server) guardedSubmit(h *hub, author, text string) {
	if text == "" {
		return
	}
	if v := s.checkGuard(text); v.Danger {
		h.publishHalt(chromeHalt{
			ID: store.NewID(), Author: author, Reason: v.Reason, Kind: "submit", Text: text,
		})
		return
	}
	h.clearHalt()
	h.live.Injector.Submit(h.live.Sign.SignRaw("\r"))
	flushed, stats := flushDoc(h.live)
	h.live.BroadcastJSON(map[string]any{"type": "submitted", "stats": stats, "text": flushed})
}

func (s *Server) guardedKeys(h *hub, author, data string) {
	if data == "" {
		return
	}
	if submitClassKeys(data) {
		gate := h.live.Doc.Text() + "\n" + data
		if v := s.checkGuard(gate); v.Danger {
			h.publishHalt(chromeHalt{
				ID: store.NewID(), Author: author, Reason: v.Reason, Kind: "keys", Text: gate, Keys: data,
			})
			return
		}
	}
	h.live.WriteSigned([]byte(data))
}

func (s *Server) guardedDesk(h *hub, author, raw string) {
	if h.desk == nil {
		return
	}
	e, err := desktop.Parse(raw)
	if err != nil {
		return
	}
	switch {
	case e.IsPaste():
		h.publishHalt(chromeHalt{
			ID: store.NewID(), Author: author, Reason: "paste stays with you", Kind: "desk", Desk: raw,
		})
		return
	case s.opt.StrictControl && e.Unguardable():
		h.publishHalt(chromeHalt{
			ID: store.NewID(), Author: author, Reason: "strict control: clicks and shortcuts stay with you", Kind: "desk", Desk: raw,
		})
		return
	case e.IsSubmit():
		h.mu.Lock()
		line := h.deskLine.String()
		h.mu.Unlock()
		if v := s.checkGuard(line); v.Danger {
			h.publishHalt(chromeHalt{
				ID: store.NewID(), Author: author, Reason: v.Reason, Kind: "desk", Text: line, Desk: raw,
			})
			return
		}
		if e.RunsLine() {
			h.mu.Lock()
			h.deskLine.Reset()
			h.mu.Unlock()
		}
	case e.Text() != "":
		h.mu.Lock()
		h.deskLine.Feed(e.Text())
		h.mu.Unlock()
	}
	_ = h.desk.Send(e)
}

func (s *Server) approveHalt(h *hub) bool {
	halt := h.clearHalt()
	if halt == nil {
		return false
	}
	switch halt.Kind {
	case "submit":
		text := h.live.Doc.Text()
		if text == "" {
			text = halt.Text
		}
		if text == "" {
			return true
		}
		h.live.SubmitSigned(text)
		_, stats := flushDoc(h.live)
		h.live.BroadcastJSON(map[string]any{"type": "submitted", "stats": stats, "text": text})
	case "keys":
		if halt.Keys != "" {
			h.live.WriteSigned([]byte(halt.Keys))
		}
	case "desk":
		if halt.Desk != "" && h.desk != nil {
			if e, err := desktop.Parse(halt.Desk); err == nil {
				_ = h.desk.Send(e)
			}
		}
	}
	return true
}

func (h *hub) fanRTC(from, author, to, signal string) {
	if len(signal) > maxRTCSignal || (to != "*" && !validTabID(to)) {
		return
	}
	msg := map[string]any{"type": "rtc", "from": from, "author": author, "to": to, "signal": signal}
	h.live.BroadcastJSON(msg)
}

func roleOf(s *Server, h *hub, p access.Principal) string {
	return access.EffectiveRole(s.store.Snapshot(), p, h.placeID, "")
}
