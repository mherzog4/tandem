package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxPluginBytes = 32 << 20
	maxPluginFiles = 2000
	gitCloneWait   = 60 * time.Second
	originFile     = ".tandem-origin"
)

// Origin records how a folder plugin was installed.
type Origin struct {
	Kind   string `json:"kind"` // path or git
	Source string `json:"source"`
}

// InstallRoot is the first plugin directory, where installs land.
func (m *Manager) InstallRoot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.dirs) == 0 {
		return ""
	}
	return m.dirs[0]
}

// InstallPath copies a local plugin folder into the host plugin directory
// and reloads. The source may live anywhere the host process can read;
// the destination is confined to the plugin root.
func (m *Manager) InstallPath(src string) (Info, error) {
	return m.install(func(root string) (Manifest, error) {
		return InstallFromPath(root, src)
	})
}

// InstallGit clones a remote plugin repository into the host plugin
// directory and reloads.
func (m *Manager) InstallGit(rawURL string) (Info, error) {
	return m.install(func(root string) (Manifest, error) {
		return InstallFromGit(root, rawURL)
	})
}

func (m *Manager) install(fn func(root string) (Manifest, error)) (Info, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.Lock()
	if len(m.dirs) == 0 {
		m.mu.Unlock()
		return Info{}, errors.New("no plugin directory")
	}
	root := m.dirs[0]
	m.mu.Unlock()

	man, err := fn(root)
	if err != nil {
		_ = m.reloadUnlocked()
		return Info{}, err
	}
	if err := m.reloadUnlocked(); err != nil {
		_ = rollbackInstall(root, man.Name)
		_ = m.reloadUnlocked()
		return Info{}, err
	}
	m.mu.Lock()
	inst := m.loaded[man.Name]
	m.mu.Unlock()
	if inst == nil {
		_ = rollbackInstall(root, man.Name)
		_ = m.reloadUnlocked()
		return Info{}, fmt.Errorf("plugin %s did not load", man.Name)
	}
	if inst.info.Error != "" || !inst.info.Enabled {
		_ = rollbackInstall(root, man.Name)
		_ = m.reloadUnlocked()
		if inst.info.Error != "" {
			return Info{}, fmt.Errorf("plugin %s failed to start: %s", man.Name, inst.info.Error)
		}
		return Info{}, fmt.Errorf("plugin %s failed to start", man.Name)
	}
	_ = os.RemoveAll(backupDir(root, man.Name))
	return inst.info, nil
}

func backupDir(root, name string) string {
	return filepath.Join(root, ".bak-"+name)
}

func rollbackInstall(root, name string) error {
	dest := filepath.Join(root, name)
	bak := backupDir(root, name)
	_ = os.RemoveAll(dest)
	if _, err := os.Stat(bak); err == nil {
		return os.Rename(bak, dest)
	}
	return nil
}

// Remove uninstalls a folder plugin, deletes its confined directory, and
// reloads. Built-in plugins cannot be removed.
func (m *Manager) Remove(name string) error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.Lock()
	inst, ok := m.loaded[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown plugin %s", name)
	}
	if inst.info.Builtin || ReservedName(name) {
		m.mu.Unlock()
		return fmt.Errorf("plugin %s is built-in", name)
	}
	if inst.info.Required {
		m.mu.Unlock()
		return fmt.Errorf("plugin %s is required", name)
	}
	if len(m.dirs) == 0 {
		m.mu.Unlock()
		return errors.New("no plugin directory")
	}
	root := m.dirs[0]
	delete(m.disabled, name)
	m.mu.Unlock()
	if err := RemoveInstalled(root, name); err != nil {
		_ = m.reloadUnlocked()
		return err
	}
	return m.reloadUnlocked()
}

