package plugin

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/domainfile"
)

// WorkspaceFunc resolves a place id to the directory that owns DOMAIN.md.
type WorkspaceFunc func(placeID string) (string, error)

// DomainBoard is the built-in Domain Board plugin. It renders a panel
// for a place and reads or writes DOMAIN.md inside that place's
// workspace. Host RBAC is enforced by the server before tools run.
// Boards are keyed by canonical workspace directory so two places that
// share a workspace cannot overwrite each other's confirmed cards.
type DomainBoard struct {
	mu      sync.Mutex
	boards  map[string]*board.Board
	writes  map[string]*sync.Mutex
	resolve WorkspaceFunc
}

// Snapshot is the JSON body the host API returns for a place board.
type Snapshot struct {
	PlaceID   string       `json:"placeId"`
	Workspace string       `json:"workspace,omitempty"`
	Markdown  string       `json:"markdown"`
	Cards     []board.Card `json:"cards"`
	CanWrite  bool         `json:"canWrite"`
}

func NewDomainBoard(resolve WorkspaceFunc) *DomainBoard {
	return &DomainBoard{
		boards:  map[string]*board.Board{},
		writes:  map[string]*sync.Mutex{},
		resolve: resolve,
	}
}

// SetResolver installs the workspace lookup after the host is constructed.
func (d *DomainBoard) SetResolver(resolve WorkspaceFunc) {
	d.mu.Lock()
	d.resolve = resolve
	d.mu.Unlock()
}

func (d *DomainBoard) Manifest() Manifest {
	return Manifest{
		API:         APIVersion,
		Name:        "tandem.domain",
		Title:       "Domain Board",
		Description: "EventStorming cards for a place, serialized to DOMAIN.md.",
		Version:     "1.0.0",
		Runtime:     "builtin",
		Hooks:       []string{"place-created", "session-started"},
		Panels:      []Panel{{ID: "board", Title: "Domain Board"}},
		Tools: []Tool{
			{Name: "read", Description: "Read the Domain Board for a place"},
			{Name: "add", Description: "Add a proposed card"},
			{Name: "edit", Description: "Edit a card"},
			{Name: "confirm", Description: "Confirm a card and write DOMAIN.md"},
			{Name: "delete", Description: "Delete a card"},
			{Name: "move", Description: "Reorder a card"},
			{Name: "alias", Description: "Set a code alias"},
		},
	}
}

func (d *DomainBoard) Hook(event string, payload map[string]any) {}

func (d *DomainBoard) Tool(name string, args map[string]any) (any, error) {
	return d.ToolAt(name, args)
}

func (d *DomainBoard) ToolAt(name string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	placeID, _ := args["placeId"].(string)
	if placeID == "" {
		return nil, fmt.Errorf("placeId is required")
	}
	switch name {
	case "read":
		return d.Read(placeID)
	case "add":
		cardType, _ := args["cardType"].(string)
		if cardType == "" {
			cardType, _ = args["type"].(string)
		}
		text, _ := args["text"].(string)
		author, _ := args["author"].(string)
		if author == "" {
			author = "host"
		}
		return d.Add(placeID, cardType, text, author)
	case "edit":
		id, _ := args["id"].(string)
		text, _ := args["text"].(string)
		author, _ := args["author"].(string)
		if author == "" {
			author = "host"
		}
		return d.Edit(placeID, id, text, author)
	case "confirm":
		id, _ := args["id"].(string)
		return d.Confirm(placeID, id)
	case "delete":
		id, _ := args["id"].(string)
		return d.Delete(placeID, id)
	case "move":
		id, _ := args["id"].(string)
		to := 0
		switch v := args["toIndex"].(type) {
		case float64:
			to = int(v)
		case int:
			to = v
		}
		return d.Move(placeID, id, to)
	case "alias":
		id, _ := args["id"].(string)
		code, _ := args["codeName"].(string)
		if code == "" {
			code, _ = args["text"].(string)
		}
		return d.Alias(placeID, id, code)
	default:
		return nil, fmt.Errorf("unknown tool %s", name)
	}
}

func (d *DomainBoard) Panel(id string) (string, error) {
	return d.PanelAt(id, nil)
}

