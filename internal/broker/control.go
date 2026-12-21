package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// Control handoff: the host can grant one guest the power to submit the
// shared Composer prompt (Tuple's "pass control", scoped to the prompt).
//
// Display names are claimed, not verified, so control binds to a browser
// tab, not a name: each tab makes a random secret and announces only its
// SHA-256 ("hello"). The host grants a hash; every guest learns the hash,
// but only the owning tab can present the preimage with "submit". The
// relay forwards guest frames to the host only, so no guest ever sees
// another's secret.
//
// Granted input never touches the PTY here: the broker calls the
// OnControl* hooks and the host daemon writes through its own signing
// chokepoint, after the prompt guard.
//
// Each tab is also bound to the relay connection that announced it (one
// tab per connection, the page's only WebSocket): a guest can't crowd the
// control list with hellos, use a secret from another connection, or
// unregister someone else's tab by leaving under the same name. On a relay
// that doesn't tag frames, conn is "" and tabs fall back to names.

// maxControlTabs caps announced tabs so hello spam can't grow host memory
// on an untagged relay; with tagging, MaxParticipants bounds it first.
const maxControlTabs = 16

type controlTab struct{ id, author, conn string }

type control struct {
	mu      sync.Mutex
	tabs    []controlTab // announce order; the host cycles through it
	holder  string       // id of the tab with control; "" = host only
	hostTab string       // id of the host's own browser tab, if open
}

// ControlHolder returns the display name of the guest holding control,
// or "" when only the host can submit.
func (b *Broker) ControlHolder() string {
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	return b.holderNameLocked()
}

func (b *Broker) holderNameLocked() string {
	for _, t := range b.ctl.tabs {
		if t.id == b.ctl.holder {
			return t.author
		}
	}
	return ""
}

// CycleControl passes control to the next announced guest tab, and from
// the last tab back to the host. It returns the new holder's name ("" =
// host) and broadcasts the change.
func (b *Broker) CycleControl() string {
	b.ctl.mu.Lock()
	next := ""
	if len(b.ctl.tabs) > 0 {
		i := -1
		for j, t := range b.ctl.tabs {
			if t.id == b.ctl.holder {
				i = j
			}
		}
		if i+1 < len(b.ctl.tabs) {
			next = b.ctl.tabs[i+1].id
		}
	}
	b.ctl.holder = next
	name := b.holderNameLocked()
	b.ctl.mu.Unlock()
	b.sendControl()
	return name
}

// TakeControl returns control to the host.
func (b *Broker) TakeControl() {
	b.ctl.mu.Lock()
	b.ctl.holder = ""
	b.ctl.mu.Unlock()
	b.sendControl()
}

// ControlID is the granted tab commitment, or "" when the host holds control.
func (b *Broker) ControlID() string {
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	return b.ctl.holder
}

// SyncControl publishes a host-server control grant. If id names a
// registered relay tab, that tab becomes the holder; otherwise the
// broker holder is cleared so a relay guest cannot submit, while guests
// still see who holds control on the host page.
func (b *Broker) SyncControl(id, author, desktop string) {
	b.ctl.mu.Lock()
	b.ctl.holder = ""
	for _, t := range b.ctl.tabs {
		if t.id == id {
			b.ctl.holder = id
			if author == "" {
				author = t.author
			}
			break
		}
	}
	if desktop == "" && b.Desktop {
		desktop = b.ctl.hostTab
	}
	b.ctl.mu.Unlock()
	msg := map[string]any{"type": "control", "id": id, "author": author}
	if desktop != "" {
		msg["desktop"] = desktop
	}
	_ = b.link.WriteControl(msg)
}

// Leave forgets the tab of the connection that left (presence leave), or
// on an untagged relay (conn "") every tab announced under name. If one
// of them held control, control returns to the host and Leave reports
// true.
func (b *Broker) Leave(name, conn string) bool {
	b.ctl.mu.Lock()
	kept := b.ctl.tabs[:0]
	revoked := false
	for _, t := range b.ctl.tabs {
		if (conn != "" && t.conn == conn) || (conn == "" && t.author == name) {
			revoked = revoked || t.id == b.ctl.holder
			if t.id == b.ctl.hostTab {
				b.ctl.hostTab = ""
			}
			continue
		}
		kept = append(kept, t)
	}
	b.ctl.tabs = kept
	if revoked {
		b.ctl.holder = ""
	}
	b.ctl.mu.Unlock()
	if revoked {
		b.sendControl()
	}
	return revoked
}

func (b *Broker) sendControl() {
	b.ctl.mu.Lock()
	id, name := b.ctl.holder, b.holderNameLocked()
	b.ctl.mu.Unlock()
	b.sendControlAs(id, name)
}

func (b *Broker) sendControlAs(id, name string) {
	msg := map[string]any{"type": "control", "id": id, "author": name}
	if b.Desktop {
		b.ctl.mu.Lock()
		msg["desktop"] = b.ctl.hostTab
		b.ctl.mu.Unlock()
	}
	_ = b.link.WriteControl(msg)
	if b.OnControl != nil {
		b.OnControl(id, name)
	}
}

func validTabID(id string) bool {
	if len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// hello registers a tab's commitment. First wins: commitments are public
// once granted, so a later hello for a known ID must not rename it.
// A connection announces one tab: a second hello with another ID from
// the same connection is refused.
func (b *Broker) hello(id, author string, host bool, conn string) bool {
	if author == "" || len(author) > 64 || !validTabID(id) {
		return false
	}
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	for _, t := range b.ctl.tabs {
		if t.id == id {
			return t.author == author && t.conn == conn
		}
		if conn != "" && t.conn == conn {
			return false
		}
	}
	if len(b.ctl.tabs) >= maxControlTabs {
		return false
	}
	b.ctl.tabs = append(b.ctl.tabs, controlTab{id, author, conn})
	if host {
		b.ctl.hostTab = id
	}
	return true
}

// tabOf returns the registered tab for a secret (its hello preimage),
// sent from the connection that announced it. Only the owning tab knows
// the secret, and guest frames reach the host alone, so this
// authenticates the sender of a guest message.
func (b *Broker) tabOf(secret, from string) (controlTab, bool) {
	if secret == "" || len(secret) > 128 {
		return controlTab{}, false
	}
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	for _, t := range b.ctl.tabs {
		if t.id == id && t.conn == from {
			return t, true
		}
	}
	return controlTab{}, false
}

// controlSubmit reports whether secret opens the current holder's
// commitment and arrives on the holder's connection, and returns the
// holder's name.
func (b *Broker) controlSubmit(secret, from string) (string, bool) {
	t, ok := b.tabOf(secret, from)
	if !ok {
		return "", false
	}
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	if b.ctl.holder == "" || t.id != b.ctl.holder {
		return "", false
	}
	return t.author, true
}
