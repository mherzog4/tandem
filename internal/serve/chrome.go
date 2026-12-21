package serve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/desktop"
	"github.com/mherzog4/tandem/internal/guard"
	"github.com/mherzog4/tandem/internal/model"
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
	h.tabOrder = append(h.tabOrder, tabID)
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
			keptOrder := h.tabOrder[:0]
			for _, tid := range h.tabOrder {
				if tid != id {
					keptOrder = append(keptOrder, tid)
				}
			}
			h.tabOrder = keptOrder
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
		h.hostSharing = false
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
	for _, id := range h.tabOrder {
		t, ok := h.tabs[id]
		if ok && CapsFor(t.role, "").HoldControl && !t.host {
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
		desk := ""
		if deskOn {
			desk = deskTab
		}
		b.SyncControl(id, name, desk)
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
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == 0x1b {
			n := guard.EscLen(data[i:])
			if n < 1 {
				n = 1
			}
			if !harmlessSeq(data[i : i+n]) {
				return true
			}
			i += n - 1
			continue
		}
		if strings.IndexByte("\r\n\x0f\x18\x1a", c) >= 0 {
			return true
		}
	}
	return false
}

// harmlessSeq is deny-by-default: only sequences that cannot submit or
// switch an agent mode skip the guard. Everything else is submit-class.
func harmlessSeq(seq string) bool {
	switch {
	case len(seq) <= 1:
		return true
	case len(seq) == 2:
		return strings.IndexByte("bfdBFD\x7f", seq[1]) >= 0
	case seq[1] == 'O':
		return len(seq) == 3 && strings.IndexByte("ABCDHFPQRS", seq[2]) >= 0
	case seq[1] != '[':
		return false
	case len(seq) == 6 && seq[2] == 'M':
		return true
	}
	final := seq[len(seq)-1]
	params := seq[2 : len(seq)-1]
	if strings.HasPrefix(params, "<") {
		return (final == 'M' || final == 'm') && strings.Trim(params[1:], "0123456789;") == ""
	}
	switch final {
	case 'A', 'B', 'C', 'D', 'H', 'F':
		return strings.Trim(params, "0123456789;") == ""
	case '~':
		return strings.Trim(params, "0123456789;") == ""
	}
	return false
}

func (s *Server) guardedSubmit(h *hub, author, text string) {
	if text == "" {
		return
	}
	if h != nil && h.live != nil && s.modeOf(h.live.Meta.ID) == model.ModeChat {
		return
	}
	if v := s.checkGuard(text); v.Danger {
		h.publishHalt(chromeHalt{
			ID: store.NewID(), Author: author, Reason: v.Reason, Kind: "submit", Text: text,
		})
		return
	}
	h.clearHalt()
	h.live.SubmitSigned(text)
	flushed, stats := flushDoc(h.live)
	h.live.BroadcastJSON(map[string]any{"type": "submitted", "stats": stats, "text": flushed})
}

func (s *Server) guardedKeys(h *hub, author, data string) {
	if data == "" {
		return
	}
	if h != nil && h.live != nil && s.modeOf(h.live.Meta.ID) == model.ModeChat {
		return
	}
	if submitClassKeys(data) {
		h.mu.Lock()
		line := h.keyLine.String()
		h.mu.Unlock()
		gate := h.live.Doc.Text() + "\n" + line + "\n" + data
		if v := s.checkGuard(gate); v.Danger {
			h.publishHalt(chromeHalt{
				ID: store.NewID(), Author: author, Reason: v.Reason, Kind: "keys", Text: gate, Keys: data,
			})
			return
		}
		h.mu.Lock()
		h.keyLine.Reset()
		h.mu.Unlock()
	} else {
		h.mu.Lock()
		h.keyLine.Feed(data)
		h.mu.Unlock()
	}
	h.live.WriteSigned([]byte(data))
}

func (s *Server) guardedDesk(h *hub, author, raw string) {
	if h.desk == nil {
		return
	}
	if h.live != nil && s.modeOf(h.live.Meta.ID) == model.ModeChat {
		return
	}
	h.mu.Lock()
	sharing := h.hostSharing
	h.mu.Unlock()
	if !sharing {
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

func (s *Server) approveHalt(h *hub, id string) bool {
	h.mu.Lock()
	halt := h.halt
	h.mu.Unlock()
	if halt == nil {
		return false
	}
	if id != "" && halt.ID != id {
		return false
	}
	if halt.Kind == "submit" && halt.Text != "" && h.live.Doc.Text() != halt.Text {
		return false
	}
	halt = h.clearHalt()
	if halt == nil {
		return false
	}
	switch halt.Kind {
	case "submit":
		text := halt.Text
		if text == "" {
			text = h.live.Doc.Text()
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
	h.noteShare(from, signal)
	msg := map[string]any{"type": "rtc", "from": from, "author": author, "to": to, "signal": signal}
	h.live.BroadcastJSON(msg)
}

func (h *hub) noteShare(from, signal string) {
	var s struct {
		Kind   string `json:"kind"`
		Stream string `json:"stream"`
		Gone   string `json:"gone"`
		Leave  bool   `json:"leave"`
	}
	if json.Unmarshal([]byte(signal), &s) != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if from != h.hostTab {
		return
	}
	if s.Kind == "screen" && s.Stream != "" {
		h.hostSharing = true
	}
	if s.Gone != "" || s.Leave {
		h.hostSharing = false
	}
}

func roleOf(s *Server, h *hub, p access.Principal) string {
	return access.EffectiveRole(s.store.Snapshot(), p, h.placeID, "")
}
