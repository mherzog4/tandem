package serve

import (
	"testing"

	"github.com/mherzog4/tandem/internal/model"
)

func TestSessionCapsMatrix(t *testing.T) {
	type row struct {
		role, policy string
		want         Caps
	}
	stake := func(c Caps) Caps { return c }
	cases := []row{
		{model.RoleNone, model.PolicyStakeholder, Caps{}},
		{model.RoleViewer, model.PolicyStakeholder, stake(Caps{Read: true, Reader: true, Call: true, TerminalRead: true, ChatRead: true})},
		{model.RoleParticipant, model.PolicyStakeholder, Caps{
			Read: true, Reader: true, Call: true, Compose: true,
			RequestControl: true, HoldControl: true, TerminalRead: true,
			ChatRead: true, ChatPost: true,
		}},
		{model.RoleEditor, model.PolicyStakeholder, Caps{
			Read: true, Reader: true, Call: true, Compose: true,
			RequestControl: true, HoldControl: true, TerminalRead: true,
			ChatRead: true, ChatPost: true,
		}},
		{model.RoleEditor, model.PolicyOpen, Caps{
			Read: true, Reader: true, Call: true, Compose: true,
			RequestControl: true, HoldControl: true, Submit: true, Keys: true,
			TerminalRead: true, ChatRead: true, ChatPost: true,
		}},
		{model.RoleAdmin, model.PolicyStakeholder, Caps{
			Read: true, Reader: true, Call: true, Compose: true,
			HoldControl: true, PassControl: true, GuardOverride: true,
			Submit: true, Keys: true,
			TerminalRead: true, TerminalInput: true, TerminalResize: true,
			TerminalStart: true, TerminalStop: true, MachineConfig: true,
			ChatRead: true, ChatPost: true, ChatMode: true, ChatSend: true,
		}},
	}
	for _, c := range cases {
		got := CapsFor(c.role, c.policy)
		if got != c.want {
			t.Errorf("CapsFor(%s,%s)=%+v want %+v", c.role, c.policy, got, c.want)
		}
	}
}
