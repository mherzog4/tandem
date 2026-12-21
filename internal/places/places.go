// Package places is the places tree and thing inheritance: Global →
// workspaces → sessions, with configuration things flowing down unless
// a child overrides or disables them.
package places

import (
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/store"
)

var (
	ErrNotFound   = errors.New("place not found")
	ErrBadName    = errors.New("name must be 1-64 letters, digits, space, - or _")
	ErrBadKind    = errors.New("invalid place kind")
	ErrBadParent  = errors.New("invalid parent for this place kind")
	ErrHasChild   = errors.New("place still has children")
	ErrRoot       = errors.New("cannot delete or move Global")
	ErrThingKind  = errors.New("invalid thing kind")
	ErrThingPlace = errors.New("thing place not found")
)

// Resolved is one thing as seen from a place: either local or inherited.
type Resolved struct {
	model.Thing
	Inherited bool   `json:"inherited"`
	FromPlace string `json:"fromPlace,omitempty"`
	FromName  string `json:"fromName,omitempty"`
}

// Tree is a read view over a state snapshot.
type Tree struct {
	Places []model.Place
	Things []model.Thing
}

func FromState(st model.State) Tree {
	return Tree{Places: st.Places, Things: st.Things}
}

func (t Tree) Place(id string) (model.Place, bool) {
	for _, p := range t.Places {
		if p.ID == id {
			return p, true
		}
	}
	return model.Place{}, false
}

func (t Tree) Global() (model.Place, bool) {
	for _, p := range t.Places {
		if p.Kind == model.KindGlobal {
			return p, true
		}
	}
	return model.Place{}, false
}

func (t Tree) Children(id string) []model.Place {
	var out []model.Place
	for _, p := range t.Places {
		if p.ParentID == id {
			out = append(out, p)
		}
	}
	return out
}

// Ancestors returns place and then each parent up to Global.
func (t Tree) Ancestors(id string) []model.Place {
	var out []model.Place
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		p, ok := t.Place(id)
		if !ok {
			break
		}
		seen[id] = true
		out = append(out, p)
		id = p.ParentID
	}
	return out
}

// Path is Ancestors reversed: Global first, then down to id.
func (t Tree) Path(id string) []model.Place {
	a := t.Ancestors(id)
	for i, j := 0, len(a)-1; i < j; i, j = i+1, j-1 {
		a[i], a[j] = a[j], a[i]
	}
	return a
}