// ReloadOne restarts a single plugin from disk (or the builtin) without
// requiring a server restart. A missing folder plugin is an error.
func (m *Manager) ReloadOne(name string) error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.Lock()
	inst, ok := m.loaded[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown plugin %s", name)
	}
	if inst.proc != nil {
		inst.proc.Close()
		inst.proc = nil
	}
	if inst.builtin != nil {
		inst.builtin.Close()
	}
	disabled := m.disabled[name]
	builtin := inst.builtin
	dir := inst.info.Dir
	isBuiltin := inst.info.Builtin
	m.mu.Unlock()
	if isBuiltin {
		m.mu.Lock()
		if cur := m.loaded[name]; cur != nil {
			cur.info.Enabled = !disabled
			cur.info.Error = ""
			if cur.info.Enabled && builtin != nil {
				builtin.Hook("plugin-loaded", map[string]any{"name": name})
			}
		}
		m.mu.Unlock()
		return nil
	}
	if dir == "" {
		return fmt.Errorf("plugin %s has no folder", name)
	}
	if err := confinedPluginDir(filepath.Dir(dir), dir); err != nil {
		return err
	}
	man, err := readManifest(dir)
	if err != nil {
		return err
	}
	info := Info{Manifest: man, Dir: dir, Enabled: !disabled}
	next := &instance{info: info}
	if info.Enabled {
		if err := startInstance(next); err != nil {
			info.Error = err.Error()
			info.Enabled = false
			next.info = info
			m.mu.Lock()
			m.loaded[name] = next
			m.mu.Unlock()
			if man.Required {
				return fmt.Errorf("required plugin %s: %w", name, err)
			}
			return err
		}
	}
	m.mu.Lock()
	m.loaded[name] = next
	m.mu.Unlock()
	return nil
}

// InstallFromPath copies src into root/<manifest name> after validating
// the Plugin API v1 manifest and confining every copied path.
func InstallFromPath(root, src string) (Manifest, error) {
	if strings.TrimSpace(src) == "" {
		return Manifest{}, errors.New("plugin path is empty")
	}
	if strings.HasPrefix(src, "-") {
		return Manifest{}, errors.New("plugin path must not start with '-'")
	}
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return Manifest{}, err
	}
	st, err := os.Stat(srcAbs)
	if err != nil {
		return Manifest{}, err
	}
	if !st.IsDir() {
		return Manifest{}, errors.New("plugin path must be a folder")
	}
	if err := rejectEscapingLinks(srcAbs); err != nil {
		return Manifest{}, err
	}
	man, err := readManifest(srcAbs)
	if err != nil {
		return Manifest{}, err
	}
	if err := validInstallName(man.Name); err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Manifest{}, err
	}
	dest := filepath.Join(root, man.Name)
	if err := confinedPluginDir(root, dest); err != nil {
		return Manifest{}, err
	}
	srcReal, err := filepath.EvalSymlinks(srcAbs)
	if err != nil {
		srcReal = srcAbs
	}
	if destReal, err := filepath.EvalSymlinks(dest); err == nil && destReal == srcReal {
		return man, writeOrigin(dest, Origin{Kind: "path", Source: srcAbs})
	}
	tmp, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := copyPluginTree(srcAbs, tmp); err != nil {
		return Manifest{}, err
	}
	if _, err := readManifest(tmp); err != nil {
		return Manifest{}, err
	}
	bak := backupDir(root, man.Name)
	_ = os.RemoveAll(bak)
	if _, err := os.Stat(dest); err == nil {
		if err := os.Rename(dest, bak); err != nil {
			return Manifest{}, err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = rollbackInstall(root, man.Name)
		return Manifest{}, err
	}
	if err := writeOrigin(dest, Origin{Kind: "path", Source: srcAbs}); err != nil {
		return Manifest{}, err
	}
	return man, nil
}

// InstallFromGit clones rawURL into the plugin root after validating the
// URL. Git is invoked with an argument vector, never a shell.
func InstallFromGit(root, rawURL string) (Manifest, error) {
	if err := ValidateGitURL(rawURL); err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Manifest{}, err
	}
	tmp, err := os.MkdirTemp(root, ".git-")
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	ctx, cancel := context.WithTimeout(context.Background(), gitCloneWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git",
		"-c", "core.hooksPath=/dev/null",
		"-c", "protocol.ext.allow=never",
		"-c", "protocol.file.allow=never",
		"clone", "--depth", "1", "--", rawURL, tmp,
	)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=echo",
		"GCM_INTERACTIVE=never",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return Manifest{}, fmt.Errorf("git clone: %s", msg)
	}
	if err := rejectEscapingLinks(tmp); err != nil {
		return Manifest{}, err
	}
	man, err := InstallFromPath(root, tmp)
	if err != nil {
		return Manifest{}, err
	}
	dest := filepath.Join(root, man.Name)
	_ = writeOrigin(dest, Origin{Kind: "git", Source: rawURL})
	return man, nil
}

