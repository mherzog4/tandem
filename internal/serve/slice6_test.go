package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/chat"
	"github.com/mherzog4/tandem/internal/e2e"
	"github.com/mherzog4/tandem/internal/hostlink"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/relay"
)

func startChatSession(t *testing.T, hs *httptest.Server, tok string) model.Session {
	t.Helper()
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "chat", "command": []string{"sh", "-c", "stty -echo 2>/dev/null; cat"},
	}), &sess)
	if sess.ID == "" {
		t.Fatal("no session")
	}
	return sess
}

func TestChatPostPersistAndCatchUp(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startChatSession(t, hs, tok)

	var posted model.ChatMessage
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", part, map[string]any{
		"text": "  hello room  ",
	}), &posted)
	if posted.Body != "hello room" || posted.Author != "Pat" || posted.Role != "participant" || posted.Seq != 1 {
		t.Fatalf("posted %+v", posted)
	}

	conn := dialSession(t, hs.URL, sess.ID, tok)
	hello := wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })
	if hello["mode"] != "agent" {
		t.Fatalf("hello mode %v", hello["mode"])
	}
	snap := wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "chat-snapshot" })
	raw, _ := json.Marshal(snap["messages"])
	if !strings.Contains(string(raw), "hello room") {
		t.Fatalf("snapshot missed chat: %s", raw)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	re := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "hello" })
	snap = wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "chat-snapshot" })
	raw, _ = json.Marshal(snap["messages"])
	if !strings.Contains(string(raw), "hello room") {
		t.Fatalf("reconnect missed chat: %s", raw)
	}

	dir := s.DataDir()
	s.Close()
	s2, err := New(Options{DataDir: dir, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	found := false
	for _, m := range s2.store.Snapshot().Chat {
		if m.SessionID == sess.ID && m.Body == "hello room" {
			found = true
		}
	}
	if !found {
		t.Fatal("chat did not persist across reopen")
	}
}

func TestChatRejectsEmptyAndOversized(t *testing.T) {
	_, hs, tok := startTest(t, "")
	sess := startChatSession(t, hs, tok)
	resp := api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", tok, map[string]any{"text": "   "})
	if resp.StatusCode != 400 {
		t.Fatalf("empty status %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", tok, map[string]any{
		"text": strings.Repeat("a", chat.MaxBody+1),
	})
	if resp.StatusCode != 400 {
		t.Fatalf("oversize status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestChatModeAdminOnlyAndRBAC(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	none := redeem(t, hs, tok, gid, "viewer", "Nia")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "subject": userSubject(t, hs, tok, "Nia"), "role": "none",
	}), &map[string]any{})
	sess := startChatSession(t, hs, tok)

	for _, roleTok := range []string{viewer, part, editor, none} {
		resp := api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/mode", roleTok, map[string]any{"mode": "chat"})
		if roleTok == none {
			if resp.StatusCode != 403 {
				t.Fatalf("none mode status %d", resp.StatusCode)
			}
		} else if resp.StatusCode != 403 {
			t.Fatalf("non-admin mode status %d", resp.StatusCode)
		}
		resp.Body.Close()
	}

	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/mode", tok, map[string]any{"mode": "chat"}), &map[string]any{})
	var got map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/chat", viewer, nil), &got)
	if got["mode"] != "chat" {
		t.Fatalf("viewer chat read %+v", got)
	}

	resp := api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", viewer, map[string]any{"text": "nope"})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer post %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/chat", none, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none read %d", resp.StatusCode)
	}
	resp.Body.Close()

	var msg model.ChatMessage
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", editor, map[string]any{"text": "from editor"}), &msg)
	resp = api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat/"+msg.ID+"/send", editor, map[string]any{})
	if resp.StatusCode != 403 {
		t.Fatalf("editor send %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat/"+msg.ID+"/send", part, map[string]any{})
	if resp.StatusCode != 403 {
		t.Fatalf("participant send %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestChatNeverWritesPTYUntilAdminSubmit(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	sess := startChatSession(t, hs, tok)
	live := s.workers.Get(sess.ID)
	if live == nil {
		t.Fatal("missing live session")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/mode", tok, map[string]any{"mode": "chat"}), &map[string]any{})

	marker := "CHAT-LEAK-9f3a"
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", part, map[string]any{"text": marker + "-part"}), &model.ChatMessage{})
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", editor, map[string]any{"text": marker + "-ed"}), &model.ChatMessage{})

	partWS := dialSession(t, hs.URL, sess.ID, part)
	edWS := dialSession(t, hs.URL, sess.ID, editor)
	viewWS := dialSession(t, hs.URL, sess.ID, viewer)
	adminWS := dialSession(t, hs.URL, sess.ID, tok)
	_ = wsReadUntil(t, partWS, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, edWS, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, viewWS, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, adminWS, func(m map[string]any) bool { return m["type"] == "hello" })

	wsSend(t, partWS, map[string]any{"type": "chat", "text": marker + "-ws"})
	wsSend(t, edWS, map[string]any{"type": "chat", "text": marker + "-edws"})
	wsSend(t, viewWS, map[string]any{"type": "chat", "text": marker + "-view"})
	wsSend(t, partWS, map[string]any{"type": "submit"})
	wsSend(t, edWS, map[string]any{"type": "submit"})
	wsSend(t, partWS, map[string]any{"type": "keys", "keys": marker + "-keys\n"})
	wsSend(t, edWS, map[string]any{"type": "keys", "keys": marker + "-edkeys\n"})
	wsSend(t, viewWS, map[string]any{"type": "chat-mode", "mode": "agent"})
	wsSend(t, partWS, map[string]any{"type": "chat-send", "id": "nope"})

	time.Sleep(400 * time.Millisecond)
	scroll := string(live.Scrollback())
	if strings.Contains(scroll, marker) {
		t.Fatalf("chat or non-admin action reached the PTY: %q", scroll)
	}

	var hist map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/chat", tok, nil), &hist)
	raw, _ := json.Marshal(hist["messages"])
	if strings.Contains(string(raw), marker+"-view") {
		t.Fatal("viewer chat was stored")
	}
	if !strings.Contains(string(raw), marker+"-ws") {
		t.Fatalf("participant ws chat missing: %s", raw)
	}

	var posted model.ChatMessage
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", tok, map[string]any{"text": marker + "-admin"}), &posted)
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat/"+posted.ID+"/send", tok, map[string]any{}), &map[string]any{})
	waitScroll(t, live.Scrollback, marker+"-admin")
}

func TestChatWSModeBroadcastAndAdminToggle(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startChatSession(t, hs, tok)
	admin := dialSession(t, hs.URL, sess.ID, tok)
	guest := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })

	wsSend(t, guest, map[string]any{"type": "chat-mode", "mode": "chat"})
	time.Sleep(150 * time.Millisecond)
	var sessGot model.Session
	decode(t, api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID, tok, nil), &sessGot)
	if sessGot.Mode != "agent" {
		t.Fatalf("participant toggled mode: %+v", sessGot)
	}

	wsSend(t, admin, map[string]any{"type": "chat-mode", "mode": "chat"})
	modeMsg := wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "chat-mode" && m["mode"] == "chat" })
	if modeMsg["mode"] != "chat" {
		t.Fatalf("mode broadcast %+v", modeMsg)
	}
}

