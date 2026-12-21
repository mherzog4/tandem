package domainfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mherzog4/tandem/internal/board"
)

func TestConfinedPathRejectsOtherNames(t *testing.T) {
	dir := t.TempDir()
	if _, err := ConfinedPath(dir, "../DOMAIN.md"); err == nil {
		t.Fatal("expected reject")
	}
	if _, err := ConfinedPath(dir, "secrets.env"); err == nil {
		t.Fatal("expected reject")
	}
	got, err := ConfinedPath(dir, MarkdownName)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != MarkdownName {
		t.Fatalf("path %s", got)
	}
}

func TestWriteConfinedStaysInWorkspace(t *testing.T) {
	dir := t.TempDir()
	cards := []board.Card{{ID: "e1", Type: board.TypeEvent, Text: "Claim Filed", Author: "m", State: board.StateConfirmed}}
	wrote, err := WriteConfined(dir, cards)
	if err != nil || !wrote {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	if _, err := os.Stat(filepath.Join(dir, MarkdownName)); err != nil {
		t.Fatal(err)
	}
}

func TestWriteConfinedClearsLastMarkdownCard(t *testing.T) {
	dir := t.TempDir()
	md := RenderMarkdown([]board.Card{{ID: "e1", Type: board.TypeEvent, Text: "Claim Filed", Author: "m", State: board.StateConfirmed}})
	if err := os.WriteFile(filepath.Join(dir, MarkdownName), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	wrote, err := WriteConfined(dir, nil)
	if err != nil || !wrote {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, MarkdownName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "Claim Filed") {
		t.Fatalf("deleted card still in DOMAIN.md:\n%s", got)
	}
}

func TestLoadWorkspaceRejectsEscapingYAML(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, YAMLName), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, YAMLName), filepath.Join(dir, YAMLName)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadWorkspace(dir); err == nil {
		t.Fatal("escaping domain.yaml symlink should fail")
	}
}

func TestLoadWorkspaceFallsBackToMarkdown(t *testing.T) {
	dir := t.TempDir()
	md := RenderMarkdown([]board.Card{{ID: "e1", Type: board.TypeTerm, Text: "Reopen Window", Author: "m", State: board.StateConfirmed, CodeName: "ReopenWindow"}})
	if err := os.WriteFile(filepath.Join(dir, MarkdownName), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	cards, body, err := LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	if body == "" || len(cards) != 1 || cards[0].Text != "Reopen Window" || cards[0].CodeName != "ReopenWindow" {
		t.Fatalf("cards=%+v body=%q", cards, body)
	}
}
