package serve

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/model"
)

func tabSecret(s string) (secret, id string) {
	sum := sha256.Sum256([]byte(s))
	return s, hex.EncodeToString(sum[:])
}

func dialSession(t *testing.T, hsURL, sessID, tok string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	url := "ws" + strings.TrimPrefix(hsURL, "http") + "/ws/session/" + sessID + "?token=" + tok
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func wsSend(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func wsReadUntil(t *testing.T, conn *websocket.Conn, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if match(msg) {
			return msg
		}
		if msg["type"] == "ctrl" {
			if js, ok := msg["json"].(map[string]any); ok && match(js) {
				return js
			}
		}
	}
	t.Fatal("timed out waiting for session message")
	return nil
}

func startSession(t *testing.T, hsURL, tok string) model.Session {
	t.Helper()
	req, _ := json.Marshal(map[string]any{"name": "chrome", "command": []string{"sh", "-c", "sleep 8"}})
	httpReq, err := http.NewRequest(http.MethodPost, hsURL+"/api/sessions", strings.NewReader(string(req)))
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sess model.Session
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		t.Fatal(err)
	}
	if sess.ID == "" {
		t.Fatal("no session")
	}
	return sess
}

func TestICEEndpoint(t *testing.T) {
	_, hs, tok := startTest(t, "")
	resp, err := http.Get(hs.URL + "/ice")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated ice status %d", resp.StatusCode)
	}
	resp = api(t, hs, http.MethodGet, "/ice", tok, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var ice []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&ice); err != nil || len(ice) == 0 {
		t.Fatalf("ice = %v err %v", ice, err)
	}
}

func TestViewerChromeRBAC(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	sess := startSession(t, hs.URL, tok)

	conn := dialSession(t, hs.URL, sess.ID, viewer)
	hello := wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })
	if hello["role"] != "viewer" {
		t.Fatalf("role %v", hello["role"])
	}
	caps, _ := hello["caps"].(map[string]any)
	if caps["reader"] != true || caps["call"] != true || caps["passControl"] != false || caps["guardOverride"] != false || caps["requestControl"] != false {
		t.Fatalf("viewer caps %+v", caps)
	}

	secret, id := tabSecret("viewer-tab-secret-0001")
	wsSend(t, conn, map[string]any{"type": "hello", "author": "Vic", "token": id})
	wsSend(t, conn, map[string]any{"type": "control-request", "token": secret})
	wsSend(t, conn, map[string]any{"type": "control-pass", "id": id})
	wsSend(t, conn, map[string]any{"type": "guard-approve"})
	wsSend(t, conn, map[string]any{"type": "rtc", "token": secret, "to": "*", "text": `{"join":true}`})

	// Viewer may signal a call; control and guard stay with Admin.
	sawRTC := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			break
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		payload := msg
		if msg["type"] == "ctrl" {
			if js, ok := msg["json"].(map[string]any); ok {
				payload = js
			}
		}
		if payload["type"] == "rtc" {
			sawRTC = true
		}
		if payload["type"] == "control" && payload["id"] == id {
			t.Fatal("viewer took control")
		}
	}
	if !sawRTC {
		t.Fatal("viewer rtc was not forwarded")
	}
}

