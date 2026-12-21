// Package access is host-enforced identity, invites, groups, and RBAC.
// The relay never sees these tokens: it stays ciphertext transport, and
// the host decides who may read, compose, write, or run.
package access

import (
	"errors"
	"strings"
	"time"

	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
	"github.com/mherzog4/tandem/internal/store"
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrBadInvite    = errors.New("invite is invalid, expired, or revoked")
	ErrBadName      = errors.New("name must be 1-40 characters")
	ErrNotFound     = errors.New("not found")
	ErrBadRole      = errors.New("invalid role")
	ErrBadSubject   = errors.New("invalid subject")
)

// Principal is the caller after token lookup.
type Principal struct {
	User    model.User
	Guest   bool   // anonymous guest-link visitor
	Subject string // user:<id> or guest
}

// Lookup finds a user by raw bearer token.
func Lookup(st model.State, raw string) (Principal, error) {
	if raw == "" {
		return Principal{}, ErrUnauthorized
	}
	hash := store.HashToken(raw)
	for _, u := range st.Users {
		if u.TokenHash == hash {
			return Principal{User: u, Subject: "user:" + u.ID}, nil
		}
	}
	return Principal{}, ErrUnauthorized
}

// GuestPrincipal is the anonymous guest-link identity.
func GuestPrincipal() Principal {
	return Principal{Guest: true, Subject: model.GuestSubject, User: model.User{Name: "guest"}}
}

// EffectiveRole returns the role principal holds at placeID (and
// optionally on thingID). Owner is Admin everywhere. Walk from Global
// down to the place: a grant on a child overrides the parent, Role
// None cuts the subject out, and a Private place drops whatever was
// inherited from above before applying its own grants.
func EffectiveRole(st model.State, p Principal, placeID, thingID string) string {
	if p.User.Owner {
		return model.RoleAdmin
	}
	tr := places.FromState(st)
	path := tr.Path(placeID) // Global first, then down to place
	if len(path) == 0 {
		return model.RoleNone
	}
	subjects := subjectsOf(st, p)

	if thingID != "" {
		if role, ok := nearestThingGrant(st, path, subjects, thingID); ok {
			return role
		}
	}

	role := model.RoleNone
	for _, place := range path {
		if place.Private {
			role = model.RoleNone
		}
		if r, ok := grantOn(st, place.ID, subjects, ""); ok {
			role = r
		}
	}
	return role
}

func nearestThingGrant(st model.State, path []model.Place, subjects []string, thingID string) (string, bool) {
	// Nearest = closest to the target place, so walk the path backward.
	for i := len(path) - 1; i >= 0; i-- {
		if r, ok := grantOn(st, path[i].ID, subjects, thingID); ok {
			return r, true
		}
		if path[i].Private {
			break
		}
	}
	return "", false
}

func grantOn(st model.State, placeID string, subjects []string, thingID string) (string, bool) {
	best := ""
	ok := false
	for _, g := range st.Grants {
		if g.PlaceID != placeID || g.ThingID != thingID {
			continue
		}
		if !contains(subjects, g.Subject) {
			continue
		}
		if g.Role == model.RoleNone {
			return model.RoleNone, true
		}
		if !ok || model.Rank(g.Role) > model.Rank(best) {
			best = g.Role
			ok = true
		}
	}
	return best, ok
}

func subjectsOf(st model.State, p Principal) []string {
	out := []string{p.Subject}
	if p.Guest {
		return out
	}
	for _, g := range st.Groups {
		for _, m := range g.Members {
			if m == p.User.ID {
				out = append(out, "group:"+g.ID)
				break
			}
		}
	}
	return out
}

// Allows reports whether role may perform tick under policy.
// Stakeholder policy: Participant may compose and write board cards,
// but submit/run stays with Editor and Admin (and host-granted control,
// which the session hub checks separately).
func Allows(role, tick, policy string) bool {
	if role == model.RoleNone || role == "" {
		return false
	}
	switch tick {
	case model.TickRead:
		return model.Rank(role) >= model.Rank(model.RoleViewer)
	case model.TickCompose:
		return model.Rank(role) >= model.Rank(model.RoleParticipant)
	case model.TickWrite:
		return model.Rank(role) >= model.Rank(model.RoleEditor)
	case model.TickUse:
		return model.Rank(role) >= model.Rank(model.RoleParticipant)
	case model.TickSubmit:
		if policy == model.PolicyOpen {
			return model.Rank(role) >= model.Rank(model.RoleEditor)
		}
		// Stakeholder: only Admin runs, unless the host passed control
		// (checked by the session hub, not here).
		return role == model.RoleAdmin
	case model.TickAdmin:
		return role == model.RoleAdmin
	}
	return false
}

// Can is EffectiveRole + Allows.
func Can(st model.State, p Principal, placeID, thingID, tick string) bool {
	tr := places.FromState(st)
	place, ok := tr.Place(placeID)
	if !ok {
		return false
	}
	policy := place.Policy
	if policy == "" {
		policy = model.PolicyStakeholder
	}
	return Allows(EffectiveRole(st, p, placeID, thingID), tick, policy)
}

