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
// A granted submit never touches the PTY here: the broker calls
// OnControlSubmit and the host daemon performs the submit through its own
// signing chokepoint. Control covers submitting the visible prompt only;
// raw keys, interrupts, and agent permission prompts stay host-only.

// maxControlTabs caps announced tabs so hello spam can't grow host memory.
const maxControlTabs = 16

type controlTab struct{ id, author string }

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

// DropGuest forgets every tab announced under name (called on presence
// leave). If one of them held control, control returns to the host and
// DropGuest reports true.
func (b *Broker) DropGuest(name string) bool {
	b.ctl.mu.Lock()
	kept := b.ctl.tabs[:0]
	revoked := false
	for _, t := range b.ctl.tabs {
		if t.author == name {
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
	msg := map[string]any{"type": "control", "id": id, "author": name}
	if b.Desktop {
		b.ctl.mu.Lock()
		msg["desktop"] = b.ctl.hostTab
		b.ctl.mu.Unlock()
	}
	_ = b.link.WriteControl(msg)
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
func (b *Broker) hello(id, author string, host bool) bool {
	if author == "" || len(author) > 64 || !validTabID(id) {
		return false
	}
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	for _, t := range b.ctl.tabs {
		if t.id == id {
			return t.author == author
		}
	}
	if len(b.ctl.tabs) >= maxControlTabs {
		return false
	}
	b.ctl.tabs = append(b.ctl.tabs, controlTab{id, author})
	if host {
		b.ctl.hostTab = id
	}
	return true
}

// tabOf returns the registered tab for a secret (its hello preimage).
// Only the owning tab knows the secret, and guest frames reach the host
// alone, so this authenticates the sender of a guest message.
func (b *Broker) tabOf(secret string) (controlTab, bool) {
	if secret == "" || len(secret) > 128 {
		return controlTab{}, false
	}
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	for _, t := range b.ctl.tabs {
		if t.id == id {
			return t, true
		}
	}
	return controlTab{}, false
}

// controlSubmit reports whether secret opens the current holder's
// commitment, and returns the holder's name.
func (b *Broker) controlSubmit(secret string) (string, bool) {
	if secret == "" || len(secret) > 128 {
		return "", false
	}
	sum := sha256.Sum256([]byte(secret))
	b.ctl.mu.Lock()
	defer b.ctl.mu.Unlock()
	if b.ctl.holder == "" || hex.EncodeToString(sum[:]) != b.ctl.holder {
		return "", false
	}
	return b.holderNameLocked(), true
}