// Resolve returns the things in effect at placeID: local things plus
// inherited configuration, with child override and disable applied.
func (t Tree) Resolve(placeID string) []Resolved {
	path := t.Path(placeID)
	if len(path) == 0 {
		return nil
	}
	// Walk from Global down so a child can override or disable.
	type key struct{ kind, name string }
	live := map[key]Resolved{}
	disabled := map[key]bool{}
	for _, p := range path {
		for _, th := range t.Things {
			if th.PlaceID != p.ID {
				continue
			}
			k := key{th.Kind, th.Name}
			if th.Disabled {
				disabled[k] = true
				delete(live, k)
				continue
			}
			disabled[k] = false
			r := Resolved{Thing: th}
			if p.ID != placeID {
				if !model.ConfigThing(th.Kind) {
					continue // documents stay where they live
				}
				r.Inherited = true
				r.FromPlace = p.ID
				r.FromName = p.Name
			}
			live[k] = r
		}
	}
	out := make([]Resolved, 0, len(live))
	for k, r := range live {
		if disabled[k] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// CreatePlace inserts a workspace or session under parent.
func CreatePlace(st *model.State, parentID, kind, name string) (model.Place, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return model.Place{}, ErrBadName
	}
	if kind != model.KindWorkspace && kind != model.KindSession {
		return model.Place{}, ErrBadKind
	}
	tr := FromState(*st)
	parent, ok := tr.Place(parentID)
	if !ok {
		return model.Place{}, ErrNotFound
	}
	switch kind {
	case model.KindWorkspace:
		if parent.Kind != model.KindGlobal && parent.Kind != model.KindWorkspace {
			return model.Place{}, ErrBadParent
		}
	case model.KindSession:
		if parent.Kind != model.KindWorkspace && parent.Kind != model.KindGlobal {
			return model.Place{}, ErrBadParent
		}
	}
	p := model.Place{
		ID: store.NewID(), ParentID: parentID, Kind: kind, Name: name,
		Policy: parent.Policy, CreatedAt: time.Now().UTC(),
	}
	if p.Policy == "" {
		p.Policy = model.PolicyStakeholder
	}
	st.Places = append(st.Places, p)
	return p, nil
}

// UpdatePlace patches name, private, and policy.
func UpdatePlace(st *model.State, id, name string, private *bool, policy string) (model.Place, error) {
	for i := range st.Places {
		if st.Places[i].ID != id {
			continue
		}
		if name != "" {
			name = strings.TrimSpace(name)
			if !validName(name) {
				return model.Place{}, ErrBadName
			}
			st.Places[i].Name = name
		}
		if private != nil {
			if st.Places[i].Kind == model.KindGlobal && *private {
				return model.Place{}, ErrRoot
			}
			st.Places[i].Private = *private
		}
		if policy != "" {
			if policy != model.PolicyStakeholder && policy != model.PolicyOpen {
				return model.Place{}, errors.New("policy must be stakeholder or open")
			}
			st.Places[i].Policy = policy
		}
		return st.Places[i], nil
	}
	return model.Place{}, ErrNotFound
}

// DeletePlace removes a leaf place and its local things, grants, sessions.
func DeletePlace(st *model.State, id string) error {
	tr := FromState(*st)
	p, ok := tr.Place(id)
	if !ok {
		return ErrNotFound
	}
	if p.Kind == model.KindGlobal {
		return ErrRoot
	}
	if len(tr.Children(id)) > 0 {
		return ErrHasChild
	}
	st.Places = filterPlaces(st.Places, id)
	st.Things = filterThingsPlace(st.Things, id)
	st.Grants = filterGrantsPlace(st.Grants, id)
	gone := sessionIDsForPlace(st.Sessions, id)
	st.Sessions = filterSessionsPlace(st.Sessions, id)
	st.Terminals = filterTerminalsPlace(st.Terminals, id)
	st.Chat = filterChatSessions(st.Chat, gone)
	return nil
}

func sessionIDsForPlace(in []model.Session, placeID string) map[string]bool {
	out := map[string]bool{}
	for _, s := range in {
		if s.PlaceID == placeID {
			out[s.ID] = true
		}
	}
	return out
}

func filterChatSessions(in []model.ChatMessage, gone map[string]bool) []model.ChatMessage {
	if len(gone) == 0 {
		return in
	}
	out := make([]model.ChatMessage, 0, len(in))
	for _, m := range in {
		if !gone[m.SessionID] {
			out = append(out, m)
		}
	}
	return out
}

// PutThing creates or updates a thing in a place.
func PutThing(st *model.State, placeID, kind, name, content string, disabled bool, overrideOf string) (model.Thing, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return model.Thing{}, ErrBadName
	}
	if kind == "" {
		return model.Thing{}, ErrThingKind
	}
	if _, ok := FromState(*st).Place(placeID); !ok {
		return model.Thing{}, ErrThingPlace
	}
	now := time.Now().UTC()
	for i := range st.Things {
		th := &st.Things[i]
		if th.PlaceID == placeID && th.Kind == kind && th.Name == name {
			th.Content = content
			th.Disabled = disabled
			th.OverrideOf = overrideOf
			th.UpdatedAt = now
			return *th, nil
		}
	}
	th := model.Thing{
		ID: store.NewID(), PlaceID: placeID, Kind: kind, Name: name,
		Content: content, Disabled: disabled, OverrideOf: overrideOf, UpdatedAt: now,
	}
	st.Things = append(st.Things, th)
	return th, nil
}

// DeleteThing removes a local thing.
func DeleteThing(st *model.State, id string) error {
	for i, th := range st.Things {
		if th.ID == id {
			st.Things = append(st.Things[:i], st.Things[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

func validName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func filterPlaces(in []model.Place, id string) []model.Place {
	out := make([]model.Place, 0, len(in))
	for _, p := range in {
		if p.ID != id {
			out = append(out, p)
		}
	}
	return out
}

func filterThingsPlace(in []model.Thing, placeID string) []model.Thing {
	out := make([]model.Thing, 0, len(in))
	for _, th := range in {
		if th.PlaceID != placeID {
			out = append(out, th)
		}
	}
	return out
}

func filterGrantsPlace(in []model.Grant, placeID string) []model.Grant {
	out := make([]model.Grant, 0, len(in))
	for _, g := range in {
		if g.PlaceID != placeID {
			out = append(out, g)
		}
	}
	return out
}

func filterSessionsPlace(in []model.Session, placeID string) []model.Session {
	out := make([]model.Session, 0, len(in))
	for _, s := range in {
		if s.PlaceID != placeID {
			out = append(out, s)
		}
	}
	return out
}

func filterTerminalsPlace(in []model.Terminal, placeID string) []model.Terminal {
	out := make([]model.Terminal, 0, len(in))
	for _, tm := range in {
		if tm.PlaceID != placeID {
			out = append(out, tm)
		}
	}
	return out
}
