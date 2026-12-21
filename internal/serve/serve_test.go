package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/e2e"
	"github.com/mherzog4/tandem/internal/hostlink"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/relay"
)

func startTest(t *testing.T, relayURL string) (*Server, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(Options{DataDir: dir, Relay: relayURL, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return s, hs, s.OwnerToken()
}

func api(t *testing.T, hs *httptest.Server, method, path, token string, body any) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, hs.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

func TestAuthRequired(t *testing.T) {
	_, hs, _ := startTest(t, "")
	resp := api(t, hs, http.MethodGet, "/api/state", "", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestPlacesPersistAndInherit(t *testing.T) {
	s, hs, tok := startTest(t, "")
	var st map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/state", tok, nil), &st)
	places := st["places"].([]any)
	gid := places[0].(map[string]any)["id"].(string)

	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "billing",
	}), &ws)

	decode(t, api(t, hs, http.MethodPost, "/api/things", tok, map[string]any{
		"placeId": gid, "kind": "instructions", "name": "style", "content": "global",
	}), &map[string]any{})
	decode(t, api(t, hs, http.MethodPost, "/api/things", tok, map[string]any{
		"placeId": ws.ID, "kind": "instructions", "name": "style", "content": "workspace",
	}), &map[string]any{})

	var resolved []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+ws.ID+"/things", tok, nil), &resolved)
	found := false
	for _, th := range resolved {
		if th["name"] == "style" && th["content"] == "workspace" {
			found = true
		}
	}
	if !found {
		t.Fatalf("resolved = %v", resolved)
	}

	// Reopen the same data dir: the workspace is still there.
	s.Close()
	s2, err := New(Options{DataDir: s.DataDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ok := false
	for _, p := range s2.store.Snapshot().Places {
		if p.ID == ws.ID {
			ok = true
		}
	}
	if !ok {
		t.Fatal("place did not persist")
	}
}

func TestInviteRedeemAndRBAC(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var st map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/state", tok, nil), &st)
	gid := st["places"].([]any)[0].(map[string]any)["id"].(string)

	var inv map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/invites", tok, map[string]any{
		"placeId": gid, "role": "viewer",
	}), &inv)
	raw := inv["token"].(string)

	var redeemed map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/auth/redeem", "", map[string]any{
		"invite": raw, "name": "Marcus",
	}), &redeemed)
	guestTok := redeemed["token"].(string)

	resp := api(t, hs, http.MethodPost, "/api/places", guestTok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "nope",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer create place status %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = api(t, hs, http.MethodGet, "/api/places/"+gid, guestTok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("viewer read status %d", resp.StatusCode)
	}
	resp.Body.Close()

	decode(t, api(t, hs, http.MethodPost, "/api/invites/"+inv["id"].(string)+"/revoke", tok, map[string]any{}), &map[string]any{})
	resp = api(t, hs, http.MethodPost, "/api/auth/redeem", "", map[string]any{"invite": raw, "name": "Other"})
	if resp.StatusCode == 200 {
		t.Fatal("revoked invite redeemed")
	}
	resp.Body.Close()
}

func TestMultiSessionWorkers(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var a, b model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "one", "command": []string{"sh", "-c", "printf ONE; sleep 1"},
	}), &a)
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "two", "command": []string{"sh", "-c", "printf TWO; sleep 1"},
	}), &b)
	if a.ID == "" || b.ID == "" || a.ID == b.ID {
		t.Fatalf("sessions %+v %+v", a, b)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var list []model.Session
		decode(t, api(t, hs, http.MethodGet, "/api/sessions", tok, nil), &list)
		if len(list) >= 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("sessions not listed")
}

func TestPluginReloadAPI(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var plugs []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/plugins", tok, nil), &plugs)
	if len(plugs) == 0 {
		t.Fatal("expected plugins")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/reload", tok, map[string]any{}), &plugs)
	var panel map[string]string
	decode(t, api(t, hs, http.MethodGet, "/api/plugins/tandem.activity/panel/activity", tok, nil), &panel)
	if panel["html"] == "" {
		t.Fatal("empty panel")
	}
}

func TestRelayGuestLinkComposeOnly(t *testing.T) {
	rs := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(rs.Close)
	wsBase := "ws" + strings.TrimPrefix(rs.URL, "http")
	_, hs, tok := startTest(t, wsBase)

	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "pair", "command": []string{"sh", "-c", "sleep 3"},
	}), &sess)
	if sess.JoinURL == "" {
		t.Fatal("expected relay join URL")
	}
	frag := sess.JoinURL[strings.Index(sess.JoinURL, "#")+1:]
	key, err := e2e.DecodeKey(strings.TrimPrefix(frag, e2e.FragmentParam+"="))
	if err != nil {
		t.Fatal(err)
	}
	cipher, _ := e2e.NewCipher(key)
	id := sess.JoinURL[strings.LastIndex(sess.JoinURL, "/s/")+3 : strings.Index(sess.JoinURL, "#")]

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guest, _, err := websocket.Dial(ctx, wsBase+"/ws/join/"+id+"?name=marcus", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close(websocket.StatusNormalClosure, "")

	// Wait for snapshot, then send a composer op as an anonymous guest.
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
		if json.Unmarshal(plain[1:], &m) == nil && m["type"] == "composer-snapshot" {
			sawSnap = true
		}
	}
	if !sawSnap {
		t.Fatal("guest never got composer snapshot")
	}
	frame := append([]byte{hostlink.FrameCtrl}, []byte(`{"type":"op","op":{"author":"marcus","baseRev":0,"pos":0,"ins":"hello from guest"}}`)...)
	if err := guest.Write(ctx, websocket.MessageBinary, cipher.Seal(frame)); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, data, err := guest.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := cipher.Open(data)
		if err != nil || len(plain) < 2 || plain[0] != hostlink.FrameCtrl {
			continue
		}
		var m map[string]any
		if json.Unmarshal(plain[1:], &m) == nil && m["type"] == "composer-op" {
			return
		}
	}
	t.Fatal("guest composer op was not applied")
}

func TestViewerCannotComposeOnSessionWS(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var st map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/state", tok, nil), &st)
	gid := st["places"].([]any)[0].(map[string]any)["id"].(string)
	var inv map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/invites", tok, map[string]any{"placeId": gid, "role": "viewer"}), &inv)
	var redeemed map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/auth/redeem", "", map[string]any{"invite": inv["token"], "name": "Vic"}), &redeemed)
	guestTok := redeemed["token"].(string)

	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "view", "command": []string{"sh", "-c", "sleep 2"},
	}), &sess)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + guestTok
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"op","op":{"author":"Vic","baseRev":0,"pos":0,"ins":"nope"}}`))
	time.Sleep(200 * time.Millisecond)

	// Owner checks the composer stayed empty via a second socket.
	ownerURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + tok
	own, _, err := websocket.Dial(ctx, ownerURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, data, err := own.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		if ev["type"] == "composer-snapshot" {
			js, _ := json.Marshal(ev["json"])
			if strings.Contains(string(js), "nope") {
				t.Fatal("viewer compose reached the document")
			}
			return
		}
	}
	t.Fatal("no composer snapshot")
}
