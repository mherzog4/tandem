package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/term/sshtest"
)

func TestAutoStartFailsWhenMachineIdentityDisappears(t *testing.T) {
	srv := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": srv.Host, "port": srv.Port, "user": srv.User,
		"identityFile": srv.Identity, "knownHosts": srv.KnownHosts,
	}), &map[string]any{})
	if err := os.Remove(srv.Identity); err != nil {
		t.Fatal(err)
	}
	resp := api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "auto", "kind": "auto",
	})
	if resp.StatusCode == 200 {
		t.Fatal("auto start fell back to a local shell after the identity disappeared")
	}
	resp.Body.Close()

	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "local-ok", "kind": "local",
	}), &tm)
	if tm.Kind != "local" {
		t.Fatalf("explicit local start %+v", tm)
	}
}

func TestRejectedPlaceDeleteKeepsTerminals(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "keep",
	}), &ws)
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": ws.ID, "kind": "workspace", "name": "child",
	}), &model.Place{})
	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": ws.ID, "name": "stay", "kind": "local",
	}), &tm)

	resp := api(t, hs, http.MethodDelete, "/api/places/"+ws.ID, tok, nil)
	if resp.StatusCode == 200 {
		t.Fatal("deleted a non-leaf place")
	}
	resp.Body.Close()

	var got model.Terminal
	decode(t, api(t, hs, http.MethodGet, "/api/terminals/"+tm.ID, tok, nil), &got)
	if got.Status != "running" {
		t.Fatalf("rejected delete stopped terminal: %+v", got)
	}
}

func TestSSHStartAfterPlaceDeleteReturnsNotFound(t *testing.T) {
	srv := sshtest.StartDelayed(t, 600*time.Millisecond)
	_, hs, tok := startTestTimeout(t, 3*time.Second)
	gid := globalIDFrom(t, hs, tok)
	var ws model.Place
	decode(t, api(t, hs, http.MethodPost, "/api/places", tok, map[string]any{
		"parentId": gid, "kind": "workspace", "name": "gone",
	}), &ws)
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+ws.ID+"/machine", tok, map[string]any{
		"host": srv.Host, "port": srv.Port, "user": srv.User,
		"identityFile": srv.Identity, "knownHosts": srv.KnownHosts,
	}), &map[string]any{})

	done := make(chan int, 1)
	go func() {
		resp := api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
			"placeId": ws.ID, "name": "race", "kind": "ssh",
		})
		done <- resp.StatusCode
		resp.Body.Close()
	}()
	time.Sleep(150 * time.Millisecond)
	resp := api(t, hs, http.MethodDelete, "/api/places/"+ws.ID, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("delete during dial %d", resp.StatusCode)
	}
	resp.Body.Close()
	select {
	case code := <-done:
		if code != 404 {
			t.Fatalf("start after delete status %d", code)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("start did not finish")
	}
	var list []model.Terminal
	decode(t, api(t, hs, http.MethodGet, "/api/terminals", tok, nil), &list)
	for _, tm := range list {
		if tm.PlaceID == ws.ID && tm.Status == "running" {
			t.Fatalf("orphan terminal %+v", tm)
		}
	}
}

func TestTerminalWSRejectsCrossOrigin(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "shell", "kind": "local",
	}), &tm)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/terminal/" + tm.ID + "?token=" + tok
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://evil.example"}},
	})
	if err == nil {
		t.Fatal("cross-origin terminal socket accepted")
	}
	if resp != nil && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status %d", resp.StatusCode)
	}
}

func TestMachineThingNoneGrantHidesTarget(t *testing.T) {
	srv := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	var saved map[string]any
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": srv.Host, "port": srv.Port, "user": srv.User,
		"identityFile": srv.Identity, "knownHosts": srv.KnownHosts,
	}), &saved)
	thing := saved["thing"].(map[string]any)
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "thingId": thing["id"], "subject": userSubject(t, hs, tok, "Vic"), "role": "none",
	}), &map[string]any{})

	var view map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/machine", viewer, nil), &view)
	raw, _ := json.Marshal(view)
	if view["configured"] == true || strings.Contains(string(raw), srv.Host) {
		t.Fatalf("None grant still saw machine: %s", raw)
	}
}

func TestSSHStartHonorsMachineThingDenial(t *testing.T) {
	srv := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	admin := redeem(t, hs, tok, gid, "admin", "Ada")
	var saved map[string]any
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": srv.Host, "port": srv.Port, "user": srv.User,
		"identityFile": srv.Identity, "knownHosts": srv.KnownHosts,
	}), &saved)
	thing := saved["thing"].(map[string]any)
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "thingId": thing["id"], "subject": userSubject(t, hs, tok, "Ada"), "role": "none",
	}), &map[string]any{})

	resp := api(t, hs, http.MethodPost, "/api/terminals", admin, map[string]any{
		"placeId": gid, "name": "denied", "kind": "ssh",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("machine None grant started SSH terminal: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestLocalTerminalWritesAreSigned(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "signed", "kind": "local",
	}), &tm)
	lv := s.terminals.Get(tm.ID)
	if lv == nil {
		t.Fatal("missing live terminal")
	}
	if err := lv.WriteHost([]byte("printf 'SIGNED-OK\\n'\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(string(lv.Scrollback()), "SIGNED-OK") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("signed local write never reached the PTY: %q", lv.Scrollback())
}
