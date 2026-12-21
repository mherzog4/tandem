package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/domainfile"
)

func TestDomainBoardWritesConfinedMarkdown(t *testing.T) {
	ws := t.TempDir()
	d := NewDomainBoard(func(placeID string) (string, error) {
		if placeID != "p1" {
			t.Fatalf("place %s", placeID)
		}
		return ws, nil
	})
	m := NewManager(nil, d)
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	if _, err := d.Add("p1", board.TypeEvent, "Claim Denied", "marcus"); err != nil {
		t.Fatal(err)
	}
	snap, err := d.Read("p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Cards) != 1 || snap.Cards[0].State != board.StateProposed {
		t.Fatalf("cards %+v", snap.Cards)
	}
	if _, err := os.Stat(filepath.Join(ws, "DOMAIN.md")); err == nil {
		t.Fatal("proposed card must not write DOMAIN.md")
	}
	if _, err := d.Confirm("p1", snap.Cards[0].ID); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(ws, "DOMAIN.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "Claim Denied") {
		t.Fatalf("DOMAIN.md = %s", md)
	}
	html, err := m.PanelHTMLAt("tandem.domain", "board", map[string]any{"placeId": "p1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "Claim Denied") {
		t.Fatalf("panel %s", html)
	}
	if strings.Contains(html, "<script>") {
		t.Fatal("unescaped panel")
	}
}

func TestDomainBoardRejectsEscapingWrite(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "DOMAIN.md")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(ws, "DOMAIN.md")); err != nil {
		t.Fatal(err)
	}
	d := NewDomainBoard(func(string) (string, error) { return ws, nil })
	if _, err := d.Read("p1"); err == nil {
		t.Fatal("escaping DOMAIN.md symlink should fail closed")
	}
	if _, err := d.Add("p1", board.TypeTerm, "Reopen Window", "priya"); err == nil {
		t.Fatal("symlink escape write should fail")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "secret" {
		t.Fatalf("escaped write: %s", got)
	}
}

func TestDomainBoardSharesCanonicalWorkspace(t *testing.T) {
	ws := t.TempDir()
	d := NewDomainBoard(func(placeID string) (string, error) { return ws, nil })
	if _, err := d.Add("p1", board.TypeEvent, "Claim Filed", "a"); err != nil {
		t.Fatal(err)
	}
	snap, _ := d.Read("p1")
	if _, err := d.Confirm("p1", snap.Cards[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Add("p2", board.TypeEvent, "Claim Denied", "b"); err != nil {
		t.Fatal(err)
	}
	snap, _ = d.Read("p2")
	var denied string
	for _, c := range snap.Cards {
		if c.Text == "Claim Denied" {
			denied = c.ID
		}
	}
	if denied == "" {
		t.Fatalf("shared board missing proposal: %+v", snap.Cards)
	}
	if _, err := d.Confirm("p2", denied); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(ws, "DOMAIN.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "Claim Filed") || !strings.Contains(string(md), "Claim Denied") {
		t.Fatalf("shared workspace lost a card:\n%s", md)
	}
}

func TestDomainBoardSerializesWorkspaceWrites(t *testing.T) {
	ws := t.TempDir()
	d := NewDomainBoard(func(string) (string, error) { return ws, nil })
	if _, err := d.Add("p1", board.TypeTerm, "Alpha", "a"); err != nil {
		t.Fatal(err)
	}
	snap, _ := d.Read("p1")
	id := snap.Cards[0].ID
	done := make(chan struct{}, 2)
	go func() {
		_, _ = d.Confirm("p1", id)
		done <- struct{}{}
	}()
	go func() {
		_, _ = d.Alias("p1", id, "AlphaTerm")
		done <- struct{}{}
	}()
	<-done
	<-done
	md, err := os.ReadFile(filepath.Join(ws, "DOMAIN.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "Alpha") {
		t.Fatalf("lost confirmation:\n%s", md)
	}
}

func TestDomainBoardLoadsExistingMarkdown(t *testing.T) {
	ws := t.TempDir()
	cards := []board.Card{{ID: "e1", Type: board.TypeEvent, Text: "Claim Filed", Author: "m", State: board.StateConfirmed}}
	if _, err := domainfile.WriteConfined(ws, cards); err != nil {
		t.Fatal(err)
	}
	d := NewDomainBoard(func(string) (string, error) { return ws, nil })
	snap, err := d.Read("p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Cards) != 1 || snap.Cards[0].Text != "Claim Filed" {
		t.Fatalf("%+v", snap.Cards)
	}
}
