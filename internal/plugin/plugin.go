// Package plugin loads host extensions without restarting the server.
// A plugin is a folder with plugin.json plus either a process entry
// (JSON lines on stdin/stdout) or an HTTP base URL. Built-in plugins
// run in-process. Reload stops and restarts every plugin.
package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const APIVersion = "v1"

const (
	helloTimeout = 3 * time.Second
	callTimeout  = 5 * time.Second
)

// Manifest is plugin.json.
type Manifest struct {
	API         string   `json:"api,omitempty"`
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Version     string   `json:"version"`
	Runtime     string   `json:"runtime"` // process, http, builtin
	Entry       string   `json:"entry"`   // process: executable relative to the folder; http: base URL
	Required    bool     `json:"required,omitempty"`
	Hooks       []string `json:"hooks,omitempty"`
	Panels      []Panel  `json:"panels,omitempty"`
	Tools       []Tool   `json:"tools,omitempty"`
}

type Panel struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Info is a loaded plugin as the API reports it.
type Info struct {
	Manifest
	Dir     string `json:"dir,omitempty"`
	Enabled bool   `json:"enabled"`
	Error   string `json:"error,omitempty"`
	Builtin bool   `json:"builtin,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Source  string `json:"source,omitempty"`
}

// PlaceAware is an optional builtin extension: panels and tools that
// need the current place (Domain Board, for example).
type PlaceAware interface {
	PanelAt(id string, payload map[string]any) (string, error)
	ToolAt(name string, args map[string]any) (any, error)
}

type instance struct {
	info    Info
	proc    *processPlugin
	httpURL string
	builtin Builtin
}

// Builtin is an in-process plugin.
type Builtin interface {
	Manifest() Manifest
	Hook(event string, payload map[string]any)
	Tool(name string, args map[string]any) (any, error)
	Panel(id string) (string, error)
	Close()
}

// Manager owns loaded plugins.
type Manager struct {
	mu       sync.Mutex
	reloadMu sync.Mutex
	dirs     []string
	disabled map[string]bool
	loaded   map[string]*instance
	builtins []Builtin
	client   *http.Client
}

func NewManager(dirs []string, builtins ...Builtin) *Manager {
	return &Manager{
		dirs:     dirs,
		disabled: map[string]bool{},
		loaded:   map[string]*instance{},
		builtins: builtins,
		client:   &http.Client{Timeout: 5 * time.Second},
	}
}

// SetDisabled replaces the disabled-name set (from durable state).
func (m *Manager) SetDisabled(names []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = map[string]bool{}
	for _, n := range names {
		m.disabled[n] = true
	}
}

// Reload stops every plugin and loads again from disk and builtins.
// Process hellos run without the manager lock so a hung plugin cannot
// freeze List or /api/state.
func (m *Manager) Reload() error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	return m.reloadUnlocked()
}

func (m *Manager) reloadUnlocked() error {
	m.mu.Lock()
	m.stopLocked()
	dirs := append([]string(nil), m.dirs...)
	disabled := copyDisabled(m.disabled)
	builtins := append([]Builtin(nil), m.builtins...)
	m.mu.Unlock()
	loaded, err := buildLoaded(dirs, disabled, builtins)
	m.mu.Lock()
	m.loaded = loaded
	m.mu.Unlock()
	return err
}

func copyDisabled(in map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *Manager) stopLocked() {
	for _, inst := range m.loaded {
		if inst.proc != nil {
			inst.proc.Close()
		}
		if inst.builtin != nil {
			inst.builtin.Close()
		}
	}
	m.loaded = map[string]*instance{}
}

func buildLoaded(dirs []string, disabled map[string]bool, builtins []Builtin) (map[string]*instance, error) {
	loaded := map[string]*instance{}
	for _, b := range builtins {
		man := b.Manifest()
		info := Info{Manifest: man, Enabled: !disabled[man.Name], Builtin: true}
		inst := &instance{info: info, builtin: b}
		if info.Enabled {
			b.Hook("plugin-loaded", map[string]any{"name": man.Name})
		}
		loaded[man.Name] = inst
	}
	var firstErr error
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			pdir := filepath.Join(dir, e.Name())
			if err := confinedPluginDir(dir, pdir); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			st, err := os.Stat(pdir)
			if err != nil || !st.IsDir() {
				continue
			}
			man, err := readManifest(pdir)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			infoOrigin := readOrigin(pdir)
			if _, exists := loaded[man.Name]; exists {
				continue // builtin or earlier dir wins
			}
			info := Info{Manifest: man, Dir: pdir, Enabled: !disabled[man.Name], Origin: infoOrigin.Kind, Source: infoOrigin.Source}
			inst := &instance{info: info}
			if info.Enabled {
				if err := startInstance(inst); err != nil {
					info.Error = err.Error()
					info.Enabled = false
					inst.info = info
					if man.Required && firstErr == nil {
						firstErr = fmt.Errorf("required plugin %s: %w", man.Name, err)
					}
				}
			}
			loaded[man.Name] = inst
		}
	}
	return loaded, firstErr
}

func startInstance(inst *instance) error {
	switch inst.info.Runtime {
	case "http":
		if inst.info.Entry == "" {
			return errors.New("http plugin needs entry URL")
		}
		inst.httpURL = inst.info.Entry
		return nil
	case "process", "":
		entry := inst.info.Entry
		if entry == "" {
			entry = "run"
		}
		if err := confineRel(inst.info.Dir, entry); err != nil {
			return err
		}
		path := filepath.Join(inst.info.Dir, entry)
		if real, err := filepath.EvalSymlinks(path); err == nil {
			if err := insideDir(inst.info.Dir, real); err != nil {
				return errors.New("plugin entry escapes the plugin folder")
			}
			path = real
		}
		proc, err := startProcess(path, inst.info.Dir)
		if err != nil {
			return err
		}
		inst.proc = proc
		return nil
	default:
		return fmt.Errorf("unknown runtime %q", inst.info.Runtime)
	}
}

// List returns loaded plugins.
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Info, 0, len(m.loaded))
	for _, inst := range m.loaded {
		out = append(out, inst.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Disable turns a plugin off. Required plugins cannot be disabled.
func (m *Manager) Disable(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.loaded[name]
	if !ok {
		return fmt.Errorf("unknown plugin %s", name)
	}
	if inst.info.Required {
		return fmt.Errorf("plugin %s is required", name)
	}
	m.disabled[name] = true
	if inst.proc != nil {
		inst.proc.Close()
		inst.proc = nil
	}
	inst.info.Enabled = false
	return nil
}

// Enable turns a plugin back on and starts it.
func (m *Manager) Enable(name string) error {
	m.mu.Lock()
	inst, ok := m.loaded[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown plugin %s", name)
	}
	delete(m.disabled, name)
	inst.info.Enabled = true
	builtin := inst.builtin
	snapshot := *inst
	m.mu.Unlock()
	if builtin != nil {
		return nil
	}
	next := snapshot
	next.proc = nil
	if err := startInstance(&next); err != nil {
		m.mu.Lock()
		if cur := m.loaded[name]; cur != nil {
			cur.info.Enabled = false
			cur.info.Error = err.Error()
		}
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	if cur := m.loaded[name]; cur != nil {
		cur.proc = next.proc
		cur.httpURL = next.httpURL
		cur.info.Enabled = true
		cur.info.Error = ""
	}
	m.mu.Unlock()
	return nil
}

// DisabledNames returns the current disabled set.
func (m *Manager) DisabledNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for n := range m.disabled {
		out = append(out, n)
	}
	return out
}

// Hook fans an event out to every enabled plugin.
func (m *Manager) Hook(event string, payload map[string]any) {
	m.mu.Lock()
	insts := make([]*instance, 0, len(m.loaded))
	for _, inst := range m.loaded {
		if inst.info.Enabled {
			insts = append(insts, inst)
		}
	}
	m.mu.Unlock()
	for _, inst := range insts {
		m.deliver(inst, event, payload)
	}
}

func (m *Manager) deliver(inst *instance, event string, payload map[string]any) {
	if inst.builtin != nil {
		inst.builtin.Hook(event, payload)
		return
	}
	msg := map[string]any{"type": "hook", "event": event, "payload": payload}
	if inst.proc != nil {
		_, _ = inst.proc.Call(msg)
		return
	}
	if inst.httpURL != "" {
		_, _ = m.httpCall(inst.httpURL+"/hook", msg)
	}
}

// CallTool invokes a plugin tool.
func (m *Manager) CallTool(plugin, name string, args map[string]any) (any, error) {
	m.mu.Lock()
	inst := m.loaded[plugin]
	m.mu.Unlock()
	if inst == nil || !inst.info.Enabled {
		return nil, fmt.Errorf("plugin %s is not loaded", plugin)
	}
	if inst.builtin != nil {
		if pa, ok := inst.builtin.(PlaceAware); ok {
			return pa.ToolAt(name, args)
		}
		return inst.builtin.Tool(name, args)
	}
	msg := map[string]any{"type": "tool", "name": name, "args": args}
	if args != nil {
		msg["payload"] = args
	}
	if inst.proc != nil {
		return inst.proc.Call(msg)
	}
	if inst.httpURL != "" {
		return m.httpCall(inst.httpURL+"/tool", msg)
	}
	return nil, errors.New("plugin has no runtime")
}

// PanelHTML returns a plugin panel body.
func (m *Manager) PanelHTML(plugin, id string) (string, error) {
	return m.PanelHTMLAt(plugin, id, nil)
}

// PanelHTMLAt returns a plugin panel, passing place context when present.
func (m *Manager) PanelHTMLAt(plugin, id string, payload map[string]any) (string, error) {
	m.mu.Lock()
	inst := m.loaded[plugin]
	m.mu.Unlock()
	if inst == nil || !inst.info.Enabled {
		return "", fmt.Errorf("plugin %s is not loaded", plugin)
	}
	if inst.builtin != nil {
		if pa, ok := inst.builtin.(PlaceAware); ok {
			return pa.PanelAt(id, payload)
		}
		return inst.builtin.Panel(id)
	}
	msg := map[string]any{"type": "panel", "id": id}
	if payload != nil {
		msg["payload"] = payload
	}
	var raw any
	var err error
	if inst.proc != nil {
		raw, err = inst.proc.Call(msg)
	} else if inst.httpURL != "" {
		raw, err = m.httpCall(inst.httpURL+"/panel", msg)
	}
	if err != nil {
		return "", err
	}
	switch v := raw.(type) {
	case string:
		return v, nil
	case map[string]any:
		if html, ok := v["html"].(string); ok {
			return html, nil
		}
	}
	b, _ := json.Marshal(raw)
	return string(b), nil
}

// Close stops every plugin.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) httpCall(url string, msg map[string]any) (any, error) {
	body, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("plugin HTTP %d: %s", resp.StatusCode, b)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return string(b), nil
	}
	return out, nil
}

func readManifest(dir string) (Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return Manifest{}, err
	}
	var man Manifest
	if err := json.Unmarshal(b, &man); err != nil {
		return Manifest{}, err
	}
	if man.Name == "" {
		return Manifest{}, errors.New("plugin.json missing name")
	}
	if man.Runtime == "" {
		man.Runtime = "process"
	}
	if err := ValidateManifest(man, dir); err != nil {
		return Manifest{}, err
	}
	return man, nil
}

type processPlugin struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdoutF *os.File
	stdout  *bufio.Reader
	mu      sync.Mutex
}

func startProcess(path, dir string) (*processPlugin, error) {
	cmd := exec.Command(path)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TANDEM_PLUGIN_API="+APIVersion)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stdoutF, _ := stdout.(*os.File)
	p := &processPlugin{cmd: cmd, stdin: stdin, stdoutF: stdoutF, stdout: bufio.NewReader(stdout)}
	if _, err := p.callTimeout(map[string]any{"type": "hello", "api": APIVersion}, helloTimeout); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *processPlugin) Call(msg map[string]any) (any, error) {
	return p.callTimeout(msg, callTimeout)
}

func (p *processPlugin) callTimeout(msg map[string]any, timeout time.Duration) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if p.stdoutF != nil {
		_ = p.stdoutF.SetReadDeadline(time.Now().Add(timeout))
		defer func() { _ = p.stdoutF.SetReadDeadline(time.Time{}) }()
	}
	if _, err := p.stdin.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := p.stdout.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp map[string]any
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if ok, _ := resp["ok"].(bool); resp["ok"] != nil && !ok {
		return nil, fmt.Errorf("plugin error: %v", resp["error"])
	}
	if html, ok := resp["html"]; ok {
		return html, nil
	}
	if data, ok := resp["data"]; ok {
		return data, nil
	}
	return resp, nil
}

func (p *processPlugin) Close() {
	_ = p.stdin.Close()
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
}

// InstallExample writes the built-in activity-log process plugin into dir
// so folder loading and hot reload have a working sample on disk.
func InstallExample(dir string) error {
	pdir := filepath.Join(dir, "activity-log")
	if _, err := os.Stat(filepath.Join(pdir, "plugin.json")); err == nil {
		return nil // already installed; leave operator edits alone
	}
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return err
	}
	man := Manifest{
		Name:        "activity-log",
		Title:       "Activity log",
		Description: "Records session and guest events and shows them in a panel.",
		API:         APIVersion,
		Version:     "1.0.0",
		Runtime:     "process",
		Entry:       "run",
		Hooks:       []string{"session-started", "session-ended", "guest-joined", "guest-left", "place-created"},
		Panels:      []Panel{{ID: "activity", Title: "Activity"}},
		Tools:       []Tool{{Name: "tail", Description: "Return the last activity lines"}},
	}
	b, _ := json.MarshalIndent(man, "", "  ")
	if err := os.WriteFile(filepath.Join(pdir, "plugin.json"), b, 0o600); err != nil {
		return err
	}
	run := filepath.Join(pdir, "run")
	if err := os.WriteFile(run, []byte(exampleRun), 0o700); err != nil {
		return err
	}
	return nil
}

// exampleRun is a POSIX plugin: JSON lines in, JSON lines out. It keeps
// an in-folder log so the panel survives plugin reloads.
const exampleRun = `#!/bin/sh
# Tandem activity-log plugin (API v1). Reads one JSON object per line.
log="$(dirname "$0")/activity.log"
touch "$log"
while IFS= read -r line; do
  case "$line" in
    *'"type":"hello"'*|*'\"type\":\"hello\"'*)
      printf '%s\n' '{"ok":true,"type":"ready"}'
      ;;
    *'"type":"hook"'*)
      printf '%s\n' "$line" >> "$log"
      printf '%s\n' '{"ok":true}'
      ;;
    *'"type":"panel"'*)
      n=$(wc -l < "$log" | tr -d ' ')
      printf '{"ok":true,"html":"<pre>%s events</pre>"}\n' "$n"
      ;;
    *'"type":"tool"'*)
      n=$(wc -l < "$log" | tr -d ' ')
      printf '{"ok":true,"data":"%s events"}\n' "$n"
      ;;
    *)
      printf '%s\n' '{"ok":true}'
      ;;
  esac
done
`
