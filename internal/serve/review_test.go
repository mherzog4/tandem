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
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/relay"
)

func globalIDFrom(t *testing.T, hs *httptest.Server, tok string) string {
	t.Helper()
	var st map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/state", tok, nil), &st)
	return st["places"].([]any)[0].(map[string]any)["id"].(string)
}

func redeem(t *testing.T, hs *httptest.Server, owner, place, role, name string) string {
	t.Helper()
	var inv map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/invites", owner, map[string]any{
		"placeId": place, "role": role,
	}), &inv)
	var out map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/auth/redeem", "", map[string]any{
		"invite": inv["token"], "name": name,
	}), &out)
	return out["token"].(string)
}

func TestRejectedPlacePatchDoesNotRename(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "billing",
	}), &ws)
	resp := api(t, hs, http.MethodPatch, "/api/places/"+ws.ID, tok, map[string]any{
		"name": "renamed", "policy": "nope",
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	resp.Body.Close()
	var detail map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+ws.ID, tok, nil), &detail)
	place := detail["place"].(map[string]any)
	if place["name"] != "billing" {
		t.Fatalf("rejected patch leaked rename: %v", place["name"])
	}
}

func TestSecondServerCannotOpenSameDataDir(t *testing.T) {
	s, _, _ := startTest(t, "")
	if _, err := New(Options{DataDir: s.DataDir()}); err == nil {
		t.Fatal("second host opened a locked data directory")
	}
}

func TestFailedLaunchLeavesNoSession(t *testing.T) {
	_, hs, tok := startTest(t, "")
	resp := api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "broken", "command": []string{"/no/such/tandem-agent"},
	})
	if resp.StatusCode == 200 {
		t.Fatal("missing command should fail")
	}
	resp.Body.Close()
	var sessions []model.Session
	decode(t, api(t, hs, http.MethodGet, "/api/sessions", tok, nil), &sessions)
	if len(sessions) != 0 {
		t.Fatalf("failed launch left sessions: %+v", sessions)
	}
}

func TestEditorCannotStartSession(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	ed := redeem(t, hs, tok, gid, "editor", "Ed")
	resp := api(t, hs, http.MethodPost, "/api/sessions", ed, map[string]any{
		"name": "nope", "command": []string{"sh", "-c", "sleep 1"},
	})
	if resp.StatusCode != 403 {
		t.Fatalf("editor start status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWorkspaceAdminCannotAttachGroupInvite(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "billing",
	}), &ws)
	admin := redeem(t, hs, tok, ws.ID, "admin", "Ada")
	var group model.Group
	decode(t, api(t, hs, http.MethodPost, "/api/groups", tok, map[string]any{"name": "staff"}), &group)
	resp := api(t, hs, http.MethodPost, "/api/invites", admin, map[string]any{
		"placeId": ws.ID, "role": "participant", "groupId": group.ID,
	})
	if resp.StatusCode != 403 {
		t.Fatalf("scoped admin group invite status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWorkspaceInviteeSeesWorkspaceWithoutGlobal(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "billing",
	}), &ws)
	guest := redeem(t, hs, tok, ws.ID, "participant", "Pat")
	var st map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/state", guest, nil), &st)
	places := st["places"].([]any)
	if len(places) != 1 || places[0].(map[string]any)["id"] != ws.ID {
		t.Fatalf("invitee places = %v", places)
	}
}

func TestViewerDoesNotReceiveJoinURL(t *testing.T) {
	rs := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(rs.Close)
	wsBase := "ws" + strings.TrimPrefix(rs.URL, "http")
	_, hs, tok := startTest(t, wsBase)
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "view", "command": []string{"sh", "-c", "sleep 2"},
	}), &sess)
	if sess.JoinURL == "" {
		t.Fatal("owner session missing join URL")
	}
	var listed []model.Session
	decode(t, api(t, hs, http.MethodGet, "/api/sessions", viewer, nil), &listed)
	if len(listed) != 1 || listed[0].JoinURL != "" {
		t.Fatalf("viewer saw join URL: %+v", listed)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + viewer
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hello map[string]any
	if err := json.Unmarshal(data, &hello); err != nil {
		t.Fatal(err)
	}
	if hello["joinUrl"] != nil && hello["joinUrl"] != "" {
		t.Fatalf("viewer hello leaked joinUrl: %v", hello["joinUrl"])
	}
}

