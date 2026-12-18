// Package room gives a host a stable session link, like a standing call
// link you can paste into Slack or a calendar invite.
//
// A room is two secrets saved on the host machine (0600):
//   - claim: proves to the relay that this host owns the room. The relay
//     derives the public room ID as ID(claim), so it can check ownership
//     without storing anything, and a guest who knows only the ID (it is
//     in the link) cannot host the room.
//   - key: the AES-256 session key. It rides the link's # fragment, so
//     the relay still never learns it.
//
// Trade-off vs. per-session links: anyone who ever had the room link can
// read every later session in that room. Use --approve or --allow on
// rooms, and Rotate when someone should lose access.
package room

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/mherzog4/tandem/internal/e2e"
)

// Room is one saved room.
type Room struct {
	Claim string `json:"claim"`
	Key   string `json:"key"` // e2e.EncodeKey form
}

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// MinClaimLen is the shortest claim the relay accepts (a 32-byte secret
// in base64url is 43 chars).
const MinClaimLen = 43

// ID is the public room ID for a claim: the same length and alphabet as
// a random session ID, so rooms and sessions share one namespace.
func ID(claim string) string {
	sum := sha256.Sum256([]byte(claim))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// Dir is where rooms live: $TANDEM_ROOMS_DIR, else ~/.tandem/rooms.
func Dir() (string, error) {
	if d := os.Getenv("TANDEM_ROOMS_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".tandem", "rooms"), nil
}

func path(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", errors.New("room name must be 1-64 letters, digits, - or _")
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".json"), nil
}

// Load returns the named room, creating it on first use.
func Load(name string) (Room, error) {
	p, err := path(name)
	if err != nil {
		return Room{}, err
	}
	if b, err := os.ReadFile(p); err == nil {
		var r Room
		if err := json.Unmarshal(b, &r); err != nil || len(r.Claim) < MinClaimLen {
			return Room{}, errors.New("room file " + p + " is corrupt; delete it to make a new room")
		}
		if _, err := e2e.DecodeKey(r.Key); err != nil {
			return Room{}, errors.New("room file " + p + " has a bad key; delete it to make a new room")
		}
		return r, nil
	} else if !os.IsNotExist(err) {
		return Room{}, err
	}
	return create(p)
}

// Rotate replaces the named room's secrets, so every old link stops
// working (new ID and new key).
func Rotate(name string) (Room, error) {
	p, err := path(name)
	if err != nil {
		return Room{}, err
	}
	return create(p)
}

func create(p string) (Room, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return Room{}, err
	}
	r := Room{Claim: base64.RawURLEncoding.EncodeToString(secret), Key: e2e.EncodeKey(e2e.NewKey())}
	b, _ := json.Marshal(r)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return Room{}, err
	}
	// Write-then-rename so a crash never leaves a half-written room.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return Room{}, err
	}
	return r, os.Rename(tmp, p)
}