func TestSessionWSRejectsCrossOrigin(t *testing.T) {
	_, hs, tok := startTest(t, "")
	sess := startChatSession(t, hs, tok)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + tok
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://evil.example"}},
	})
	if err == nil {
		t.Fatal("cross-origin session socket accepted")
	}
	if resp != nil && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status %d", resp.StatusCode)
	}
}

func TestChatDeletedWithSessionPlace(t *testing.T) {
	s, hs, tok := startTest(t, "")
	sess := startChatSession(t, hs, tok)
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", tok, map[string]any{"text": "keep until delete"}), &model.ChatMessage{})
	resp := api(t, hs, http.MethodDelete, "/api/places/"+sess.PlaceID, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("delete place %d", resp.StatusCode)
	}
	resp.Body.Close()
	for _, m := range s.store.Snapshot().Chat {
		if m.SessionID == sess.ID {
			t.Fatalf("chat survived session delete: %+v", m)
		}
	}
}

func TestRelayGuestChatCannotExecute(t *testing.T) {
	rs := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(rs.Close)
	wsBase := "ws" + strings.TrimPrefix(rs.URL, "http")
	s, hs, tok := startTest(t, wsBase)

	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "pair", "command": []string{"sh", "-c", "stty -echo 2>/dev/null; cat"},
	}), &sess)
	if sess.JoinURL == "" {
		t.Fatal("expected relay join URL")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/mode", tok, map[string]any{"mode": "chat"}), &map[string]any{})

	frag := sess.JoinURL[strings.Index(sess.JoinURL, "#")+1:]
	key, err := e2e.DecodeKey(strings.TrimPrefix(frag, e2e.FragmentParam+"="))
	if err != nil {
		t.Fatal(err)
	}
	cipher, _ := e2e.NewCipher(key)
	id := sess.JoinURL[strings.LastIndex(sess.JoinURL, "/s/")+3 : strings.Index(sess.JoinURL, "#")]

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	guest, _, err := websocket.Dial(ctx, wsBase+"/ws/join/"+id+"?name=marcus", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close(websocket.StatusNormalClosure, "")

	deadline := time.Now().Add(4 * time.Second)
	sawSnap := false
	for time.Now().Before(deadline) && !sawSnap {
		_, data, err := guest.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := cipher.Open(data)
		if err != nil || len(plain) < 2 || plain[0] != hostlink.FrameCtrl {
			continue
		}
		var m map[string]any
		if json.Unmarshal(plain[1:], &m) == nil && m["type"] == "chat-snapshot" {
			sawSnap = true
		}
	}
	if !sawSnap {
		t.Fatal("guest never got chat snapshot")
	}

	marker := "GUEST-CHAT-77"
	frame := append([]byte{hostlink.FrameCtrl}, []byte(`{"type":"chat","author":"marcus","text":"`+marker+`"}`)...)
	if err := guest.Write(ctx, websocket.MessageBinary, cipher.Seal(frame)); err != nil {
		t.Fatal(err)
	}
	submit := append([]byte{hostlink.FrameCtrl}, []byte(`{"type":"submit","author":"marcus","token":"00"}`)...)
	_ = guest.Write(ctx, websocket.MessageBinary, cipher.Seal(submit))
	mode := append([]byte{hostlink.FrameCtrl}, []byte(`{"type":"chat-mode","mode":"agent"}`)...)
	_ = guest.Write(ctx, websocket.MessageBinary, cipher.Seal(mode))

	deadline = time.Now().Add(3 * time.Second)
	sawChat := false
	for time.Now().Before(deadline) && !sawChat {
		_, data, err := guest.Read(ctx)
		if err != nil {
			break
		}
		plain, err := cipher.Open(data)
		if err != nil || len(plain) < 2 || plain[0] != hostlink.FrameCtrl {
			continue
		}
		var m map[string]any
		if json.Unmarshal(plain[1:], &m) == nil && m["type"] == "chat" {
			raw, _ := json.Marshal(m)
			if strings.Contains(string(raw), marker) {
				sawChat = true
			}
		}
	}
	if !sawChat {
		t.Fatal("guest chat was not broadcast")
	}
	time.Sleep(300 * time.Millisecond)
	live := s.workers.Get(sess.ID)
	if live == nil {
		t.Fatal("session gone")
	}
	if strings.Contains(string(live.Scrollback()), marker) {
		t.Fatalf("guest chat reached the PTY: %q", live.Scrollback())
	}
	var got model.Session
	decode(t, api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID, tok, nil), &got)
	if got.Mode != "chat" {
		t.Fatalf("guest toggled mode: %+v", got)
	}
}

