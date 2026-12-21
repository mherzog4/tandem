package serve

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/plugin"
)

func writeHostPlugin(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	man := plugin.Manifest{API: "v1", Name: name, Title: name, Version: "1.0.0", Runtime: "http", Entry: "http://127.0.0.1:9"}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPluginInstallRBACAndLifecycle(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	src := t.TempDir()
	writeHostPlugin(t, src, "extra-plug")

	resp := api(t, hs, http.MethodPost, "/api/plugins/install", viewer, map[string]any{"path": src})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer install %d", resp.StatusCode)
	}
	resp.Body.Close()

	var info plugin.Info
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/install", tok, map[string]any{"path": src}), &info)
	if info.Name != "extra-plug" {
		t.Fatalf("install %+v", info)
	}

	resp = api(t, hs, http.MethodPost, "/api/plugins/extra-plug/disable", viewer, map[string]any{})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer disable %d", resp.StatusCode)
	}
	resp.Body.Close()

	var list []plugin.Info
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/extra-plug/disable", tok, map[string]any{}), &list)
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/extra-plug/enable", tok, map[string]any{}), &list)
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/extra-plug/reload", tok, map[string]any{}), &list)
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/extra-plug/remove", tok, map[string]any{}), &list)
	for _, p := range list {
		if p.Name == "extra-plug" {
			t.Fatal("plugin still listed after remove")
		}
	}
}

func TestPluginInstallRejectsBadGitURL(t *testing.T) {
	_, hs, tok := startTest(t, "")
	for _, u := range []string{"-evil", "file:///tmp/x", "ext::sh -c id", "https://example.com/x.git;id"} {
		resp := api(t, hs, http.MethodPost, "/api/plugins/install", tok, map[string]any{"url": u})
		if resp.StatusCode != 400 {
			t.Fatalf("%s status %d", u, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

func TestDomainBoardRBACAndWrite(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	none := redeem(t, hs, tok, gid, "viewer", "Nia")
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "subject": "user:" + userID(t, s, "Nia"), "role": "none",
	}), &map[string]any{})

	resp := api(t, hs, http.MethodGet, "/api/places/"+gid+"/domain", none, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("none read %d", resp.StatusCode)
	}
	resp.Body.Close()

	var snap map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/domain", viewer, nil), &snap)
	if snap["canWrite"] == true {
		t.Fatal("viewer must not write")
	}

	resp = api(t, hs, http.MethodPost, "/api/places/"+gid+"/domain", viewer, map[string]any{
		"op": "add", "cardType": "event", "text": "Claim Filed",
	})
	if resp.StatusCode != 403 {
		t.Fatalf("viewer write %d", resp.StatusCode)
	}
	resp.Body.Close()

	decode(t, api(t, hs, http.MethodPost, "/api/places/"+gid+"/domain", editor, map[string]any{
		"op": "add", "cardType": "event", "text": "Claim Filed",
	}), &snap)
	cards := snap["cards"].([]any)
	id := cards[0].(map[string]any)["id"].(string)
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+gid+"/domain", editor, map[string]any{
		"op": "confirm", "id": id,
	}), &snap)

	dir, err := s.workspaceDir(gid)
	if err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(dir, "DOMAIN.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "Claim Filed") {
		t.Fatalf("DOMAIN.md %s", md)
	}

	decode(t, api(t, hs, http.MethodGet, "/api/places/"+gid+"/domain", viewer, nil), &snap)
	if snap["markdown"] == "" {
		t.Fatal("viewer cannot read markdown")
	}

	panel := api(t, hs, http.MethodGet, "/api/plugins/tandem.domain/panel/board?placeId="+gid, viewer, nil)
	if panel.StatusCode != 200 {
		t.Fatalf("domain panel %d", panel.StatusCode)
	}
	panel.Body.Close()
}

func TestDomainWorkspaceConfinement(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "DOMAIN.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "DOMAIN.md"), filepath.Join(ws, "DOMAIN.md")); err != nil {
		t.Fatal(err)
	}
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+gid+"/workspace", tok, map[string]any{"path": ws}), &map[string]any{})
	resp := api(t, hs, http.MethodGet, "/api/places/"+gid+"/domain", tok, nil)
	if resp.StatusCode == 200 {
		t.Fatal("escaping DOMAIN.md symlink should fail closed")
	}
	resp.Body.Close()
	resp = api(t, hs, http.MethodPost, "/api/places/"+gid+"/domain", tok, map[string]any{
		"op": "add", "cardType": "term", "text": "Reopen Window",
	})
	if resp.StatusCode == 200 {
		t.Fatal("symlink escape write succeeded")
	}
	resp.Body.Close()
	got, _ := os.ReadFile(filepath.Join(outside, "DOMAIN.md"))
	if string(got) != "secret" {
		t.Fatalf("escaped %s", got)
	}
	_ = s
}