func (d *DomainBoard) PanelAt(id string, payload map[string]any) (string, error) {
	if id != "board" {
		return "", fmt.Errorf("unknown panel %s", id)
	}
	placeID := ""
	if payload != nil {
		placeID, _ = payload["placeId"].(string)
	}
	if placeID == "" {
		return "<p>Open a place to load the Domain Board.</p>", nil
	}
	snap, err := d.Read(placeID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("<div class=\"domain-board\">")
	if len(snap.Cards) == 0 {
		b.WriteString("<p>No domain cards yet.</p>")
	}
	for _, c := range snap.Cards {
		b.WriteString("<div>")
		b.WriteString(htmlEscape(c.Type))
		b.WriteString(": ")
		b.WriteString(htmlEscape(c.Text))
		if c.State == board.StateProposed {
			b.WriteString(" (proposed)")
		}
		if c.CodeName != "" {
			b.WriteString(" (code: ")
			b.WriteString(htmlEscape(c.CodeName))
			b.WriteString(")")
		}
		b.WriteString("</div>")
	}
	b.WriteString("</div>")
	return b.String(), nil
}

func (d *DomainBoard) Close() {}

// Read loads the board for placeID from memory, filling from disk first.
func (d *DomainBoard) Read(placeID string) (Snapshot, error) {
	b, dir, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	_, md, err := domainfile.LoadWorkspace(dir)
	if err != nil {
		return Snapshot{}, err
	}
	if md == "" {
		md = domainfile.RenderMarkdown(b.Cards())
	}
	return Snapshot{PlaceID: placeID, Workspace: dir, Markdown: md, Cards: b.Cards()}, nil
}

func (d *DomainBoard) Add(placeID, cardType, text, author string) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if _, ok := b.Add(cardType, text, author); !ok {
		return Snapshot{}, fmt.Errorf("invalid card")
	}
	return d.persist(placeID)
}

func (d *DomainBoard) Edit(placeID, id, text, author string) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if !b.Edit(id, text, author) {
		return Snapshot{}, fmt.Errorf("card not found")
	}
	return d.persist(placeID)
}

func (d *DomainBoard) Confirm(placeID, id string) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if !b.Confirm(id) {
		return Snapshot{}, fmt.Errorf("card not found")
	}
	return d.persist(placeID)
}

func (d *DomainBoard) Delete(placeID, id string) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if !b.Delete(id) {
		return Snapshot{}, fmt.Errorf("card not found")
	}
	return d.persist(placeID)
}

func (d *DomainBoard) Move(placeID, id string, to int) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if !b.Move(id, to) {
		return Snapshot{}, fmt.Errorf("card not found")
	}
	return d.persist(placeID)
}

func (d *DomainBoard) Alias(placeID, id, code string) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	if !b.SetAlias(id, code) {
		return Snapshot{}, fmt.Errorf("card not found")
	}
	return d.persist(placeID)
}

// Replace loads cards into the in-memory board for placeID and writes disk.
// Proposed cards already on the shared workspace board are kept.
func (d *DomainBoard) Replace(placeID string, cards []board.Card) (Snapshot, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	b.Load(MergeCards(cards, proposedOnly(b.Cards())))
	return d.persist(placeID)
}

// Cards returns the current cards for placeID.
func (d *DomainBoard) Cards(placeID string) ([]board.Card, error) {
	b, _, err := d.board(placeID)
	if err != nil {
		return nil, err
	}
	return b.Cards(), nil
}

// MergeCards keeps base order and appends extra cards whose IDs are new.
func MergeCards(base, extra []board.Card) []board.Card {
	seen := map[string]bool{}
	out := make([]board.Card, 0, len(base)+len(extra))
	for _, c := range base {
		out = append(out, c)
		seen[c.ID] = true
	}
	for _, c := range extra {
		if c.ID == "" || seen[c.ID] {
			continue
		}
		out = append(out, c)
		seen[c.ID] = true
	}
	return out
}

func proposedOnly(cards []board.Card) []board.Card {
	var out []board.Card
	for _, c := range cards {
		if c.State == board.StateProposed {
			out = append(out, c)
		}
	}
	return out
}

func (d *DomainBoard) persist(placeID string) (Snapshot, error) {
	b, dir, err := d.board(placeID)
	if err != nil {
		return Snapshot{}, err
	}
	unlock := d.lockDir(dir)
	defer unlock()
	if _, err := domainfile.WriteConfined(dir, b.Cards()); err != nil {
		return Snapshot{}, err
	}
	return d.Read(placeID)
}

func (d *DomainBoard) lockDir(dir string) func() {
	d.mu.Lock()
	m := d.writes[dir]
	if m == nil {
		m = &sync.Mutex{}
		d.writes[dir] = m
	}
	d.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func canonicalWorkspace(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func (d *DomainBoard) board(placeID string) (*board.Board, string, error) {
	d.mu.Lock()
	resolve := d.resolve
	d.mu.Unlock()
	if resolve == nil {
		return nil, "", fmt.Errorf("domain board has no workspace resolver")
	}
	dir, err := resolve(placeID)
	if err != nil {
		return nil, "", err
	}
	key := canonicalWorkspace(dir)
	d.mu.Lock()
	defer d.mu.Unlock()
	if b, ok := d.boards[key]; ok {
		return b, key, nil
	}
	cards, _, err := domainfile.LoadWorkspace(key)
	if err != nil {
		return nil, "", err
	}
	b := board.New()
	if len(cards) > 0 {
		b.Load(cards)
	}
	d.boards[key] = b
	return b, key, nil
}