func TestChatModeBlocksGuardedGuestKeys(t *testing.T) {
	s, hs, tok := startTest(t, "")
	sess := startChatSession(t, hs, tok)
	live := s.workers.Get(sess.ID)
	if live == nil {
		t.Fatal("missing live session")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/mode", tok, map[string]any{"mode": "chat"}), &map[string]any{})
	s.mu.Lock()
	h := s.hubs[sess.ID]
	s.mu.Unlock()
	if h == nil {
		t.Fatal("missing hub")
	}
	marker := "CHAT-GUARD-KEYS-LEAK"
	s.guardedKeys(h, "marcus", marker+"\n")
	s.guardedSubmit(h, "marcus", marker)
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(string(live.Scrollback()), marker) {
		t.Fatalf("chat mode still accepted guarded guest input: %q", live.Scrollback())
	}
}

func TestSavedChatReadableAfterSessionStops(t *testing.T) {
	_, hs, tok := startTest(t, "")
	sess := startChatSession(t, hs, tok)
	decode(t, api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/chat", tok, map[string]any{"text": "saved after stop"}), &model.ChatMessage{})
	resp := api(t, hs, http.MethodPost, "/api/sessions/"+sess.ID+"/stop", tok, map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("stop %d", resp.StatusCode)
	}
	resp.Body.Close()
	var hist map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/chat", tok, nil), &hist)
	raw, _ := json.Marshal(hist["messages"])
	if !strings.Contains(string(raw), "saved after stop") {
		t.Fatalf("stopped session lost chat: %s", raw)
	}
}

func TestChatCapsOnHello(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	sess := startChatSession(t, hs, tok)
	conn := dialSession(t, hs.URL, sess.ID, viewer)
	hello := wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })
	caps, _ := hello["caps"].(map[string]any)
	if caps["chatRead"] != true || caps["chatPost"] != false || caps["chatMode"] != false || caps["chatSend"] != false {
		t.Fatalf("viewer chat caps %+v", caps)
	}
}