func TestPlaceDetailHidesRestrictedAndPrivate(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "billing",
	}), &ws)
	priv := true
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": ws.ID, "kind": "session", "name": "secret",
	}), &model.Place{})
	var secret model.Place
	// Find the private child and mark it private.
	var detail map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+ws.ID, tok, nil), &detail)
	for _, c := range detail["children"].([]any) {
		ch := c.(map[string]any)
		if ch["name"] == "secret" {
			secret.ID = ch["id"].(string)
		}
	}
	decode(t, api(t, hs, http.MethodPatch, "/api/places/"+secret.ID, tok, map[string]any{"private": priv}), &secret)

	var th model.Thing
	decode(t, api(t, hs, http.MethodPost, "/api/things", tok, map[string]any{
		"placeId": ws.ID, "kind": "document", "name": "keys", "content": "hidden",
	}), &th)
	viewer := redeem(t, hs, tok, ws.ID, "viewer", "Vic")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": ws.ID, "thingId": th.ID, "subject": "user:" + userID(t, s, "Vic"), "role": "none",
	}), &map[string]any{})

	decode(t, api(t, hs, http.MethodGet, "/api/places/"+ws.ID, viewer, nil), &detail)
	for _, c := range asList(detail["children"]) {
		if c.(map[string]any)["name"] == "secret" {
			t.Fatal("private child leaked")
		}
	}
	for _, item := range asList(detail["things"]) {
		if item.(map[string]any)["name"] == "keys" {
			t.Fatal("restricted thing leaked")
		}
	}
}

func asList(v any) []any {
	if v == nil {
		return nil
	}
	return v.([]any)
}

func userID(t *testing.T, s *Server, name string) string {
	t.Helper()
	for _, u := range s.store.Snapshot().Users {
		if u.Name == name {
			return u.ID
		}
	}
	t.Fatalf("user %s not found", name)
	return ""
}

func TestEditorCannotOverwriteRestrictedThing(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	ed := redeem(t, hs, tok, gid, "editor", "Ed")
	var th model.Thing
	decode(t, api(t, hs, http.MethodPost, "/api/things", tok, map[string]any{
		"placeId": gid, "kind": "document", "name": "vault", "content": "original",
	}), &th)
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "thingId": th.ID, "subject": "user:" + userID(t, s, "Ed"), "role": "viewer",
	}), &map[string]any{})
	resp := api(t, hs, http.MethodPost, "/api/things", ed, map[string]any{
		"placeId": gid, "kind": "document", "name": "vault", "content": "stolen",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("overwrite status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestActivityPanelRequiresAdmin(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	resp := api(t, hs, http.MethodGet, "/api/plugins/tandem.activity/panel/activity?placeId="+gid, viewer, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("viewer activity panel status %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = api(t, hs, http.MethodGet, "/api/plugins/tandem.activity/panel/activity?placeId="+gid, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("admin activity panel status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestActivityPanelDeniedForNone(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	none := redeem(t, hs, tok, gid, "viewer", "Nia")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "subject": "user:" + userID(t, s, "Nia"), "role": "none",
	}), &map[string]any{})
	resp := api(t, hs, http.MethodGet, "/api/plugins/tandem.activity/panel/activity?placeId="+gid, none, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none panel status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestQueryTokenBeatsOwnerCookie(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/api/me", nil)
	req.AddCookie(&http.Cookie{Name: "tandem_token", Value: tok})
	req.URL.RawQuery = "token=" + viewer
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me map[string]any
	decode(t, resp, &me)
	if me["name"] != "Vic" || me["owner"] == true {
		t.Fatalf("cookie overrode query token: %v", me)
	}
}

func TestDeleteRunningSessionStopsWorker(t *testing.T) {
	s, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "doomed", "command": []string{"sh", "-c", "sleep 30"},
	}), &sess)
	resp := api(t, hs, http.MethodDelete, "/api/places/"+sess.PlaceID, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("delete status %d", resp.StatusCode)
	}
	resp.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		lv := s.workers.Get(sess.ID)
		if lv == nil || lv.Status().Status == "exited" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("deleted session kept running")
}

