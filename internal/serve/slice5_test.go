package serve

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/term/sshtest"
)

func TestMachineConfigRBACAndRedaction(t *testing.T) {
	srv := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	none := redeem(t, hs, tok, gid, "viewer", "Nia")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "subject": userSubject(t, hs, tok, "Nia"), "role": "none",
	}), &map[string]any{})

	body := map[string]any{
		"host": srv.Host, "port": srv.Port, "user": srv.User,
		"identityFile": srv.Identity, "knownHosts": srv.KnownHosts,
	}
	for _, tokRole := range []string{viewer, editor, none} {
		resp := api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tokRole, body)
		if resp.StatusCode != 403 {
			t.Fatalf("non-admin machine put %d", resp.StatusCode)
		}
		resp.Body.Close()
	}

	var saved map[string]any
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, body), &saved)

	var adminView map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/machine", tok, nil), &adminView)
	target := adminView["target"].(map[string]any)
	if target["identityFile"] != srv.Identity {
		t.Fatalf("admin machine view %+v", adminView)
	}

	var viewerView map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/machine", viewer, nil), &viewerView)
	raw, _ := json.Marshal(viewerView)
	if strings.Contains(string(raw), srv.Identity) || strings.Contains(string(raw), srv.KnownHosts) {
		t.Fatalf("viewer saw credential paths: %s", raw)
	}
	vt := viewerView["target"].(map[string]any)
	if vt["host"] != srv.Host || vt["user"] != srv.User {
		t.Fatalf("viewer target %+v", vt)
	}

	resp := api(t, hs, http.MethodGet, "/api/places/"+gid+"/machine", none, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none machine get %d", resp.StatusCode)
	}
	resp.Body.Close()

	var things []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/things", viewer, nil), &things)
	blob, _ := json.Marshal(things)
	if strings.Contains(string(blob), srv.Identity) {
		t.Fatalf("things leaked identity path: %s", blob)
	}
}

func TestMachineRejectsUnsafeConfig(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	for _, body := range []map[string]any{
		{"host": "", "user": "deploy"},
		{"host": "-oProxyCommand=id", "user": "deploy"},
		{"host": "ok.example", "user": "deploy", "port": 70000},
		{"host": "ok.example", "user": "deploy", "identityFile": "relative"},
	} {
		resp := api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, body)
		if resp.StatusCode != 400 {
			t.Fatalf("%v status %d", body, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

func TestLocalTerminalRBACAttachAndCatchUp(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	participant := redeem(t, hs, tok, gid, "participant", "Pat")
	none := redeem(t, hs, tok, gid, "viewer", "Nia")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "subject": userSubject(t, hs, tok, "Nia"), "role": "none",
	}), &map[string]any{})

	for _, roleTok := range []string{viewer, editor, participant, none} {
		resp := api(t, hs, http.MethodPost, "/api/terminals", roleTok, map[string]any{
			"placeId": gid, "name": "nope", "kind": "local",
		})
		if resp.StatusCode != 403 {
			t.Fatalf("non-admin start %d", resp.StatusCode)
		}
		resp.Body.Close()
	}

	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "shell", "kind": "local",
	}), &tm)
	if tm.ID == "" || tm.Kind != "local" {
		t.Fatalf("terminal %+v", tm)
	}

	resp := api(t, hs, http.MethodGet, "/api/terminals/"+tm.ID, none, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none get %d", resp.StatusCode)
	}
	resp.Body.Close()

	admin := dialTerminal(t, hs.URL, tm.ID, tok)
	hello := wsReadUntil(t, admin, func(m map[string]any) bool { return m["type"] == "hello" })
	caps := hello["caps"].(map[string]any)
	if caps["terminalInput"] != true {
		t.Fatalf("admin caps %+v", caps)
	}
	wsSend(t, admin, map[string]any{"type": "keys", "keys": "printf 'TERM-READY\\n'\n"})
	waitTerminalText(t, admin, "TERM-READY")

	view := dialTerminal(t, hs.URL, tm.ID, viewer)
	vhello := wsReadUntil(t, view, func(m map[string]any) bool { return m["type"] == "hello" })
	vcaps := vhello["caps"].(map[string]any)
	if vcaps["terminalRead"] != true || vcaps["terminalInput"] == true {
		t.Fatalf("viewer caps %+v", vcaps)
	}
	wsSend(t, view, map[string]any{"type": "keys", "keys": "printf 'VIEWER-RAN\\n'\n"})
	wsSend(t, view, map[string]any{"type": "resize", "cols": 40, "rows": 12})
	time.Sleep(150 * time.Millisecond)
	wsSend(t, admin, map[string]any{"type": "keys", "keys": "printf 'AFTER-VIEWER\\n'\n"})
	buf := waitTerminalText(t, admin, "AFTER-VIEWER")
	if strings.Contains(buf, "VIEWER-RAN") {
		t.Fatal("viewer keystrokes reached the terminal")
	}

	_ = view.Close(websocket.StatusNormalClosure, "")
	re := dialTerminal(t, hs.URL, tm.ID, viewer)
	_ = wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "hello" })
	replay := wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "replay" })
	plain, _ := base64.StdEncoding.DecodeString(replay["data"].(string))
	if !strings.Contains(string(plain), "TERM-READY") {
		t.Fatalf("reconnect missed scrollback: %q", plain)
	}

	var roster map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/terminals/"+tm.ID+"/presence", viewer, nil), &roster)
	members, _ := roster["members"].([]any)
	if len(members) == 0 {
		t.Fatal("terminal presence empty")
	}

	resp = api(t, hs, http.MethodPost, "/api/terminals/"+tm.ID+"/stop", viewer, map[string]any{})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer stop %d", resp.StatusCode)
	}
	resp.Body.Close()
	decode(t, api(t, hs, http.MethodPost, "/api/terminals/"+tm.ID+"/stop", tok, map[string]any{}), &map[string]any{})
}