// RedeemInvite creates a user from a raw invite token. The newcomer
// picks a name; no prior account is required.
func RedeemInvite(st *model.State, rawInvite, name string) (user model.User, token string, err error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 40 {
		return model.User{}, "", ErrBadName
	}
	hash := store.HashToken(rawInvite)
	idx := -1
	for i, inv := range st.Invites {
		if inv.TokenHash == hash {
			idx = i
			break
		}
	}
	if idx < 0 {
		return model.User{}, "", ErrBadInvite
	}
	inv := st.Invites[idx]
	if inv.Revoked {
		return model.User{}, "", ErrBadInvite
	}
	if inv.ExpiresAt != nil && time.Now().After(*inv.ExpiresAt) {
		return model.User{}, "", ErrBadInvite
	}
	tok, th, err := store.NewToken()
	if err != nil {
		return model.User{}, "", err
	}
	user = model.User{ID: store.NewID(), Name: name, TokenHash: th, CreatedAt: time.Now().UTC()}
	st.Users = append(st.Users, user)
	st.Grants = append(st.Grants, model.Grant{
		ID: store.NewID(), PlaceID: inv.PlaceID, Subject: "user:" + user.ID, Role: inv.Role,
	})
	if inv.GroupID != "" {
		for i := range st.Groups {
			if st.Groups[i].ID == inv.GroupID {
				st.Groups[i].Members = appendUnique(st.Groups[i].Members, user.ID)
			}
		}
	}
	return user, tok, nil
}

// CreateInvite issues a new invite. The raw token is returned once.
func CreateInvite(st *model.State, placeID, role, groupID string, ttl time.Duration) (inv model.Invite, raw string, err error) {
	if !model.ValidRole(role) || role == model.RoleNone {
		return model.Invite{}, "", ErrBadRole
	}
	if _, ok := places.FromState(*st).Place(placeID); !ok {
		return model.Invite{}, "", places.ErrNotFound
	}
	raw, hash, err := store.NewToken()
	if err != nil {
		return model.Invite{}, "", err
	}
	inv = model.Invite{
		ID: store.NewID(), TokenHash: hash, PlaceID: placeID, Role: role,
		GroupID: groupID, CreatedAt: time.Now().UTC(),
	}
	if ttl > 0 {
		exp := time.Now().UTC().Add(ttl)
		inv.ExpiresAt = &exp
	}
	st.Invites = append(st.Invites, inv)
	return inv, raw, nil
}

// RevokeInvite marks an invite unusable. Existing users keep their grants.
func RevokeInvite(st *model.State, id string) error {
	for i := range st.Invites {
		if st.Invites[i].ID == id {
			st.Invites[i].Revoked = true
			return nil
		}
	}
	return ErrNotFound
}

// PutGrant upserts a grant.
func PutGrant(st *model.State, placeID, thingID, subject, role string) (model.Grant, error) {
	if !model.ValidRole(role) {
		return model.Grant{}, ErrBadRole
	}
	if !validSubject(subject) {
		return model.Grant{}, ErrBadSubject
	}
	if _, ok := places.FromState(*st).Place(placeID); !ok {
		return model.Grant{}, places.ErrNotFound
	}
	for i := range st.Grants {
		g := &st.Grants[i]
		if g.PlaceID == placeID && g.ThingID == thingID && g.Subject == subject {
			g.Role = role
			return *g, nil
		}
	}
	g := model.Grant{ID: store.NewID(), PlaceID: placeID, ThingID: thingID, Subject: subject, Role: role}
	st.Grants = append(st.Grants, g)
	return g, nil
}

// DeleteGrant removes a grant by id.
func DeleteGrant(st *model.State, id string) error {
	for i, g := range st.Grants {
		if g.ID == id {
			st.Grants = append(st.Grants[:i], st.Grants[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

// CreateGroup adds an empty group.
func CreateGroup(st *model.State, name string) (model.Group, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return model.Group{}, ErrBadName
	}
	g := model.Group{ID: store.NewID(), Name: name}
	st.Groups = append(st.Groups, g)
	return g, nil
}

// SetGroupMembers replaces a group's member list.
func SetGroupMembers(st *model.State, id string, members []string) (model.Group, error) {
	for i := range st.Groups {
		if st.Groups[i].ID == id {
			st.Groups[i].Members = append([]string(nil), members...)
			return st.Groups[i], nil
		}
	}
	return model.Group{}, ErrNotFound
}

// EnsureGuestGrant gives anonymous guests a default role on a session
// place so classic guest links keep working.
func EnsureGuestGrant(st *model.State, placeID, role string) {
	for _, g := range st.Grants {
		if g.PlaceID == placeID && g.Subject == model.GuestSubject && g.ThingID == "" {
			return
		}
	}
	st.Grants = append(st.Grants, model.Grant{
		ID: store.NewID(), PlaceID: placeID, Subject: model.GuestSubject, Role: role,
	})
}

func validSubject(s string) bool {
	if s == model.GuestSubject {
		return true
	}
	return strings.HasPrefix(s, "user:") || strings.HasPrefix(s, "group:")
}

func contains(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}

func appendUnique(ss []string, v string) []string {
	for _, s := range ss {
		if s == v {
			return ss
		}
	}
	return append(ss, v)
}
