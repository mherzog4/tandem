package plugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinActivityLog(t *testing.T) {
	a := NewActivityLog()
	m := NewManager(nil, a)
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Hook("session-started", map[string]any{"id": "s1"})
	html, err := m.PanelHTML("tandem.activity", "activity")
	if err != nil {
		t.Fatal(err)
	}
	if html == "" || html == "<pre></pre>" {
		t.Fatalf("panel %q", html)
	}
	got, err := m.CallTool("tandem.activity", "tail", nil)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := got.(string); s == "" {
		t.Fatalf("tail = %#v", got)
	}
}

func TestInstallExamplePreservesEdits(t *testing.T) {
	dir := t.TempDir()
	if err := InstallExample(dir); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(dir, "activity-log", "run")
	if err := os.WriteFile(run, []byte("#!/bin/sh\necho custom\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := InstallExample(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(run)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "#!/bin/sh\necho custom\n" {
		t.Fatalf("restart overwrote plugin: %q", b)
	}
}

func TestProcessPluginLoadHookReload(t *testing.T) {
	dir := t.TempDir()
	if err := InstallExample(dir); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{dir})
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	found := false
	for _, info := range m.List() {
		if info.Name == "activity-log" && info.Enabled && info.Error == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plugins = %+v", m.List())
	}
	m.Hook("session-started", map[string]any{"id": "abc"})
	html, err := m.PanelHTML("activity-log", "activity")
	if err != nil {
		t.Fatal(err)
	}
	if html == "" {
		t.Fatal("empty panel")
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PanelHTML("activity-log", "activity"); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPPlugin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg map[string]any
		_ = json.NewDecoder(r.Body).Decode(&msg)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "html": "<b>http</b>", "data": "pong"})
	}))
	defer srv.Close()
	dir := t.TempDir()
	pdir := filepath.Join(dir, "httpplug")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	man := Manifest{Name: "httpplug", Runtime: "http", Entry: srv.URL, Version: "1"}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(pdir, "plugin.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{dir})
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	html, err := m.PanelHTML("httpplug", "x")
	if err != nil {
		t.Fatal(err)
	}
	if html != "<b>http</b>" {
		t.Fatalf("html = %q", html)
	}
}

func TestRequiredPluginCannotDisable(t *testing.T) {
	dir := t.TempDir()
	pdir := filepath.Join(dir, "core")
	_ = os.MkdirAll(pdir, 0o700)
	man := Manifest{Name: "core", Runtime: "http", Entry: "http://127.0.0.1:1", Version: "1.0.0", Required: true}
	b, _ := json.Marshal(man)
	_ = os.WriteFile(filepath.Join(pdir, "plugin.json"), b, 0o600)
	m := NewManager([]string{dir})
	_ = m.Reload()
	defer m.Close()
	if err := m.Disable("core"); err == nil {
		t.Fatal("required plugin should refuse disable")
	}
}

func TestDisableAndEnable(t *testing.T) {
	a := NewActivityLog()
	m := NewManager(nil, a)
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Disable("tandem.activity"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PanelHTML("tandem.activity", "activity"); err == nil {
		t.Fatal("disabled plugin should not serve panels")
	}
	if err := m.Enable("tandem.activity"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PanelHTML("tandem.activity", "activity"); err != nil {
		t.Fatal(err)
	}
}
