package places

import (
	"testing"
	"time"

	"github.com/mherzog4/tandem/internal/model"
)

func fixture() model.State {
	now := time.Now().UTC()
	return model.State{
		Places: []model.Place{
			{ID: "g", Kind: model.KindGlobal, Name: "Global", CreatedAt: now},
			{ID: "w", ParentID: "g", Kind: model.KindWorkspace, Name: "app", CreatedAt: now},
			{ID: "s", ParentID: "w", Kind: model.KindSession, Name: "pair", CreatedAt: now},
		},
		Things: []model.Thing{
			{ID: "t1", PlaceID: "g", Kind: model.ThingInstructions, Name: "style", Content: "global style"},
			{ID: "t2", PlaceID: "w", Kind: model.ThingInstructions, Name: "style", Content: "workspace style", OverrideOf: "t1"},
			{ID: "t3", PlaceID: "g", Kind: model.ThingAgent, Name: "default", Content: "claude"},
			{ID: "t4", PlaceID: "s", Kind: model.ThingAgent, Name: "default", Content: "", Disabled: true},
			{ID: "t5", PlaceID: "g", Kind: model.ThingDocument, Name: "notes", Content: "secret notes"},
			{ID: "t6", PlaceID: "w", Kind: model.ThingDomain, Name: "DOMAIN.md", Content: "# domain"},
			{ID: "t7", PlaceID: "g", Kind: model.ThingMachine, Name: "default", Content: `{"host":"build.example","user":"deploy"}`},
		},
	}
}

func TestResolveInheritsAndOverrides(t *testing.T) {
	tr := FromState(fixture())
	got := map[string]Resolved{}
	for _, r := range tr.Resolve("s") {
		got[r.Kind+"/"+r.Name] = r
	}
	style, ok := got["instructions/style"]
	if !ok || style.Content != "workspace style" || !style.Inherited {
		t.Fatalf("style = %+v", style)
	}
	if _, ok := got["agent/default"]; ok {
		t.Fatal("disabled agent default should not inherit")
	}
	if _, ok := got["document/notes"]; ok {
		t.Fatal("documents must not inherit")
	}
	dom, ok := got["domain/DOMAIN.md"]
	if !ok || !dom.Inherited || dom.Content != "# domain" {
		t.Fatalf("domain = %+v", dom)
	}
	mach, ok := got["machine/default"]
	if !ok || !mach.Inherited {
		t.Fatalf("machine = %+v", mach)
	}
}

func TestResolveAtWorkspaceSeesGlobal(t *testing.T) {
	tr := FromState(fixture())
	got := map[string]Resolved{}
	for _, r := range tr.Resolve("w") {
		got[r.Kind+"/"+r.Name] = r
	}
	if got["agent/default"].Content != "claude" || !got["agent/default"].Inherited {
		t.Fatalf("agent = %+v", got["agent/default"])
	}
	if got["instructions/style"].Content != "workspace style" || got["instructions/style"].Inherited {
		t.Fatalf("local override should not be marked inherited: %+v", got["instructions/style"])
	}
}

func TestCreateAndDeletePlace(t *testing.T) {
	st := fixture()
	p, err := CreatePlace(&st, "g", model.KindWorkspace, "billing")
	if err != nil {
		t.Fatal(err)
	}
	if p.ParentID != "g" || p.Kind != model.KindWorkspace {
		t.Fatalf("%+v", p)
	}
	if _, err := CreatePlace(&st, "s", model.KindWorkspace, "nope"); err == nil {
		t.Fatal("workspace under session should fail")
	}
	if err := DeletePlace(&st, "w"); err == nil {
		t.Fatal("delete with children should fail")
	}
	if err := DeletePlace(&st, p.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDeletePlaceDropsSessionChat(t *testing.T) {
	st := fixture()
	st.Sessions = []model.Session{{ID: "sess1", PlaceID: "s"}}
	st.Chat = []model.ChatMessage{
		{ID: "c1", SessionID: "sess1", Body: "hello"},
		{ID: "c2", SessionID: "other", Body: "keep"},
	}
	if err := DeletePlace(&st, "s"); err != nil {
		t.Fatal(err)
	}
	if len(st.Chat) != 1 || st.Chat[0].ID != "c2" {
		t.Fatalf("chat after delete = %+v", st.Chat)
	}
}

func TestPutThingOverride(t *testing.T) {
	st := fixture()
	th, err := PutThing(&st, "s", model.ThingInstructions, "style", "session style", false, "t2")
	if err != nil {
		t.Fatal(err)
	}
	tr := FromState(st)
	for _, r := range tr.Resolve("s") {
		if r.Kind == model.ThingInstructions && r.Name == "style" {
			if r.Content != "session style" || r.Inherited || r.ID != th.ID {
				t.Fatalf("%+v", r)
			}
			return
		}
	}
	t.Fatal("session override missing")
}
