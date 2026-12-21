package serve

import (
	"net/http"

	"github.com/mherzog4/tandem/internal/access"
	"github.com/mherzog4/tandem/internal/machine"
	"github.com/mherzog4/tandem/internal/model"
	"github.com/mherzog4/tandem/internal/places"
)

func (s *Server) apiPlaceMachine(w http.ResponseWriter, r *http.Request, p access.Principal, placeID string) {
	st := s.store.Snapshot()
	if !access.Can(st, p, placeID, "", model.TickRead) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.machineView(st, p, placeID))
	case http.MethodPut, http.MethodPost:
		s.putMachine(w, r, p, placeID)
	case http.MethodDelete:
		s.deleteMachine(w, r, p, placeID)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

func (s *Server) machineView(st model.State, p access.Principal, placeID string) map[string]any {
	th, target, configured, err := resolveMachine(st, placeID)
	if th.ID != "" && !access.Can(st, p, placeID, th.ID, model.TickRead) {
		return map[string]any{"configured": false, "canConfig": false}
	}
	admin := access.Can(st, p, placeID, th.ID, model.TickAdmin)
	ok := configured && err == nil
	out := map[string]any{
		"configured": ok,
		"inherited":  th.Inherited,
		"fromPlace":  th.FromPlace,
		"fromName":   th.FromName,
		"canConfig":  admin,
	}
	if configured && err != nil && admin {
		out["error"] = err.Error()
	}
	if !ok {
		return out
	}
	if admin {
		out["target"] = target
		out["thingId"] = th.ID
		return out
	}
	out["target"] = machine.Redact(target)
	return out
}

func (s *Server) putMachine(w http.ResponseWriter, r *http.Request, p access.Principal, placeID string) {
	st := s.store.Snapshot()
	th, _, _, _ := resolveMachine(st, placeID)
	thingID := ""
	if th.PlaceID == placeID {
		thingID = th.ID
	}
	if !access.Can(st, p, placeID, thingID, model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	var body machine.Target
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err)
		return
	}
	content, err := machine.Encode(body)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	var saved model.Thing
	err = s.store.Update(func(st *model.State) error {
		var err error
		saved, err = places.PutThing(st, placeID, model.ThingMachine, machine.DefaultName, content, false, "")
		return err
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]any{"thing": saved, "target": body})
}

func (s *Server) deleteMachine(w http.ResponseWriter, r *http.Request, p access.Principal, placeID string) {
	st := s.store.Snapshot()
	var id string
	for _, th := range st.Things {
		if th.PlaceID == placeID && th.Kind == model.ThingMachine && th.Name == machine.DefaultName {
			id = th.ID
			break
		}
	}
	if id == "" {
		writeErr(w, 404, places.ErrNotFound)
		return
	}
	if !access.Can(st, p, placeID, id, model.TickAdmin) {
		writeErr(w, 403, access.ErrForbidden)
		return
	}
	if err := s.store.Update(func(st *model.State) error { return places.DeleteThing(st, id) }); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// resolveMachine returns the machine thing in effect at placeID.
// configured is true when a machine thing exists, even if its content
// no longer validates. err is set only for that invalid configured case.
func resolveMachine(st model.State, placeID string) (places.Resolved, machine.Target, bool, error) {
	for _, th := range places.FromState(st).Resolve(placeID) {
		if th.Kind != model.ThingMachine || th.Name != machine.DefaultName {
			continue
		}
		target, err := machine.Parse(th.Content)
		if err != nil {
			return th, machine.Target{}, true, err
		}
		return th, target, true, nil
	}
	return places.Resolved{}, machine.Target{}, false, nil
}

func redactThing(st model.State, p access.Principal, placeID string, th places.Resolved) places.Resolved {
	if th.Kind != model.ThingMachine {
		return th
	}
	if access.Can(st, p, placeID, th.ID, model.TickAdmin) {
		return th
	}
	th.Content = machine.RedactContent(th.Content)
	return th
}

func isMachineKind(kind string) bool { return kind == model.ThingMachine }

func machineParse(content string) (machine.Target, error) { return machine.Parse(content) }

func machineEncode(t machine.Target) (string, error) { return machine.Encode(t) }