func TestEditorCannotRebindWorkspace(t *testing.T) {
	_, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	editor := redeem(t, hs, tok, gid, "editor", "Ed")
	resp := api(t, hs, http.MethodPost, "/api/places/"+gid+"/workspace", editor, map[string]any{"path": t.TempDir()})
	if resp.StatusCode != 403 {
		t.Fatalf("editor rebind status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWorkspaceThingGrantIsEnforced(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	admin := redeem(t, hs, tok, gid, "admin", "Ada")
	ws := t.TempDir()
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+gid+"/workspace", tok, map[string]any{"path": ws}), &map[string]any{})
	var th model.Thing
	for _, existing := range s.store.Snapshot().Things {
		if existing.PlaceID == gid && existing.Kind == model.ThingDefaults && existing.Name == "workspace" {
			th = existing
		}
	}
	if th.ID == "" {
		t.Fatal("workspace thing missing")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/grants", tok, map[string]any{
		"placeId": gid, "thingId": th.ID, "subject": "user:" + userID(t, s, "Ada"), "role": "viewer",
	}), &map[string]any{})
	resp := api(t, hs, http.MethodPost, "/api/places/"+gid+"/workspace", admin, map[string]any{"path": t.TempDir()})
	if resp.StatusCode != 403 {
		t.Fatalf("restricted workspace grant status %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestPluginErrorsHiddenFromViewer(t *testing.T) {
	s, hs, tok := startTest(t, "")
	gid := globalIDFrom(t, hs, tok)
	viewer := redeem(t, hs, tok, gid, "viewer", "Vic")
	pdir := filepath.Join(s.DataDir(), "plugins", "broken-plug")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "plugin.json"), []byte(`{"name":"broken-plug","version":"1.0.0","runtime":"process","entry":"run"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "run"), []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	decode(t, api(t, hs, http.MethodPost, "/api/plugins/reload", tok, map[string]any{}), &[]map[string]any{})
	var adminList []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/plugins", tok, nil), &adminList)
	sawErr := false
	for _, p := range adminList {
		if p["name"] == "broken-plug" {
			if err, _ := p["error"].(string); err != "" {
				sawErr = true
			}
		}
	}
	if !sawErr {
		t.Fatal("admin should see the broken plugin error")
	}
	var list []map[string]any
	decode(t, api(t, hs, http.MethodGet, "/api/plugins", viewer, nil), &list)
	for _, p := range list {
		if err, _ := p["error"].(string); err != "" {
			t.Fatalf("viewer saw plugin error %q", err)
		}
		if dir, _ := p["dir"].(string); dir != "" {
			t.Fatalf("viewer saw plugin dir %q", dir)
		}
	}
}

func TestShellDomainEditKeepsLiveProposal(t *testing.T) {
	s, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "board", "command": []string{"sh", "-c", "sleep 1"}, "cwd": t.TempDir(),
	}), &sess)
	lv := s.workers.Get(sess.ID)
	if lv == nil {
		t.Fatal("session missing")
	}
	if _, ok := lv.Board.Add("term", "Live Proposal", "Pat"); !ok {
		t.Fatal("add proposal")
	}
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+sess.PlaceID+"/domain", tok, map[string]any{
		"op": "add", "cardType": "event", "text": "Claim Filed",
	}), &map[string]any{})
	found := false
	for _, c := range lv.Board.Cards() {
		if c.Text == "Live Proposal" {
			found = true
		}
	}
	if !found {
		t.Fatalf("shell edit wiped live proposal: %+v", lv.Board.Cards())
	}
}

func TestGuestCannotDeleteConfirmedCard(t *testing.T) {
	s, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "board", "command": []string{"sh", "-c", "sleep 1"}, "cwd": t.TempDir(),
	}), &sess)
	var snap map[string]any
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+sess.PlaceID+"/domain", tok, map[string]any{
		"op": "add", "cardType": "event", "text": "Claim Filed",
	}), &snap)
	id := snap["cards"].([]any)[0].(map[string]any)["id"].(string)
	decode(t, api(t, hs, http.MethodPost, "/api/places/"+sess.PlaceID+"/domain", tok, map[string]any{
		"op": "confirm", "id": id,
	}), &snap)
	s.mu.Lock()
	h := s.hubs[sess.ID]
	s.mu.Unlock()
	if h == nil {
		t.Fatal("hub missing")
	}
	if s.allowGuestBoard(h, "guest-conn", "board-del", id) {
		t.Fatal("guest was allowed to delete a confirmed card")
	}
}
