package serve

import (
	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/model"
)

// Caps is the host-session chrome permission set for one role and policy.
// The web client mirrors this matrix in TandemLib.sessionCaps.
//
// Persistent terminals and SSH machines use the same role, with a
// stricter execute rule: Viewer+ may read terminal output; only Admin
// may start, stop, type into, or resize a terminal, and only Admin may
// configure an SSH machine target. Editor open-policy submit does not
// grant a shell.
type Caps struct {
	Read           bool `json:"read"`
	Reader         bool `json:"reader"`
	Call           bool `json:"call"`
	Compose        bool `json:"compose"`
	RequestControl bool `json:"requestControl"`
	HoldControl    bool `json:"holdControl"`
	PassControl    bool `json:"passControl"`
	GuardOverride  bool `json:"guardOverride"`
	Submit         bool `json:"submit"`
	Keys           bool `json:"keys"`
	TerminalRead   bool `json:"terminalRead"`
	TerminalInput  bool `json:"terminalInput"`
	TerminalResize bool `json:"terminalResize"`
	TerminalStart  bool `json:"terminalStart"`
	TerminalStop   bool `json:"terminalStop"`
	MachineConfig  bool `json:"machineConfig"`
	ChatRead       bool `json:"chatRead"`
	ChatPost       bool `json:"chatPost"`
	ChatMode       bool `json:"chatMode"`
	ChatSend       bool `json:"chatSend"`
}

// CapsFor returns the chrome actions role may take under policy.
//
// Viewer: read the session, reader mode, join a call, view control and
// guard status, and read chat. Participant/Editor: compose, request and
// hold control, and post chat. Stakeholder submit stays with Admin;
// open policy also lets Editor run in agent mode. Chat mode keeps
// execute with Admin. Only Admin toggles chat mode, promotes a chat
// line to the agent, passes control, or overrides a prompt-guard halt.
func CapsFor(role, policy string) Caps {
	if policy == "" {
		policy = model.PolicyStakeholder
	}
	read := access.Allows(role, model.TickRead, policy)
	compose := access.Allows(role, model.TickCompose, policy)
	submit := access.Allows(role, model.TickSubmit, policy)
	admin := access.Allows(role, model.TickAdmin, policy)
	return Caps{
		Read:           read,
		Reader:         read,
		Call:           read,
		Compose:        compose,
		RequestControl: compose && !admin,
		HoldControl:    compose,
		PassControl:    admin,
		GuardOverride:  admin,
		Submit:         submit,
		Keys:           submit,
		TerminalRead:   read,
		TerminalInput:  admin,
		TerminalResize: admin,
		TerminalStart:  admin,
		TerminalStop:   admin,
		MachineConfig:  admin,
		ChatRead:       read,
		ChatPost:       compose,
		ChatMode:       admin,
		ChatSend:       admin,
	}
}

func capsOf(st model.State, p access.Principal, placeID string) Caps {
	return CapsFor(access.EffectiveRole(st, p, placeID, ""), policyOf(st, placeID))
}
