package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/model"
)

func dialWatch(t *testing.T, hsURL, tok string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	url := "ws" + strings.TrimPrefix(hsURL, "http") + "/ws?token=" + tok
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func readJSONMsg(t *testing.T, conn *websocket.Conn, match func(map[string]any) bool) map[string]any {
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
	t.Fatal("timed out waiting for message")
	return nil
}

func membersOf(t *testing.T, raw any) []map[string]any {
	t.Helper()
	arr, _ := raw.([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, x := range arr {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func findMember(members []map[string]any, name string) map[string]any {
	for _, m := range members {
		if m["name"] == name {
			return m
		}
	}
	return nil
}

func TestPresenceMultiTabAndRBAC(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	part := redeem(t, hs, tok, gid, "participant", "Pat")

	var priv model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "secret",
	}), &priv)
	privTrue := true
	decode(t, api(t, hs, http.MethodPatch, "/api/places/"+priv.ID, tok, map[string]any{
		"private": privTrue,
	}), &map[string]any{})

	sess := startSession(t, hs.URL, tok)

	ownerA := dialSession(t, hs.URL, sess.ID, tok)
	ownerB := dialSession(t, hs.URL, sess.ID, tok)
	_ = wsReadUntil(t, ownerA, func(m map[string]any) bool { return m["type"] == "hello" })
	helloB := wsReadUntil(t, ownerB, func(m map[string]any) bool { return m["type"] == "hello" })
	pres, _ := helloB["presence"].(map[string]any)
	owner := findMember(membersOf(t, pres["session"]), "owner")
	if owner == nil {
		t.Fatalf("owner missing from session roster: %v", pres)
	}
	if tabs, _ := owner["tabs"].(float64); tabs < 2 {
		t.Fatalf("expected 2 owner tabs, got %v", owner)
	}

	_ = ownerB.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	var after map[string]any
	for time.Now().Before(deadline) {
		resp := api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/presence", tok, nil)
		decode(t, resp, &after)
		if m := findMember(membersOf(t, after["members"]), "owner"); m != nil {
			if tabs, _ := m["tabs"].(float64); tabs == 1 {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if m := findMember(membersOf(t, after["members"]), "owner"); m == nil {
		t.Fatal("closing one tab dropped the owner")
	} else if tabs, _ := m["tabs"].(float64); tabs != 1 {
		t.Fatalf("tabs after one close = %v", m)
	}

	guest := dialSession(t, hs.URL, sess.ID, part)
	helloG := wsReadUntil(t, guest, func(m map[string]any) bool { return m["type"] == "hello" })
	if helloG["role"] != "participant" {
		t.Fatalf("role %v", helloG["role"])
	}
	view := dialSession(t, hs.URL, sess.ID, viewer)
	helloV := wsReadUntil(t, view, func(m map[string]any) bool { return m["type"] == "hello" })
	vpres, _ := helloV["presence"].(map[string]any)
	if findMember(membersOf(t, vpres["session"]), "Pat") == nil {
		t.Fatalf("viewer did not see participant: %v", vpres)
	}

	resp := api(t, hs, http.MethodGet, "/api/places/"+priv.ID+"/presence", viewer, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("viewer presence on private place status %d", resp.StatusCode)
	}
	resp.Body.Close()

	watch := dialWatch(t, hs.URL, viewer)
	snap := readJSONMsg(t, watch, func(m map[string]any) bool { return m["type"] == "presence-snapshot" })
	places, _ := snap["places"].(map[string]any)
	if _, ok := places[priv.ID]; ok {
		t.Fatal("viewer received presence for a private place")
	}
	wsSend(t, watch, map[string]any{"type": "here", "placeId": priv.ID})
	time.Sleep(100 * time.Millisecond)
	resp = api(t, hs, http.MethodGet, "/api/places/"+gid+"/presence", viewer, nil)
	var roster map[string]any
	decode(t, resp, &roster)
	if findMember(membersOf(t, roster["members"]), "Vic") == nil {
		t.Fatalf("viewer missing from global roster: %v", roster)
	}
}

func TestNoneCannotSubscribeSession(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	noneTok := redeem(t, hs, tok, gid, "viewer", "Nia")
	var userID string
	// Find Nia's user id from grants after creating a none grant on a session.
	sess := startSession(t, hs.URL, tok)
	var users []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/users", tok, nil), &users)
	for _, u := range users {
		if u["name"] == "Nia" {
			userID, _ = u["id"].(string)
		}
	}
	if userID == "" {
		t.Fatal("missing user")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": sess.PlaceID, "subject": "user:" + userID, "role": "none",
	}), &map[string]any{})

	resp := api(t, hs, http.MethodGet, "/api/sessions/"+sess.ID+"/presence", noneTok, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none presence status %d", resp.StatusCode)
	}
	resp.Body.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + noneTok
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("none subscribed to session websocket")
	}
}

func TestWatchPresenceHereAndLeave(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	watch := dialWatch(t, hs.URL, tok)
	_ = readJSONMsg(t, watch, func(m map[string]any) bool { return m["type"] == "presence-snapshot" })
	wsSend(t, watch, map[string]any{"type": "here", "placeId": gid})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var roster map[string]any
		decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/presence", tok, nil), &roster)
		if findMember(membersOf(t, roster["members"]), "owner") != nil {
			_ = watch.Close(websocket.StatusNormalClosure, "")
			deadline = time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/presence", tok, nil), &roster)
				if findMember(membersOf(t, roster["members"]), "owner") == nil {
					return
				}
				time.Sleep(30 * time.Millisecond)
			}
			t.Fatal("owner stayed on roster after watch disconnect")
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("owner never appeared on place roster")
}
