package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mherzog4/tandem/internal/model"
)

func TestOpenCreatesPrivateDirAndOwner(t *testing.T) {
	dir := t.TempDir()
	s, tok, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" {
		t.Fatal("expected owner token on first open")
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("data dir perm = %o, want 0700", st.Mode().Perm())
	}
	info, err := os.Stat(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state perm = %o, want 0600", info.Mode().Perm())
	}
	snap := s.Snapshot()
	if snap.OwnerID == "" || len(snap.Places) != 1 || snap.Places[0].Kind != model.KindGlobal {
		t.Fatalf("bootstrap state = %+v", snap)
	}
	if HashToken(tok) != snap.Users[0].TokenHash {
		t.Fatal("owner token hash mismatch")
	}

	s.Close()
	s2, tok2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if tok2 != "" {
		t.Fatal("second open must not mint a new owner token")
	}
	if s2.Snapshot().OwnerID != snap.OwnerID {
		t.Fatal("owner id changed across reopen")
	}
}

func TestPlacesPersistAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	s, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gid := s.Snapshot().Places[0].ID
	if err := s.Update(func(st *model.State) error {
		st.Places = append(st.Places, model.Place{ID: "ws1", ParentID: gid, Kind: model.KindWorkspace, Name: "app"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	found := false
	for _, p := range s2.Snapshot().Places {
		if p.ID == "ws1" && p.Name == "app" {
			found = true
		}
	}
	if !found {
		t.Fatal("workspace did not persist")
	}
}

func TestRecoverMarksRunningSessionsExited(t *testing.T) {
	dir := t.TempDir()
	s, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(st *model.State) error {
		st.Sessions = append(st.Sessions, model.Session{ID: "s1", Status: "running"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Snapshot().Sessions[0].Status != "exited" {
		t.Fatalf("status = %s, want exited", s2.Snapshot().Sessions[0].Status)
	}
}

func TestUpdateRollsBackRejectedChange(t *testing.T) {
	dir := t.TempDir()
	s, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gid := s.Snapshot().Places[0].ID
	err = s.Update(func(st *model.State) error {
		st.Places[0].Name = "mutated"
		return os.ErrInvalid
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if s.Snapshot().Places[0].Name == "mutated" {
		t.Fatal("rejected update leaked into live state")
	}
	_ = gid
}

func TestSecondOpenFailsWhileLocked(t *testing.T) {
	dir := t.TempDir()
	s, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := Open(dir); err == nil {
		t.Fatal("second open should fail while the first holds the lock")
	}
}
