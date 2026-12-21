package access

import (
	"testing"
	"time"

	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/store"
)

func rbacState() (model.State, model.User, model.User) {
	now := time.Now().UTC()
	owner := model.User{ID: "owner", Name: "owner", Owner: true, TokenHash: "o"}
	alice := model.User{ID: "alice", Name: "alice", TokenHash: "a"}
	st := model.State{
		OwnerID: owner.ID,
		Places: []model.Place{
			{ID: "g", Kind: model.KindGlobal, Name: "Global", Policy: model.PolicyStakeholder},
			{ID: "w", ParentID: "g", Kind: model.KindWorkspace, Name: "app", Policy: model.PolicyStakeholder},
			{ID: "s", ParentID: "w", Kind: model.KindSession, Name: "pair", Policy: model.PolicyStakeholder},
			{ID: "p", ParentID: "w", Kind: model.KindSession, Name: "secret", Private: true, Policy: model.PolicyStakeholder},
		},
		Users:  []model.User{owner, alice},
		Groups: []model.Group{{ID: "eng", Name: "engineers", Members: []string{"alice"}}},
		Grants: []model.Grant{
			{ID: "g1", PlaceID: "g", Subject: "user:owner", Role: model.RoleAdmin},
			{ID: "g2", PlaceID: "g", Subject: "group:eng", Role: model.RoleViewer},
			{ID: "g3", PlaceID: "w", Subject: "user:alice", Role: model.RoleParticipant},
			{ID: "g4", PlaceID: "s", Subject: model.GuestSubject, Role: model.RoleParticipant},
		},
		Invites: []model.Invite{},
	}
	_ = now
	return st, owner, alice
}

func TestOwnerIsAdminEverywhere(t *testing.T) {
	st, owner, _ := rbacState()
	p := Principal{User: owner, Subject: "user:owner"}
	if EffectiveRole(st, p, "p", "") != model.RoleAdmin {
		t.Fatal("owner should be admin on a private place")
	}
}

func TestInheritedRoleAndOverride(t *testing.T) {
	st, _, alice := rbacState()
	p := Principal{User: alice, Subject: "user:alice"}
	if got := EffectiveRole(st, p, "g", ""); got != model.RoleViewer {
		t.Fatalf("global = %s, want viewer (group)", got)
	}
	if got := EffectiveRole(st, p, "w", ""); got != model.RoleParticipant {
		t.Fatalf("workspace = %s, want participant (user override)", got)
	}
	if got := EffectiveRole(st, p, "s", ""); got != model.RoleParticipant {
		t.Fatalf("session = %s, want inherited participant", got)
	}
}

func TestPrivatePlaceDropsInheritance(t *testing.T) {
	st, _, alice := rbacState()
	p := Principal{User: alice, Subject: "user:alice"}
	if got := EffectiveRole(st, p, "p", ""); got != model.RoleNone {
		t.Fatalf("private session = %s, want none", got)
	}
}

func TestRoleNoneCutsAccess(t *testing.T) {
	st, _, alice := rbacState()
	st.Grants = append(st.Grants, model.Grant{ID: "n", PlaceID: "s", Subject: "user:alice", Role: model.RoleNone})
	p := Principal{User: alice, Subject: "user:alice"}
	if got := EffectiveRole(st, p, "s", ""); got != model.RoleNone {
		t.Fatalf("got %s", got)
	}
}

func TestGuestGrant(t *testing.T) {
	st, _, _ := rbacState()
	p := GuestPrincipal()
	if got := EffectiveRole(st, p, "s", ""); got != model.RoleParticipant {
		t.Fatalf("guest = %s", got)
	}
	if Can(st, p, "s", "", model.TickCompose) != true {
		t.Fatal("guest participant should compose")
	}
	if Can(st, p, "s", "", model.TickSubmit) {
		t.Fatal("stakeholder guest must not submit")
	}
	if Can(st, p, "s", "", model.TickRead) != true {
		t.Fatal("guest should read")
	}
}

func TestPermissionMatrix(t *testing.T) {
	cases := []struct {
		role, tick, policy string
		want               bool
	}{
		{model.RoleViewer, model.TickRead, model.PolicyStakeholder, true},
		{model.RoleViewer, model.TickCompose, model.PolicyStakeholder, false},
		{model.RoleViewer, model.TickSubmit, model.PolicyStakeholder, false},
		{model.RoleParticipant, model.TickCompose, model.PolicyStakeholder, true},
		{model.RoleParticipant, model.TickWrite, model.PolicyStakeholder, false},
		{model.RoleParticipant, model.TickSubmit, model.PolicyStakeholder, false},
		{model.RoleEditor, model.TickWrite, model.PolicyStakeholder, true},
		{model.RoleEditor, model.TickSubmit, model.PolicyStakeholder, false},
		{model.RoleAdmin, model.TickSubmit, model.PolicyStakeholder, true},
		{model.RoleEditor, model.TickSubmit, model.PolicyOpen, true},
		{model.RoleNone, model.TickRead, model.PolicyStakeholder, false},
		{model.RoleAdmin, model.TickAdmin, model.PolicyStakeholder, true},
		{model.RoleEditor, model.TickAdmin, model.PolicyStakeholder, false},
	}
	for _, c := range cases {
		if got := Allows(c.role, c.tick, c.policy); got != c.want {
			t.Errorf("Allows(%s,%s,%s)=%v want %v", c.role, c.tick, c.policy, got, c.want)
		}
	}
}

func TestInviteRedeemAndRevoke(t *testing.T) {
	st, _, _ := rbacState()
	inv, raw, err := CreateInvite(&st, "w", model.RoleEditor, "eng", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	user, tok, err := RedeemInvite(&st, raw, "Marcus")
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" || user.Name != "Marcus" {
		t.Fatalf("user=%+v tok=%q", user, tok)
	}
	p := Principal{User: user, Subject: "user:" + user.ID}
	if EffectiveRole(st, p, "w", "") != model.RoleEditor {
		t.Fatalf("redeemed role = %s", EffectiveRole(st, p, "w", ""))
	}
	inGroup := false
	for _, g := range st.Groups {
		if g.ID == "eng" {
			for _, m := range g.Members {
				if m == user.ID {
					inGroup = true
				}
			}
		}
	}
	if !inGroup {
		t.Fatal("invite should add the user to the group")
	}
	if err := RevokeInvite(&st, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RedeemInvite(&st, raw, "Other"); err != ErrBadInvite {
		t.Fatalf("revoked invite err = %v", err)
	}
	// Existing redeemed user keeps access.
	if EffectiveRole(st, p, "w", "") != model.RoleEditor {
		t.Fatal("revoke must not strip an already-redeemed grant")
	}
}

func TestLookupToken(t *testing.T) {
	raw, hash, err := store.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	st := model.State{Users: []model.User{{ID: "u", Name: "u", TokenHash: hash}}}
	p, err := Lookup(st, raw)
	if err != nil || p.User.ID != "u" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := Lookup(st, "nope"); err != ErrUnauthorized {
		t.Fatalf("err = %v", err)
	}
}

func TestViewerCannotWriteThings(t *testing.T) {
	st, _, alice := rbacState()
	p := Principal{User: alice, Subject: "user:alice"}
	if Can(st, p, "g", "", model.TickWrite) {
		t.Fatal("viewer on global must not write")
	}
	if !Can(st, p, "w", "", model.TickCompose) {
		t.Fatal("participant on workspace should compose")
	}
}
