// Package model holds the durable types for Tandem's Roam-style host:
// places, things, people, groups, invites, grants, and session records.
// Persistence lives in internal/store; inheritance and RBAC live in
// internal/places and internal/access.
package model

import "time"

// Place kinds form the tree: Global is the root, workspaces sit under
// it, and sessions sit under a workspace.
const (
	KindGlobal    = "global"
	KindWorkspace = "workspace"
	KindSession   = "session"
)

// Thing kinds shipped with the host. Plugins may register more.
const (
	ThingDocument     = "document"
	ThingInstructions = "instructions"
	ThingDomain       = "domain"
	ThingAgent        = "agent"
	ThingEnv          = "env"
	ThingDefaults     = "defaults"
	ThingMachine      = "machine"
)

// Terminal kinds. Local runs a host PTY; SSH runs a remote PTY.
const (
	TerminalLocal = "local"
	TerminalSSH   = "ssh"
)

// Roles, highest first. None cuts a subject out even when a parent
// place would otherwise grant access.
const (
	RoleAdmin       = "admin"
	RoleEditor      = "editor"
	RoleParticipant = "participant"
	RoleViewer      = "viewer"
	RoleNone        = "none"
)

// Ticks are the operations a role may perform on a place or thing.
const (
	TickRead    = "read"
	TickCompose = "compose"
	TickWrite   = "write"
	TickUse     = "use"
	TickSubmit  = "submit"
	TickAdmin   = "admin"
)

// Session policies. Stakeholder is Tandem's original "writes, never
// executes" mapping: Participant composes, Editor/Admin run.
const (
	PolicyStakeholder = "stakeholder"
	PolicyOpen        = "open"
)

// Session modes. Agent is the default wrap-and-run path. Chat lets
// people talk in the session; the wrapped CLI runs only when an Admin
// explicitly submits.
const (
	ModeAgent = "agent"
	ModeChat  = "chat"
)

// GuestSubject is the grant subject used for anonymous guest-link
// visitors who have not signed in.
const GuestSubject = "guest"

// Place is one node in the places tree.
type Place struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parentId,omitempty"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Private   bool      `json:"private,omitempty"`
	Policy    string    `json:"policy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Thing is one named item living in a place. Configuration kinds
// (instructions, agent, env, defaults, domain, machine) inherit down
// the tree unless a child overrides or disables them.
type Thing struct {
	ID         string    `json:"id"`
	PlaceID    string    `json:"placeId"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	Content    string    `json:"content"`
	Disabled   bool      `json:"disabled,omitempty"`
	OverrideOf string    `json:"overrideOf,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// User is a signed-in identity. TokenHash is SHA-256 of the bearer
// token; the raw token is shown once at issue time.
type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TokenHash string    `json:"tokenHash"`
	Owner     bool      `json:"owner,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Group is a named set of users. Grants can target a group.
type Group struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

// Invite lets someone join without an existing account. Redeeming it
// creates a user (they pick a name) and applies Role at PlaceID.
type Invite struct {
	ID        string     `json:"id"`
	TokenHash string     `json:"tokenHash"`
	PlaceID   string     `json:"placeId"`
	Role      string     `json:"role"`
	GroupID   string     `json:"groupId,omitempty"`
	Revoked   bool       `json:"revoked,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
}

// Grant gives a subject a role at a place or on a thing.
// Subject is "user:<id>", "group:<id>", or "guest".
type Grant struct {
	ID      string `json:"id"`
	PlaceID string `json:"placeId"`
	ThingID string `json:"thingId,omitempty"`
	Subject string `json:"subject"`
	Role    string `json:"role"`
}

// Session is the durable record of a wrapped CLI agent. The live PTY
// is in-memory; this record survives restarts so the tree still lists
// the session after the process has exited.
type Session struct {
	ID        string    `json:"id"`
	PlaceID   string    `json:"placeId"`
	Command   []string  `json:"command"`
	Cwd       string    `json:"cwd"`
	Status    string    `json:"status"` // idle, running, exited
	JoinURL   string    `json:"joinUrl,omitempty"`
	Policy    string    `json:"policy,omitempty"`
	Mode      string    `json:"mode,omitempty"` // agent (default) or chat
	ExitCode  int       `json:"exitCode,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ChatMessage is one persisted in-session chat line. Seq is strictly
// increasing per session so a reconnecting client can catch up.
type ChatMessage struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	Seq       uint64    `json:"seq"`
	Author    string    `json:"author"`
	Role      string    `json:"role"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// Terminal is the durable record of a persistent place terminal. The
// live PTY is in-memory; this record survives restarts so the tree
// still lists the terminal after the process has exited.
type Terminal struct {
	ID        string    `json:"id"`
	PlaceID   string    `json:"placeId"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"` // local or ssh
	Status    string    `json:"status"`
	Cols      uint16    `json:"cols,omitempty"`
	Rows      uint16    `json:"rows,omitempty"`
	ExitCode  int       `json:"exitCode,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// State is the whole durable snapshot written to disk.
type State struct {
	Version   int           `json:"version"`
	OwnerID   string        `json:"ownerId"`
	Places    []Place       `json:"places"`
	Things    []Thing       `json:"things"`
	Users     []User        `json:"users"`
	Groups    []Group       `json:"groups"`
	Invites   []Invite      `json:"invites"`
	Grants    []Grant       `json:"grants"`
	Sessions  []Session     `json:"sessions"`
	Terminals []Terminal    `json:"terminals,omitempty"`
	Chat      []ChatMessage `json:"chat,omitempty"`
	Disabled  []string      `json:"disabledPlugins,omitempty"`
}

// SessionMode returns mode, defaulting empty values to agent.
func SessionMode(mode string) string {
	if mode == ModeChat {
		return ModeChat
	}
	return ModeAgent
}

// ValidSessionMode reports whether mode is agent or chat.
func ValidSessionMode(mode string) bool {
	return mode == ModeAgent || mode == ModeChat
}

const StateVersion = 1

// Rank orders roles so the strongest grant wins. Unknown roles rank
// as None.
func Rank(role string) int {
	switch role {
	case RoleAdmin:
		return 4
	case RoleEditor:
		return 3
	case RoleParticipant:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// ValidRole reports whether role is one of the five named roles.
func ValidRole(role string) bool {
	switch role {
	case RoleAdmin, RoleEditor, RoleParticipant, RoleViewer, RoleNone:
		return true
	}
	return false
}

// ValidPlaceKind reports whether kind is a known place kind.
func ValidPlaceKind(kind string) bool {
	return kind == KindGlobal || kind == KindWorkspace || kind == KindSession
}

// ConfigThing reports whether a thing kind inherits down the tree.
func ConfigThing(kind string) bool {
	switch kind {
	case ThingInstructions, ThingDomain, ThingAgent, ThingEnv, ThingDefaults, ThingMachine:
		return true
	}
	return false
}
