// Package store is the host's durable local state: one JSON snapshot
// under a private data directory, written atomically. The host server
// is the only writer.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/mherzog4/tandem/internal/model"
)

const (
	stateFile = "state.json"
	ownerFile = "owner.token"
	pidFile   = "serve.pid"
	lockFile  = "serve.lock"
)

// Store holds the in-memory snapshot and serializes writes.
type Store struct {
	dir  string
	mu   sync.Mutex
	st   model.State
	lock *os.File
}

// Dir is the data directory: $TANDEM_DATA_DIR, else ~/.tandem/data.
func Dir() (string, error) {
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".tandem", "data"), nil
}

// Open loads dir, creating it (0700) and a fresh Global place plus
// owner identity on first use. ownerToken is non-empty only when the
// owner was just created; callers print it once.
func Open(dir string) (s *Store, ownerToken string, err error) {
	if dir == "" {
		dir, err = Dir()
		if err != nil {
			return nil, "", err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, "", err
	}
	s = &Store{dir: dir}
	if err := s.acquireLock(); err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, stateFile)
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		s.Close()
		return nil, "", err
	}
	if err == nil {
		if err := json.Unmarshal(b, &s.st); err != nil {
			s.Close()
			return nil, "", errors.New("state file is corrupt: " + path)
		}
		if s.st.Version == 0 {
			s.st.Version = model.StateVersion
		}
		s.recoverSessions()
		s.recoverTerminals()
		return s, "", nil
	}
	tok, err := s.bootstrap()
	if err != nil {
		s.Close()
		return nil, "", err
	}
	return s, tok, nil
}

func (s *Store) acquireLock() error {
	f, err := os.OpenFile(filepath.Join(s.dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return errors.New("data directory is already in use by another tandem serve")
	}
	s.lock = f
	return nil
}

// Close releases the data-directory lock.
func (s *Store) Close() {
	if s == nil || s.lock == nil {
		return
	}
	_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
	_ = s.lock.Close()
	s.lock = nil
}

func (s *Store) bootstrap() (string, error) {
	now := time.Now().UTC()
	gid := NewID()
	ownerID := NewID()
	tok, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	s.st = model.State{
		Version: model.StateVersion,
		OwnerID: ownerID,
		Places: []model.Place{{
			ID: gid, Kind: model.KindGlobal, Name: "Global",
			Policy: model.PolicyStakeholder, CreatedAt: now,
		}},
		Users: []model.User{{
			ID: ownerID, Name: "owner", TokenHash: hash, Owner: true, CreatedAt: now,
		}},
		Grants: []model.Grant{{
			ID: NewID(), PlaceID: gid, Subject: "user:" + ownerID, Role: model.RoleAdmin,
		}},
	}
	if err := s.persistLocked(); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(s.dir, ownerFile), []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// recoverSessions marks previously-running sessions exited: a live PTY
// cannot survive a host restart in this slice.
func (s *Store) recoverSessions() {
	changed := false
	now := time.Now().UTC()
	for i := range s.st.Sessions {
		if s.st.Sessions[i].Status == "running" {
			s.st.Sessions[i].Status = "exited"
			s.st.Sessions[i].UpdatedAt = now
			changed = true
		}
	}
	if changed {
		_ = s.persistLocked()
	}
}

// recoverTerminals marks previously-running terminals exited: a live
// PTY cannot survive a host restart.
func (s *Store) recoverTerminals() {
	changed := false
	now := time.Now().UTC()
	for i := range s.st.Terminals {
		if s.st.Terminals[i].Status == "running" {
			s.st.Terminals[i].Status = "exited"
			s.st.Terminals[i].UpdatedAt = now
			changed = true
		}
	}
	if changed {
		_ = s.persistLocked()
	}
}

// DirPath returns the data directory.
func (s *Store) DirPath() string { return s.dir }

// Snapshot returns a deep copy of the current state.
func (s *Store) Snapshot() model.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.st)
}

// Update runs fn against a clone of the live state. The clone is
// published only after fn succeeds and the snapshot is persisted, so a
// rejected change cannot leak into later reads or writes.
func (s *Store) Update(fn func(*model.State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneState(s.st)
	if err := fn(&next); err != nil {
		return err
	}
	prev := s.st
	s.st = next
	if err := s.persistLocked(); err != nil {
		s.st = prev
		return err
	}
	return nil
}

func (s *Store) persistLocked() error {
	b, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, stateFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WritePID records the serve process id for status/stop.
func (s *Store) WritePID(pid int) error {
	return os.WriteFile(filepath.Join(s.dir, pidFile), []byte(itoa(pid)+"\n"), 0o600)
}

// ReadPID returns the recorded serve pid, or 0 if none.
func ReadPID(dir string) int {
	b, err := os.ReadFile(filepath.Join(dir, pidFile))
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// ClearPID removes the pid file.
func (s *Store) ClearPID() {
	_ = os.Remove(filepath.Join(s.dir, pidFile))
}

// OwnerTokenFile reads the saved owner token, if present.
func OwnerTokenFile(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, ownerFile))
	if err != nil {
		return ""
	}
	return string(bytesTrim(b))
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// NewID returns a 128-bit URL-safe identifier.
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// NewToken returns a raw bearer token and its SHA-256 hex hash.
func NewToken() (raw, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashToken(raw), nil
}

// HashToken hashes a bearer token for storage and lookup.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func cloneState(st model.State) model.State {
	out := st
	out.Places = append([]model.Place(nil), st.Places...)
	out.Things = append([]model.Thing(nil), st.Things...)
	out.Users = append([]model.User(nil), st.Users...)
	out.Groups = make([]model.Group, len(st.Groups))
	for i, g := range st.Groups {
		out.Groups[i] = g
		out.Groups[i].Members = append([]string(nil), g.Members...)
	}
	out.Invites = append([]model.Invite(nil), st.Invites...)
	out.Grants = append([]model.Grant(nil), st.Grants...)
	out.Sessions = make([]model.Session, len(st.Sessions))
	for i, sess := range st.Sessions {
		out.Sessions[i] = sess
		out.Sessions[i].Command = append([]string(nil), sess.Command...)
	}
	out.Terminals = append([]model.Terminal(nil), st.Terminals...)
	out.Chat = append([]model.ChatMessage(nil), st.Chat...)
	out.Disabled = append([]string(nil), st.Disabled...)
	return out
}