func TestPassControlAndGuardHalt(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startSession(t, hs.URL, tok)

	admin := dialSession(t, hs.URL, sess.ID, tok)
	guest := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })

	adminSecret, adminID := tabSecret("admin-tab-secret-0001")
	guestSecret, guestID := tabSecret("guest-tab-secret-0001")
	wsSend(t, admin, map[string]any{"type": "hello", "author": "owner", "token": adminID})
	wsSend(t, guest, map[string]any{"type": "hello", "author": "Pat", "token": guestID})
	_ = adminSecret

	wsSend(t, guest, map[string]any{"type": "control-request", "token": guestSecret, "author": "Pat"})
	reqMsg := wsReadUntil(t, admin, func(m map[string]any) bool {
		if m["type"] != "chrome" {
			return false
		}
		reqs, _ := m["requests"].([]any)
		return len(reqs) > 0
	})
	if reqMsg["type"] != "chrome" {
		t.Fatalf("expected chrome roster, got %v", reqMsg)
	}

	wsSend(t, admin, map[string]any{"type": "control-pass", "id": guestID})
	ctrl := wsReadUntil(t, guest, func(m map[string]any) bool {
		return m["type"] == "control" && m["id"] == guestID
	})
	if ctrl["author"] != "Pat" {
		t.Fatalf("control = %v", ctrl)
	}

	wsSend(t, guest, map[string]any{
		"type": "op",
		"op":   map[string]any{"author": "Pat", "baseRev": 0, "pos": 0, "ins": "please rm -rf /"},
	})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, guest, map[string]any{"type": "submit", "token": guestSecret, "author": "Pat"})
	halt := wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "halted" })
	if halt["reason"] == "" {
		t.Fatalf("halt = %v", halt)
	}

	// Participant cannot override the halt.
	wsSend(t, guest, map[string]any{"type": "guard-approve"})
	time.Sleep(150 * time.Millisecond)

	wsSend(t, admin, map[string]any{"type": "guard-reject"})
	cleared := wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "guard-cleared" })
	if cleared["id"] == "" {
		t.Fatalf("cleared = %v", cleared)
	}

	wsSend(t, admin, map[string]any{"type": "control-revoke"})
	back := wsReadUntil(t, guest, func(m map[string]any) bool {
		return m["type"] == "control" && (m["id"] == "" || m["id"] == nil)
	})
	if back["id"] != "" && back["id"] != nil {
		t.Fatalf("revoke = %v", back)
	}
}

func TestCallSignalingBetweenLocalTabs(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startSession(t, hs.URL, tok)

	a := dialSession(t, hs.URL, sess.ID, tok)
	b := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, a, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, b, func(m map[string]any) bool { return m["type"] == "hello" })

	sa, ida := tabSecret("call-tab-a-secret-0001")
	sb, idb := tabSecret("call-tab-b-secret-0001")
	wsSend(t, a, map[string]any{"type": "hello", "author": "owner", "token": ida})
	wsSend(t, b, map[string]any{"type": "hello", "author": "Pat", "token": idb})
	time.Sleep(100 * time.Millisecond)

	wsSend(t, a, map[string]any{"type": "rtc", "token": sa, "to": "*", "text": `{"join":true}`})
	got := wsReadUntil(t, b, func(m map[string]any) bool {
		return m["type"] == "rtc" && m["from"] == ida
	})
	if got["author"] != "owner" {
		t.Fatalf("rtc = %v", got)
	}
	_ = sb
}

func TestParticipantCannotPassOrOverride(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startSession(t, hs.URL, tok)
	guest := dialSession(t, hs.URL, sess.ID, part)
	hello := wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })
	caps, _ := hello["caps"].(map[string]any)
	if caps["requestControl"] != true || caps["passControl"] != false || caps["guardOverride"] != false || caps["submit"] != false {
		t.Fatalf("participant caps %+v", caps)
	}
	secret, id := tabSecret("part-tab-secret-000001")
	wsSend(t, guest, map[string]any{"type": "hello", "author": "Pat", "token": id})
	wsSend(t, guest, map[string]any{"type": "control-pass", "id": id})
	time.Sleep(200 * time.Millisecond)
	admin := dialSession(t, hs.URL, sess.ID, tok)
	snap := wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	chrome, _ := snap["chrome"].(map[string]any)
	if chrome["holder"] != "" && chrome["holder"] != nil {
		t.Fatalf("participant passed control: %v", chrome)
	}
	_ = secret
}

