package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mherzog4/tandem/internal/plugin"
	"github.com/mherzog4/tandem/internal/store"
)

func pluginCmd(args []string) int {
	dir, err := store.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		dir = d
	}
	if len(args) == 0 || args[0] == "list" {
		return pluginList(dir)
	}
	switch args[0] {
	case "install":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: tandem plugin install <folder-or-git-url>")
			return 2
		}
		return pluginInstall(dir, args[1])
	case "remove", "uninstall":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: tandem plugin remove <name>")
			return 2
		}
		return pluginMutate(dir, "remove", args[1])
	case "enable", "disable", "reload":
		if args[0] == "reload" && len(args) == 1 {
			return pluginReloadAll(dir)
		}
		if len(args) != 2 {
			fmt.Fprintf(os.Stderr, "usage: tandem plugin %s <name>\n", args[0])
			return 2
		}
		return pluginMutate(dir, args[0], args[1])
	default:
		fmt.Fprintln(os.Stderr, "usage: tandem plugin [list|install|remove|enable|disable|reload]")
		return 2
	}
}

func pluginList(dir string) int {
	if body, ok := pluginAPI(dir, http.MethodGet, "/api/plugins", nil); ok {
		var list []plugin.Info
		if err := json.Unmarshal(body, &list); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, p := range list {
			state := "on"
			if !p.Enabled {
				state = "off"
			}
			fmt.Printf("%s\t%s\t%s\n", p.Name, state, p.Title)
		}
		return 0
	}
	root := filepath.Join(dir, "plugins")
	fmt.Println("plugins live in", root)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			fmt.Println(e.Name())
		}
	}
	fmt.Println("reload a running server with: tandem plugin reload")
	return 0
}

func pluginInstall(dir, src string) int {
	payload := map[string]string{}
	if looksLikeGitURL(src) {
		if err := plugin.ValidateGitURL(src); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		payload["url"] = src
	} else {
		abs, err := resolveInstallPath(src)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		payload["path"] = abs
	}
	if body, ok := pluginAPI(dir, http.MethodPost, "/api/plugins/install", payload); ok {
		var info plugin.Info
		_ = json.Unmarshal(body, &info)
		if info.Name != "" {
			fmt.Println("installed", info.Name)
			return 0
		}
		fmt.Println(string(body))
		return 0
	}
	root := filepath.Join(dir, "plugins")
	if err := os.MkdirAll(root, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var (
		man plugin.Manifest
		err error
	)
	if looksLikeGitURL(src) {
		man, err = plugin.InstallFromGit(root, src)
	} else {
		man, err = plugin.InstallFromPath(root, src)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("installed", man.Name)
	fmt.Println("start or reload tandem serve to load it")
	return 0
}

func pluginMutate(dir, op, name string) int {
	path := "/api/plugins/" + name + "/" + op
	if _, ok := pluginAPI(dir, http.MethodPost, path, map[string]any{}); ok {
		fmt.Println(op, name)
		return 0
	}
	if op == "remove" {
		if err := plugin.RemoveInstalled(filepath.Join(dir, "plugins"), name); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("removed", name)
		return 0
	}
	fmt.Fprintln(os.Stderr, "tandem serve is not running")
	return 1
}

func pluginReloadAll(dir string) int {
	if _, ok := pluginAPI(dir, http.MethodPost, "/api/plugins/reload", map[string]any{}); ok {
		fmt.Println("reloaded plugins")
		return 0
	}
	fmt.Fprintln(os.Stderr, "tandem serve is not running")
	return 1
}

func looksLikeGitURL(s string) bool {
	s = strings.TrimSpace(s)
	return strings.Contains(s, "://") || strings.HasPrefix(s, "git@")
}

func resolveInstallPath(src string) (string, error) {
	if looksLikeGitURL(src) {
		return src, nil
	}
	return filepath.Abs(src)
}

func pluginAPI(dir, method, path string, payload any) ([]byte, bool) {
	if store.ReadPID(dir) == 0 {
		return nil, false
	}
	tok := store.OwnerTokenFile(dir)
	if tok == "" {
		return nil, false
	}
	addr := os.Getenv("TANDEM_SERVE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8787"
	}
	var rdr io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+addr+path, rdr)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 70 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(string(body)))
		os.Exit(1)
	}
	return body, true
}