func TestSSHTerminalAPIAndUnreachableDoesNotBlockState(t *testing.T) {
	sshSrv := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": sshSrv.Host, "port": sshSrv.Port, "user": sshSrv.User,
		"identityFile": sshSrv.Identity, "knownHosts": sshSrv.KnownHosts,
	}), &map[string]any{})

	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "remote", "kind": "ssh",
	}), &tm)
	if tm.Kind != "ssh" {
		t.Fatalf("kind %s", tm.Kind)
	}
	conn := dialTerminal(t, hs.URL, tm.ID, tok)
	_ = wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })
	wsSend(t, conn, map[string]any{"type": "keys", "keys": "printf 'SSH-API\\n'\n"})
	waitTerminalText(t, conn, "SSH-API")
	wsSend(t, conn, map[string]any{"type": "resize", "cols": 88, "rows": 26})

	silent, closeSilent := sshtest.StartSilent(t)
	defer closeSilent()
	host, port := splitAddr(t, silent)
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": host, "port": port, "user": sshSrv.User,
		"identityFile": sshSrv.Identity, "knownHosts": sshSrv.KnownHosts,
	}), &map[string]any{})

	// Recreate the server manager timeout by starting a hang dial on a
	// fresh host with a short timeout.
	_, hs2, tok2 := startTestTimeout(t, 400*time.Millisecond)
	gid2 := globalIDFrom(t, hs2, tok2)
	decode(t, api(t, hs2, http.MethodPut, "/api/places/"+gid2+"/machine", tok2, map[string]any{
		"host": host, "port": port, "user": sshSrv.User,
		"identityFile": sshSrv.Identity, "knownHosts": sshSrv.KnownHosts,
	}), &map[string]any{})

	done := make(chan int, 1)
	go func() {
		resp := api(t, hs2, http.MethodPost, "/api/terminals", tok2, map[string]any{
			"placeId": gid2, "name": "hang", "kind": "ssh",
		})
		done <- resp.StatusCode
		resp.Body.Close()
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	resp := api(t, hs2, http.MethodGet, "/api/state", tok2, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("state %d", resp.StatusCode)
	}
	resp.Body.Close()
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("/api/state blocked on SSH dial")
	}
	select {
	case code := <-done:
		if code == 200 {
			t.Fatal("silent SSH host started a terminal")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSH start did not time out")
	}
}

func TestSSHHostKeyRejectedByAPI(t *testing.T) {
	good := sshtest.Start(t)
	other := sshtest.Start(t)
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	decode(t, api(t, hs, http.MethodPut, "/api/places/"+gid+"/machine", tok, map[string]any{
		"host": good.Host, "port": good.Port, "user": good.User,
		"identityFile": good.Identity, "knownHosts": other.KnownHosts,
	}), &map[string]any{})
	resp := api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "badkey", "kind": "ssh",
	})
	if resp.StatusCode == 200 {
		t.Fatal("started a terminal with the wrong host key")
	}
	resp.Body.Close()
}

func TestGuestCannotReachHostTerminals(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	var tm model.Terminal
	decode(t, api(t, hs, http.MethodPost, "/api/terminals", tok, map[string]any{
		"placeId": gid, "name": "shell", "kind": "local",
	}), &tm)
	resp := api(t, hs, http.MethodGet, "/api/terminals/"+tm.ID, "", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("guest terminal get %d", resp.StatusCode)
	}
	resp.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws/terminal/" + tm.ID
	_, _, err := websocket.Dial(ctx, url, nil)
	if err == nil {
		t.Fatal("guest opened a terminal socket")
	}
}

func startTestTimeout(t *testing.T, d time.Duration) (*Server, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(Options{DataDir: dir, Addr: "127.0.0.1:0", SSHDialTimeout: d})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return s, hs, s.OwnerToken()
}

func dialTerminal(t *testing.T, hsURL, id, tok string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	url := "ws" + strings.TrimPrefix(hsURL, "http") + "/ws/terminal/" + id + "?token=" + tok
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func waitTerminalText(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	var buf []byte
	var last uint64
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		msg := wsReadUntil(t, conn, func(m map[string]any) bool {
			return m["type"] == "replay" || m["type"] == "pty" || m["type"] == "hello" || m["type"] == "presence"
		})
		if msg["type"] == "replay" || msg["type"] == "pty" {
			buf, last = applyCatchUp(buf, last, msg)
		}
		if strings.Contains(string(buf), want) {
			return string(buf)
		}
	}
	t.Fatalf("missing %q in %q", want, buf)
	return ""
}

func userSubject(t *testing.T, hs *httptest.Server, owner, name string) string {
	t.Helper()
	var users []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/users", owner, nil), &users)
	for _, u := range users {
		if u["name"] == name {
			return "user:" + u["id"].(string)
		}
	}
	t.Fatalf("user %s not found", name)
	return ""
}

func splitAddr(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, ok := strings.Cut(addr, ":")
	if !ok {
		t.Fatal(addr)
	}
	port := 0
	for _, c := range portStr {
		port = port*10 + int(c-'0')
	}
	return host, port
}