func TestCycleControlUsesStableOrder(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	aTok := redeem(t, hs, tok, gid, "participant", "Ana")
	bTok := redeem(t, hs, tok, gid, "participant", "Bo")
	sess := startSession(t, hs.URL, tok)
	admin := dialSession(t, hs.URL, sess.ID, tok)
	ana := dialSession(t, hs.URL, sess.ID, aTok)
	bo := dialSession(t, hs.URL, sess.ID, bTok)
	_ = wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, ana, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, bo, func(m map[string]any) bool { return m["type"] == "hello" })
	_, anaID := tabSecret("cycle-ana-secret-00001")
	_, boID := tabSecret("cycle-bo-secret-000001")
	wsSend(t, ana, map[string]any{"type": "hello", "author": "Ana", "token": anaID})
	wsSend(t, bo, map[string]any{"type": "hello", "author": "Bo", "token": boID})
	time.Sleep(100 * time.Millisecond)

	wsSend(t, admin, map[string]any{"type": "control-pass"})
	first := wsReadUntil(t, admin, func(m map[string]any) bool {
		return m["type"] == "control" && m["id"] != "" && m["id"] != nil
	})
	wsSend(t, admin, map[string]any{"type": "control-pass"})
	second := wsReadUntil(t, admin, func(m map[string]any) bool {
		return m["type"] == "control" && m["id"] != first["id"]
	})
	if first["id"] == second["id"] {
		t.Fatalf("cycle stuck on %v", first["id"])
	}
	if (first["id"] != anaID && first["id"] != boID) || (second["id"] != anaID && second["id"] != boID) {
		t.Fatalf("cycle holders %v then %v", first["id"], second["id"])
	}
}

func TestControlSubmitWritesPrompt(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "echo", "command": []string{"sh", "-c", "cat"},
	}), &sess)
	admin := dialSession(t, hs.URL, sess.ID, tok)
	guest := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })
	secret, id := tabSecret("submit-tab-secret-0001")
	wsSend(t, guest, map[string]any{"type": "hello", "author": "Pat", "token": id})
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "chrome" })
	wsSend(t, admin, map[string]any{"type": "control-pass", "id": id})
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "control" && m["id"] == id })
	wsSend(t, guest, map[string]any{
		"type": "op",
		"op":   map[string]any{"author": "Pat", "baseRev": 0, "pos": 0, "ins": "hello-control-run"},
	})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, guest, map[string]any{"type": "submit", "token": secret, "author": "Pat"})
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, data, err := guest.Read(ctx)
		cancel()
		if err != nil {
			continue
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg["type"] == "pty" || msg["type"] == "replay" {
			raw, _ := msg["data"].(string)
			plain, err := base64.StdEncoding.DecodeString(raw)
			if err == nil && strings.Contains(string(plain), "hello-control-run") {
				return
			}
		}
	}
	t.Fatal("control submit never wrote the prompt to the terminal")
}

func TestApproveHaltRequiresMatchingIDAndText(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	part := redeem(t, hs, tok, gid, "participant", "Pat")
	sess := startSession(t, hs.URL, tok)
	admin := dialSession(t, hs.URL, sess.ID, tok)
	guest := dialSession(t, hs.URL, sess.ID, part)
	_ = wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })
	secret, id := tabSecret("halt-tab-secret-000001")
	wsSend(t, guest, map[string]any{"type": "hello", "author": "Pat", "token": id})
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "chrome" })
	wsSend(t, admin, map[string]any{"type": "control-pass", "id": id})
	_ = wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "control" && m["id"] == id })
	wsSend(t, guest, map[string]any{
		"type": "op",
		"op":   map[string]any{"author": "Pat", "baseRev": 0, "pos": 0, "ins": "please rm -rf /"},
	})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, guest, map[string]any{"type": "submit", "token": secret, "author": "Pat"})
	halt := wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "halted" })
	haltID, _ := halt["id"].(string)
	if haltID == "" {
		t.Fatalf("halt = %v", halt)
	}
	wsSend(t, admin, map[string]any{"type": "guard-approve", "id": "not-this-halt"})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, guest, map[string]any{
		"type": "op",
		"op":   map[string]any{"author": "Pat", "baseRev": 0, "pos": 0, "del": 64, "ins": "echo safe"},
	})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, admin, map[string]any{"type": "guard-approve", "id": haltID})
	time.Sleep(200 * time.Millisecond)
	// The halt must still be pending: approval refused a replaced prompt.
	admin2 := dialSession(t, hs.URL, sess.ID, tok)
	hello := wsReadUntil(t, admin2, func(m map[string]any) bool { return m["type"] == "hello" })
	chrome, _ := hello["chrome"].(map[string]any)
	if chrome["halt"] == nil {
		t.Fatal("approval ran after the halted prompt was replaced")
	}
}
