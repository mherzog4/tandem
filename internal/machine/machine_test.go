package machine

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func writeIdentity(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateAcceptsHostUserAndIdentity(t *testing.T) {
	id := writeIdentity(t)
	kh := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(kh, []byte("# empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Parse(`{"host":"build.example","user":"deploy","identityFile":"` + id + `","knownHosts":"` + kh + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Port != 22 || got.Host != "build.example" || got.IdentityFile != id {
		t.Fatalf("parsed %+v", got)
	}
}

func TestValidateRejectsUnsafeFields(t *testing.T) {
	cases := []string{
		`{"host":"","user":"deploy"}`,
		`{"host":"-oProxyCommand=id","user":"deploy"}`,
		`{"host":"evil;id","user":"deploy"}`,
		`{"host":"ok.example","user":"-root"}`,
		`{"host":"ok.example","user":"dep loy"}`,
		`{"host":"ok.example","user":"deploy","port":70000}`,
		`{"host":"ok.example","user":"deploy","identityFile":"relative"}`,
		`{"host":"ok.example","user":"deploy","identityFile":"-i"}`,
		`{"host":"ok.example","user":"deploy","cwd":"/tmp/../etc"}`,
		`{"host":"ok.example","user":"deploy","cwd":"-rf"}`,
	}
	for _, c := range cases {
		if _, err := Parse(c); err == nil {
			t.Errorf("accepted %s", c)
		}
	}
}

func TestValidateResolvesIdentitySymlinkAndRejectsNonKey(t *testing.T) {
	dir := t.TempDir()
	real := writeIdentity(t)
	link := filepath.Join(dir, "id_link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := Parse(`{"host":"ok.example","user":"deploy","identityFile":"` + link + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	if got.IdentityFile != resolved {
		t.Fatalf("identity %q, want resolved %q", got.IdentityFile, resolved)
	}

	bad := filepath.Join(dir, "not-a-key")
	if err := os.WriteFile(bad, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	escape := filepath.Join(dir, "escape")
	if err := os.Symlink(bad, escape); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(`{"host":"ok.example","user":"deploy","identityFile":"` + escape + `"}`); err == nil {
		t.Fatal("accepted a symlink to a non-key file")
	}
}

func TestRedactHidesPaths(t *testing.T) {
	id := writeIdentity(t)
	raw := `{"host":"ok.example","user":"deploy","identityFile":"` + id + `","knownHosts":"` + id + `"}`
	red := RedactContent(raw)
	if strings.Contains(red, id) || strings.Contains(red, "identityFile") || strings.Contains(red, "knownHosts") {
		t.Fatalf("redacted content leaked a path: %s", red)
	}
	if !strings.Contains(red, "ok.example") {
		t.Fatalf("redacted content lost host: %s", red)
	}
}
