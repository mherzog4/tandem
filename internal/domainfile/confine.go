package domainfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/mherzog4/tandem/internal/board"
)

// ConfinedPath returns the absolute path of name inside dir. name must be
// DOMAIN.md or domain.yaml. The result stays inside dir even when dir or
// the file is reached through a symlink.
func ConfinedPath(dir, name string) (string, error) {
	if name != MarkdownName && name != YAMLName {
		return "", errors.New("domain writes stay on DOMAIN.md and domain.yaml")
	}
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("workspace directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	realDir, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", err
		}
		realDir = abs
	}
	st, err := os.Stat(realDir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", errors.New("workspace is not a directory")
	}
	target := filepath.Join(realDir, name)
	if err := stayInside(realDir, target); err != nil {
		return "", err
	}
	if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(target)
		if err != nil {
			return "", err
		}
		if err := stayInside(realDir, real); err != nil {
			return "", errors.New("DOMAIN.md path escapes the workspace")
		}
		return real, nil
	}
	return target, nil
}

func stayInside(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path escapes the workspace")
	}
	return nil
}

// WriteConfined updates DOMAIN.md and domain.yaml inside dir. Writes that
// would leave dir (including through a symlink) are refused.
func WriteConfined(dir string, cards []board.Card) (bool, error) {
	mdPath, err := ConfinedPath(dir, MarkdownName)
	if err != nil {
		return false, err
	}
	yamlPath, err := ConfinedPath(dir, YAMLName)
	if err != nil {
		return false, err
	}
	if len(confirmed(cards)) == 0 {
		_, yamlErr := os.Stat(yamlPath)
		_, mdErr := os.Stat(mdPath)
		if yamlErr != nil && mdErr != nil {
			return false, nil
		}
	}
	wrote := false
	for path, content := range map[string]string{
		mdPath:   RenderMarkdown(cards),
		yamlPath: RenderYAML(cards),
	} {
		if old, err := os.ReadFile(path); err == nil && string(old) == content {
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return wrote, err
		}
		wrote = true
	}
	return wrote, nil
}

// LoadWorkspace reads confirmed cards from domain.yaml, falling back to
// DOMAIN.md when yaml is missing. Also returns the markdown body.
func LoadWorkspace(dir string) (cards []board.Card, markdown string, err error) {
	mdPath, err := ConfinedPath(dir, MarkdownName)
	if err != nil {
		return nil, "", err
	}
	yamlPath, err := ConfinedPath(dir, YAMLName)
	if err != nil {
		return nil, "", err
	}
	if b, err := os.ReadFile(mdPath); err == nil {
		markdown = string(b)
	} else if !os.IsNotExist(err) {
		return nil, "", err
	}
	if _, err := os.Stat(yamlPath); err == nil {
		cards, err = Load(filepath.Dir(yamlPath))
		return cards, markdown, err
	}
	if markdown != "" {
		return ParseMarkdown(markdown), markdown, nil
	}
	return nil, markdown, nil
}

// ParseMarkdown recovers confirmed cards from a DOMAIN.md body produced
// by RenderMarkdown. Unknown lines are skipped.
func ParseMarkdown(md string) []board.Card {
	var cards []board.Card
	curType := ""
	for _, line := range strings.Split(md, "\n") {
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "## "):
			title := strings.TrimPrefix(trim, "## ")
			curType = ""
			for _, sec := range sections {
				if sec.mdTitle == title {
					curType = sec.cardType
					break
				}
			}
		case curType != "" && strings.HasPrefix(trim, "- "):
			text := strings.TrimPrefix(trim, "- ")
			code := ""
			if i := strings.LastIndex(text, " (code: `"); i >= 0 && strings.HasSuffix(text, "`)") {
				code = strings.TrimSuffix(text[i+len(" (code: `"):], "`)")
				text = text[:i]
			}
			if text == "" {
				continue
			}
			cards = append(cards, board.Card{
				ID:       "md-" + curType + "-" + text,
				Type:     curType,
				Text:     text,
				Author:   "domain",
				State:    board.StateConfirmed,
				CodeName: code,
			})
		}
	}
	return cards
}