// RemoveInstalled deletes root/name after confirming the path stays
// inside the plugin root and is not a symlink escape.
func RemoveInstalled(root, name string) error {
	if err := validInstallName(name); err != nil {
		return err
	}
	dest := filepath.Join(root, name)
	if err := confinedPluginDir(root, dest); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.RemoveAll(dest)
}

// ValidateGitURL rejects values that git or a shell could treat as flags,
// local transports, or command injection.
func ValidateGitURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("git URL is empty")
	}
	if strings.HasPrefix(raw, "-") {
		return errors.New("git URL must not start with '-'")
	}
	if strings.ContainsAny(raw, "\x00\n\r\t ") {
		return errors.New("git URL contains whitespace or control characters")
	}
	if strings.Contains(raw, "..") {
		return errors.New("git URL must not contain '..'")
	}
	lower := strings.ToLower(raw)
	for _, bad := range []string{"ext::", "file://", "fd::", "git-upload-pack", "--upload-pack", "--config"} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("git URL rejects %s", bad)
		}
	}
	if strings.ContainsAny(raw, ";|&$`<>()\\\"'") {
		return errors.New("git URL contains unsafe characters")
	}
	if strings.HasPrefix(raw, "git@") {
		// scp-style: git@host:path
		rest := strings.TrimPrefix(raw, "git@")
		host, path, ok := strings.Cut(rest, ":")
		if !ok || host == "" || path == "" || strings.HasPrefix(path, "-") {
			return errors.New("git URL is not a valid git@host:path remote")
		}
		if strings.Contains(host, "/") {
			return errors.New("git URL host is invalid")
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("git URL: %w", err)
	}
	switch u.Scheme {
	case "https", "http", "git", "ssh":
	default:
		return fmt.Errorf("git URL scheme %q is not allowed", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("git URL missing host")
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			return errors.New("git URL must not embed a password")
		}
	}
	if strings.HasPrefix(u.Path, "/-") || strings.Contains(u.Path, "/-") {
		return errors.New("git URL path must not contain flag-like segments")
	}
	return nil
}

func confinedPluginDir(root, dir string) error {
	if err := insideDir(root, dir); err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		rootReal = rootAbs
	}
	// The destination may not exist yet; confine the cleaned path, then
	// if it exists resolve symlinks and confine again.
	if err := insideDir(rootReal, dir); err != nil {
		// dir may still be under the unresolved root.
		if err2 := insideDir(rootAbs, dir); err2 != nil {
			return err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		if err := insideDir(rootReal, real); err != nil {
			return errors.New("plugin path escapes the plugin directory")
		}
	}
	return nil
}

func rejectEscapingLinks(root string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		rootReal = rootAbs
	}
	return filepath.Walk(rootAbs, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("plugin symlink %s: %w", path, err)
		}
		if err := insideDir(rootReal, real); err != nil {
			return fmt.Errorf("plugin symlink escapes the folder: %s", path)
		}
		return nil
	})
}

func copyPluginTree(src, dest string) error {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	var files int
	var bytes int64
	return filepath.Walk(srcAbs, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcAbs, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dest, 0o700)
		}
		base := filepath.Base(path)
		if base == ".git" {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.Contains(rel, "..") {
			return errors.New("plugin path escapes the folder")
		}
		target := filepath.Join(dest, rel)
		if err := insideDir(dest, target); err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			srcReal, _ := filepath.EvalSymlinks(srcAbs)
			if srcReal == "" {
				srcReal = srcAbs
			}
			if err := insideDir(srcReal, real); err != nil {
				return fmt.Errorf("plugin symlink escapes the folder: %s", rel)
			}
			return os.Symlink(link, target)
		}
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("plugin contains unsupported file %s", rel)
		}
		files++
		bytes += info.Size()
		if files > maxPluginFiles || bytes > maxPluginBytes {
			return errors.New("plugin exceeds size limits")
		}
		return copyFile(path, target, info.Mode())
	})
}

func copyFile(src, dest string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode.Perm()|0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func writeOrigin(dir string, o Origin) error {
	b, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, originFile), b, 0o600)
}

func readOrigin(dir string) Origin {
	b, err := os.ReadFile(filepath.Join(dir, originFile))
	if err != nil {
		return Origin{}
	}
	var o Origin
	_ = json.Unmarshal(b, &o)
	return o
}