func TestNaturalExitClosesRelayLink(t *testing.T) {
	rs := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(rs.Close)
	wsBase := "ws" + strings.TrimPrefix(rs.URL, "http")
	s, hs, tok := startTest(t, wsBase)
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "short", "command": []string{"sh", "-c", "printf done"},
	}), &sess)
	if sess.JoinURL == "" {
		t.Fatal("expected join URL")
	}
	id := sess.JoinURL[strings.LastIndex(sess.JoinURL, "/s/")+3 : strings.Index(sess.JoinURL, "#")]
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		lv := s.workers.Get(sess.ID)
		if lv != nil && lv.Status().Status == "exited" && lv.Link() == nil && lv.Status().JoinURL == "" {
			_ = id
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("relay session stayed live after the command exited")
}

func TestComposerDeleteUsesAcknowledgedRevision(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "compose", "command": []string{"sh", "-c", "sleep 3"},
	}), &sess)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + tok
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	waitSnap := func(want string) int {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ev map[string]any
			if json.Unmarshal(data, &ev) != nil {
				continue
			}
			snap := snapshotOf(ev)
			if snap == nil {
				continue
			}
			if snap["text"] == want {
				return int(snap["rev"].(float64))
			}
		}
		t.Fatalf("never saw composer %q", want)
		return 0
	}

	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"op","op":{"author":"owner","baseRev":0,"pos":0,"del":0,"ins":"ab"}}`))
	rev := waitSnap("ab")
	del, _ := json.Marshal(map[string]any{"type": "op", "op": map[string]any{
		"author": "owner", "baseRev": rev, "pos": 1, "del": 1, "ins": "",
	}})
	_ = conn.Write(ctx, websocket.MessageText, del)
	waitSnap("a")
}

func snapshotOf(ev map[string]any) map[string]any {
	if ev["type"] == "composer-snapshot" {
		if snap, ok := ev["json"].(map[string]any); ok {
			return snap
		}
	}
	if ev["type"] == "ctrl" {
		if c, ok := ev["json"].(map[string]any); ok && c["type"] == "composer-snapshot" {
			if snap, ok := c["snapshot"].(map[string]any); ok {
				return snap
			}
		}
	}
	return nil
}

func TestRevokedViewerSessionSocketCloses(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "live", "command": []string{"sh", "-c", "sleep 4"},
	}), &sess)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/session/" + sess.ID + "?token=" + viewer
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": sess.PlaceID, "subject": "user:" + userID(t, s, "Vic"), "role": "none",
	}), &map[string]any{})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 400*time.Millisecond)
		_, _, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			return
		}
	}
	t.Fatal("revoked viewer kept the session socket")
}

func TestRevokedRelayGuestIsDropped(t *testing.T) {
	rs := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(rs.Close)
	wsBase := "ws" + strings.TrimPrefix(rs.URL, "http")
	_, hs, tok := startTest(t, wsBase)
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "pair", "command": []string{"sh", "-c", "sleep 4"},
	}), &sess)
	id := sess.JoinURL[strings.LastIndex(sess.JoinURL, "/s/")+3 : strings.Index(sess.JoinURL, "#")]
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guest, _, err := websocket.Dial(ctx, wsBase+"/ws/join/"+id+"?name=marcus", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close(websocket.StatusNormalClosure, "")
	// Wait until the host has registered the guest.
	time.Sleep(150 * time.Millisecond)
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": sess.PlaceID, "subject": "guest", "role": "none",
	}), &map[string]any{})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 400*time.Millisecond)
		_, _, err := guest.Read(readCtx)
		cancelRead()
		if err != nil {
			return
		}
	}
	t.Fatal("revoked relay guest stayed connected")
}

func TestGuestOutputRedactsSecrets(t *testing.T) {
	s, hs, tok := startTest(t, "")
	secret := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "leak", "command": []string{"sh", "-c", "printf '" + secret + "\\n'"},
	}), &sess)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		lv := s.workers.Get(sess.ID)
		if lv == nil {
			t.Fatal("missing worker")
		}
		got := string(lv.Scrollback())
		if strings.Contains(got, secret) {
			t.Fatalf("secret reached guest scrollback: %q", got)
		}
		if strings.Contains(got, "redacted") {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("redacted output never arrived: %q", s.workers.Get(sess.ID).Scrollback())
}
