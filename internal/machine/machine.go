// Package machine validates SSH machine targets stored as inheritable
// place things. Private key paths and host-key files stay on the host;
// callers redact them before showing a target to a non-Admin.
package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/crypto/ssh"
)

const (
	DefaultPort = 22
	DefaultName = "default"
	maxPathLen  = 4096
	maxCwdLen   = 1024
)

var (
	ErrEmptyHost     = errors.New("ssh host is required")
	ErrBadHost       = errors.New("ssh host is invalid")
	ErrBadPort       = errors.New("ssh port must be 1-65535")
	ErrEmptyUser     = errors.New("ssh user is required")
	ErrBadUser       = errors.New("ssh user is invalid")
	ErrBadPath       = errors.New("ssh path is invalid")
	ErrPathEscape    = errors.New("ssh path escapes through a symlink")
	ErrBadCwd        = errors.New("ssh cwd is invalid")
	ErrNoAuth        = errors.New("ssh target needs an identity file or the SSH agent")
	ErrBadJSON       = errors.New("machine content must be a JSON object")
	ErrIdentityParse = errors.New("identity file is not a usable private key")
)

// Target is one SSH machine. IdentityFile and KnownHosts are host
// filesystem paths and must never be shown to a non-Admin.
type Target struct {
	Host         string `json:"host"`
	Port         int    `json:"port,omitempty"`
	User         string `json:"user"`
	IdentityFile string `json:"identityFile,omitempty"`
	KnownHosts   string `json:"knownHosts,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	UseAgent     bool   `json:"useAgent,omitempty"`
}

// Public is the redacted view a Viewer or Editor may see.
type Public struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	Cwd        string `json:"cwd,omitempty"`
	Configured bool   `json:"configured"`
}

// Parse decodes and validates machine thing content.
func Parse(content string) (Target, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return Target{}, ErrBadJSON
	}
	var t Target
	if err := json.Unmarshal([]byte(content), &t); err != nil {
		return Target{}, ErrBadJSON
	}
	if err := Validate(&t); err != nil {
		return Target{}, err
	}
	return t, nil
}

// Encode returns canonical JSON for a validated target.
func Encode(t Target) (string, error) {
	if err := Validate(&t); err != nil {
		return "", err
	}
	b, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Validate normalizes t and rejects unsafe SSH fields.
func Validate(t *Target) error {
	if t == nil {
		return ErrEmptyHost
	}
	t.Host = strings.TrimSpace(t.Host)
	t.User = strings.TrimSpace(t.User)
	t.IdentityFile = strings.TrimSpace(t.IdentityFile)
	t.KnownHosts = strings.TrimSpace(t.KnownHosts)
	t.Cwd = strings.TrimSpace(t.Cwd)
	if t.Port == 0 {
		t.Port = DefaultPort
	}
	if err := validHost(t.Host); err != nil {
		return err
	}
	if t.Port < 1 || t.Port > 65535 {
		return ErrBadPort
	}
	if err := validUser(t.User); err != nil {
		return err
	}
	if t.Cwd != "" {
		if err := validCwd(t.Cwd); err != nil {
			return err
		}
	}
	if t.IdentityFile != "" {
		real, err := secureFile(t.IdentityFile)
		if err != nil {
			return err
		}
		t.IdentityFile = real
		if err := parseIdentity(real); err != nil {
			return err
		}
	}
	if t.KnownHosts != "" {
		real, err := secureFile(t.KnownHosts)
		if err != nil {
			return err
		}
		t.KnownHosts = real
	}
	if t.IdentityFile == "" && !t.UseAgent {
		t.UseAgent = true
	}
	if t.IdentityFile == "" && !t.UseAgent {
		return ErrNoAuth
	}
	return nil
}

// Redact returns the non-Admin view: host, port, user, cwd. Paths stay off.
func Redact(t Target) Public {
	port := t.Port
	if port == 0 {
		port = DefaultPort
	}
	return Public{Host: t.Host, Port: port, User: t.User, Cwd: t.Cwd, Configured: t.Host != ""}
}

// RedactContent parses content and returns redacted JSON. Invalid content
// becomes an empty object so a Viewer never sees a raw parse error that
// might echo a path.
func RedactContent(content string) string {
	t, err := Parse(content)
	if err != nil {
		return `{"configured":false}`
	}
	b, _ := json.Marshal(Redact(t))
	return string(b)
}

// Addr is host:port for net.Dial.
func (t Target) Addr() string {
	port := t.Port
	if port == 0 {
		port = DefaultPort
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(port))
}

// KnownHostsPath is the configured file, or ~/.ssh/known_hosts.
func (t Target) KnownHostsPath() (string, error) {
	if t.KnownHosts != "" {
		return t.KnownHosts, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "known_hosts"), nil
}

func validHost(host string) error {
	if host == "" {
		return ErrEmptyHost
	}
	if strings.HasPrefix(host, "-") {
		return ErrBadHost
	}
	if len(host) > 253 {
		return ErrBadHost
	}
	if strings.ContainsAny(host, " \t\r\n\x00;|&$`<>(){}[]!*?~'\"\\") {
		return ErrBadHost
	}
	if ip := net.ParseIP(host); ip != nil {
		return nil
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		if net.ParseIP(host[1:len(host)-1]) != nil {
			return nil
		}
		return ErrBadHost
	}
	for _, r := range host {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' {
			continue
		}
		return ErrBadHost
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return ErrBadHost
	}
	return nil
}

func validUser(user string) error {
	if user == "" {
		return ErrEmptyUser
	}
	if strings.HasPrefix(user, "-") {
		return ErrBadUser
	}
	if len(user) > 64 {
		return ErrBadUser
	}
	if strings.ContainsAny(user, " \t\r\n\x00;|&$`<>(){}[]!*?~'\"\\/@:") {
		return ErrBadUser
	}
	for _, r := range user {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' {
			continue
		}
		return ErrBadUser
	}
	return nil
}

func validCwd(cwd string) error {
	if strings.HasPrefix(cwd, "-") {
		return ErrBadCwd
	}
	if len(cwd) > maxCwdLen {
		return ErrBadCwd
	}
	if strings.ContainsAny(cwd, "\x00\n\r") {
		return ErrBadCwd
	}
	if strings.Contains(cwd, "..") {
		return ErrBadCwd
	}
	return nil
}

func secureFile(path string) (string, error) {
	if path == "" {
		return "", ErrBadPath
	}
	if strings.HasPrefix(path, "-") {
		return "", ErrBadPath
	}
	if len(path) > maxPathLen {
		return "", ErrBadPath
	}
	if strings.ContainsAny(path, "\x00\n\r") {
		return "", ErrBadPath
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: path must be absolute", ErrBadPath)
	}
	clean := filepath.Clean(path)
	if strings.Contains(clean, "..") {
		return "", ErrBadPath
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadPath, err)
	}
	real := clean
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(clean)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrPathEscape, err)
		}
		real = resolved
		// A symlink is allowed only when the target stays a regular file
		// the host process can read. The resolved path is what we open.
		if real != clean {
			if _, err := os.Lstat(real); err != nil {
				return "", ErrPathEscape
			}
		}
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadPath, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%w: not a regular file", ErrBadPath)
	}
	return real, nil
}

func parseIdentity(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityParse, err)
	}
	if _, err := ssh.ParsePrivateKey(b); err != nil {
		return ErrIdentityParse
	}
	return nil
}
