package room

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadIsStableRotateIsNot(t *testing.T) {
	t.Setenv("TANDEM_ROOMS_DIR", t.TempDir())
	a, err := Load("standup")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load("standup")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("second Load made a new room")
	}
	if len(a.Claim) < MinClaimLen || len(ID(a.Claim)) != 22 {
		t.Fatalf("claim %d chars, id %q", len(a.Claim), ID(a.Claim))
	}
	st, _ := os.Stat(filepath.Join(os.Getenv("TANDEM_ROOMS_DIR"), "standup.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("room file mode %v", st.Mode().Perm())
	}
	c, err := Rotate("standup")
	if err != nil {
		t.Fatal(err)
	}
	if c.Claim == a.Claim || c.Key == a.Key {
		t.Fatal("rotate kept old secrets")
	}
	if _, err := Load("../escape"); err == nil {
		t.Fatal("path traversal name accepted")
	}
}
