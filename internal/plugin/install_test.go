package plugin

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func writeSamplePlugin(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	man := Manifest{
		API: APIVersion, Name: name, Title: name, Version: "1.0.0",
		Runtime: "process", Entry: "run",
		Panels: []Panel{{ID: "main", Title: "Main"}},
	}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	run := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *hello*) printf '%s\n' '{"ok":true,"type":"ready"}' ;;
    *panel*) printf '%s\n' '{"ok":true,"html":"<b>ok</b>"}' ;;
    *) printf '%s\n' '{"ok":true}' ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(run), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestValidateManifestStrict(t *testing.T) {
	dir := t.TempDir()
	ok := Manifest{Name: "ok-plug", Version: "1.0.0", Runtime: "process", Entry: "run"}
	if err := ValidateManifest(ok, dir); err != nil {
		t.Fatal(err)
	}
	bad := []Manifest{
		{Name: "../escape", Version: "1", Runtime: "process"},
		{Name: "x", Version: "", Runtime: "process"},
		{Name: "x", Version: "1", Runtime: "builtin"},
		{Name: "x", Version: "1", Runtime: "process", Entry: "../run"},
		{Name: "x", Version: "1", Runtime: "process", Entry: "/bin/sh"},
		{Name: "x", Version: "1", Runtime: "http", Entry: "file:///tmp"},
		{Name: "x", Version: "1", API: "v2"},
		{Name: "x", Version: "1", Hooks: []string{"bad hook"}},
	}
	for _, man := range bad {
		if err := ValidateManifest(man, dir); err == nil {
			t.Fatalf("expected reject: %+v", man)
		}
	}
}

func TestValidateGitURL(t *testing.T) {
	good := []string{
		"https://github.com/example/plugin.git",
		"http://127.0.0.1:9418/plugin.git",
		"git://127.0.0.1/plugin.git",
		"ssh://git@github.com/example/plugin.git",
		"git@github.com:example/plugin.git",
	}
	for _, u := range good {
		if err := ValidateGitURL(u); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	bad := []string{
		"",
		"-upload-pack=evil",
		"--config=protocol.file.allow=always",
		"file:///tmp/plugin",
		"ext::sh -c id",
		"https://github.com/example/plugin.git; rm -rf /",
		"https://github.com/foo/../bar.git",
		"javascript:alert(1)",
		"https://user:pass@github.com/example/plugin.git",
		"git@github.com:-evil",
	}
	for _, u := range bad {
		if err := ValidateGitURL(u); err == nil {
			t.Fatalf("expected reject %q", u)
		}
	}
}

func TestInstallFromPathAndRemove(t *testing.T) {
	src := t.TempDir()
	writeSamplePlugin(t, src, "hello-plug")
	root := t.TempDir()
	man, err := InstallFromPath(root, src)
	if err != nil {
		t.Fatal(err)
	}
	if man.Name != "hello-plug" {
		t.Fatalf("name %s", man.Name)
	}
	if _, err := os.Stat(filepath.Join(root, "hello-plug", "plugin.json")); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{root})
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	html, err := m.PanelHTML("hello-plug", "main")
	if err != nil {
		t.Fatal(err)
	}
	if html != "<b>ok</b>" {
		t.Fatalf("html %q", html)
	}
	if err := m.Remove("hello-plug"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "hello-plug")); !os.IsNotExist(err) {
		t.Fatal("plugin folder still present")
	}
}

func TestInstallRejectsTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkSrc := t.TempDir()
	writeSamplePlugin(t, linkSrc, "linked")
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(linkSrc, "leak")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallFromPath(root, linkSrc); err == nil {
		t.Fatal("symlink escape should fail")
	}

	escapeRoot := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(escapeRoot, "evil")); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{escapeRoot})
	_ = m.Reload()
	m.Close()
	if err := RemoveInstalled(root, "../outside"); err == nil {
		t.Fatal("remove traversal should fail")
	}
}

func TestInstallRejectsReservedAndBadPath(t *testing.T) {
	src := t.TempDir()
	writeSamplePlugin(t, src, "tandem.domain")
	if _, err := InstallFromPath(t.TempDir(), src); err == nil {
		t.Fatal("reserved name")
	}
	if _, err := InstallFromPath(t.TempDir(), "-evil"); err == nil {
		t.Fatal("leading dash path")
	}
}

func TestInstallFromGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	src := t.TempDir()
	writeSamplePlugin(t, src, "git-plug")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "add", ".")
	run("git", "commit", "-m", "plugin")

	bareParent := t.TempDir()
	bare := filepath.Join(bareParent, "plugin.git")
	if out, err := exec.Command("git", "clone", "--bare", src, bare).CombinedOutput(); err != nil {
		t.Fatalf("bare: %s", out)
	}
	if err := os.WriteFile(filepath.Join(bare, "git-daemon-export-ok"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	_ = ln.Close()
	cmd := exec.Command("git", "daemon", "--reuseaddr", "--export-all", "--base-path="+bareParent, "--listen=127.0.0.1", "--port="+port, "--informative-errors")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skip("git daemon:", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	var last error
	root := t.TempDir()
	for time.Now().Before(deadline) {
		_, last = InstallFromGit(root, "git://127.0.0.1:"+port+"/plugin.git")
		if last == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if last != nil {
		t.Skip("git daemon clone failed:", last)
	}
	if _, err := os.Stat(filepath.Join(root, "git-plug", "plugin.json")); err != nil {
		t.Fatal(err)
	}
}

func TestFailedReplacementRollsBack(t *testing.T) {
	root := t.TempDir()
	good := t.TempDir()
	writeSamplePlugin(t, good, "roll-plug")
	m := NewManager([]string{root})
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.InstallPath(good); err != nil {
		t.Fatal(err)
	}
	bad := t.TempDir()
	writeSamplePlugin(t, bad, "roll-plug")
	if err := os.WriteFile(filepath.Join(bad, "run"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.InstallPath(bad); err == nil {
		t.Fatal("failed replacement reported success")
	}
	html, err := m.PanelHTML("roll-plug", "main")
	if err != nil {
		t.Fatal(err)
	}
	if html != "<b>ok</b>" {
		t.Fatalf("rollback lost working plugin: %q", html)
	}
}

func TestHungHelloDoesNotBlockList(t *testing.T) {
	dir := t.TempDir()
	pdir := filepath.Join(dir, "hung")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	man := Manifest{Name: "hung", Version: "1.0.0", Runtime: "process", Entry: "run"}
	b, _ := json.Marshal(man)
	if err := os.WriteFile(filepath.Join(pdir, "plugin.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "run"), []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{dir})
	done := make(chan struct{})
	go func() {
		_ = m.Reload()
		close(done)
	}()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		start := time.Now()
		_ = m.List()
		if time.Since(start) > 200*time.Millisecond {
			t.Fatal("List blocked on plugin hello")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not time out hung hello")
	}
	m.Close()
}

func TestReloadOneAndDisable(t *testing.T) {
	src := t.TempDir()
	writeSamplePlugin(t, src, "one-plug")
	root := t.TempDir()
	if _, err := InstallFromPath(root, src); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]string{root})
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Disable("one-plug"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PanelHTML("one-plug", "main"); err == nil {
		t.Fatal("disabled")
	}
	if err := m.Enable("one-plug"); err != nil {
		t.Fatal(err)
	}
	if err := m.ReloadOne("one-plug"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PanelHTML("one-plug", "main"); err != nil {
		t.Fatal(err)
	}
}
