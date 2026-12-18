package trigger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunPassesEnvAndSkipsNonExecutable(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "out")
	write := func(rel, body string, mode os.FileMode) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("a/guest-joined", "#!/bin/sh\necho \"$TANDEM_EVENT $TANDEM_GUEST_NAME\" >> "+out+"\n", 0o755)
	write("b/guest-joined", "#!/bin/sh\necho should-not-run >> "+out+"\n", 0o644)
	write("c/guest-left", "#!/bin/sh\necho wrong-event >> "+out+"\n", 0o755)

	<-Run(dir, GuestJoined, map[string]string{"GUEST_NAME": "Dana"})

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "guest-joined Dana" {
		t.Fatalf("got %q", got)
	}
}

func TestRunNoScriptsClosesImmediately(t *testing.T) {
	<-Run(t.TempDir(), SessionEnded, nil)
	<-Run("", SessionEnded, nil)
}
