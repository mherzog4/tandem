package plugin

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// APIManifest is the optional api field. Empty means v1 for older plugins.
const APIManifest = "v1"

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	idRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// ReservedName reports built-in plugin names that folder installs cannot take.
func ReservedName(name string) bool {
	return name == "tandem.activity" || name == "tandem.domain"
}

// ValidateManifest checks plugin.json against Plugin API v1.
func ValidateManifest(man Manifest, dir string) error {
	if man.API != "" && man.API != APIManifest && man.API != APIVersion {
		return fmt.Errorf("plugin api %q is not %s", man.API, APIVersion)
	}
	if !nameRE.MatchString(man.Name) {
		return errors.New("plugin name must be 1-64 letters, digits, '.', '_' or '-'")
	}
	if strings.TrimSpace(man.Version) == "" {
		return errors.New("plugin.json missing version")
	}
	runtime := man.Runtime
	if runtime == "" {
		runtime = "process"
	}
	switch runtime {
	case "process":
		entry := man.Entry
		if entry == "" {
			entry = "run"
		}
		if err := confineRel(dir, entry); err != nil {
			return fmt.Errorf("plugin entry: %w", err)
		}
	case "http":
		if err := validateHTTPEntry(man.Entry); err != nil {
			return err
		}
	case "builtin":
		if dir != "" {
			return errors.New("builtin runtime is reserved for in-process plugins")
		}
	default:
		return fmt.Errorf("unknown runtime %q", runtime)
	}
	seenHook := map[string]bool{}
	for _, h := range man.Hooks {
		if !idRE.MatchString(h) {
			return fmt.Errorf("invalid hook %q", h)
		}
		if seenHook[h] {
			return fmt.Errorf("duplicate hook %q", h)
		}
		seenHook[h] = true
	}
	seenPanel := map[string]bool{}
	for _, p := range man.Panels {
		if !idRE.MatchString(p.ID) {
			return fmt.Errorf("invalid panel id %q", p.ID)
		}
		if seenPanel[p.ID] {
			return fmt.Errorf("duplicate panel %q", p.ID)
		}
		seenPanel[p.ID] = true
	}
	seenTool := map[string]bool{}
	for _, t := range man.Tools {
		if !idRE.MatchString(t.Name) {
			return fmt.Errorf("invalid tool %q", t.Name)
		}
		if seenTool[t.Name] {
			return fmt.Errorf("duplicate tool %q", t.Name)
		}
		seenTool[t.Name] = true
	}
	return nil
}

func validateHTTPEntry(entry string) error {
	if entry == "" {
		return errors.New("http plugin needs entry URL")
	}
	u, err := url.Parse(entry)
	if err != nil {
		return fmt.Errorf("http plugin entry: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("http plugin entry must be an http or https URL")
	}
	if u.Host == "" || u.User != nil {
		return errors.New("http plugin entry must be a host URL without credentials")
	}
	return nil
}

// confineRel rejects absolute paths, empty segments, and anything that
// would leave dir after cleaning. dir may be empty during builtin checks.
func confineRel(dir, rel string) error {
	if rel == "" {
		return errors.New("empty path")
	}
	if filepath.IsAbs(rel) {
		return errors.New("path must be relative")
	}
	if strings.Contains(rel, "\\") {
		return errors.New("path must use slash separators")
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return errors.New("path escapes the plugin folder")
	}
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		if part == ".." {
			return errors.New("path escapes the plugin folder")
		}
	}
	if dir == "" {
		return nil
	}
	joined := filepath.Join(dir, clean)
	if err := insideDir(dir, joined); err != nil {
		return err
	}
	return nil
}

func insideDir(root, target string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path escapes the plugin folder")
	}
	return nil
}

func validInstallName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("plugin name must be 1-64 letters, digits, '.', '_' or '-'")
	}
	if ReservedName(name) {
		return fmt.Errorf("plugin name %s is reserved", name)
	}
	for _, r := range name {
		if r > unicode.MaxASCII {
			return errors.New("plugin name must be ASCII")
		}
	}
	return nil
}
