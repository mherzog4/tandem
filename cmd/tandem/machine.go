package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/mherzog4/tandem/internal/store"
)

func machineCmd(args []string) int {
	dir, err := store.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		dir = d
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: tandem machine [show|set|clear] --place <id> ...")
		return 2
	}
	switch args[0] {
	case "show":
		place := flagValue(args[1:], "--place")
		if place == "" {
			fmt.Fprintln(os.Stderr, "usage: tandem machine show --place <id>")
			return 2
		}
		body, ok := pluginAPI(dir, "GET", "/api/places/"+place+"/machine", nil)
		if !ok {
			fmt.Fprintln(os.Stderr, "tandem serve is not running")
			return 1
		}
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	case "set":
		return machineSet(dir, args[1:])
	case "clear":
		place := flagValue(args[1:], "--place")
		if place == "" {
			fmt.Fprintln(os.Stderr, "usage: tandem machine clear --place <id>")
			return 2
		}
		if _, ok := pluginAPI(dir, "DELETE", "/api/places/"+place+"/machine", nil); !ok {
			fmt.Fprintln(os.Stderr, "tandem serve is not running")
			return 1
		}
		fmt.Println("cleared machine", place)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "usage: tandem machine [show|set|clear]")
		return 2
	}
}

func machineSet(dir string, args []string) int {
	place := flagValue(args, "--place")
	host := flagValue(args, "--host")
	user := flagValue(args, "--user")
	if place == "" || host == "" || user == "" {
		fmt.Fprintln(os.Stderr, "usage: tandem machine set --place <id> --host <host> --user <user> [--port 22] [--identity <abs>] [--known-hosts <abs>] [--cwd <dir>] [--agent]")
		return 2
	}
	port := 22
	if v := flagValue(args, "--port"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			fmt.Fprintln(os.Stderr, "bad port")
			return 2
		}
		port = n
	}
	payload := map[string]any{
		"host": host, "port": port, "user": user,
		"identityFile": flagValue(args, "--identity"),
		"knownHosts":   flagValue(args, "--known-hosts"),
		"cwd":          flagValue(args, "--cwd"),
		"useAgent":     hasFlag(args, "--agent") || flagValue(args, "--identity") == "",
	}
	body, ok := pluginAPI(dir, "PUT", "/api/places/"+place+"/machine", payload)
	if !ok {
		fmt.Fprintln(os.Stderr, "tandem serve is not running")
		return 1
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	fmt.Println("saved machine", place)
	return 0
}

func terminalCmd(args []string) int {
	dir, err := store.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		dir = d
	}
	if len(args) == 0 || args[0] == "list" {
		body, ok := pluginAPI(dir, "GET", "/api/terminals", nil)
		if !ok {
			fmt.Fprintln(os.Stderr, "tandem serve is not running")
			return 1
		}
		var list []map[string]any
		if err := json.Unmarshal(body, &list); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, tm := range list {
			fmt.Printf("%s\t%s\t%s\t%s\n", tm["id"], tm["name"], tm["kind"], tm["status"])
		}
		return 0
	}
	switch args[0] {
	case "start":
		place := flagValue(args[1:], "--place")
		if place == "" {
			fmt.Fprintln(os.Stderr, "usage: tandem terminal start --place <id> [--name shell] [--kind auto|local|ssh]")
			return 2
		}
		name := flagValue(args[1:], "--name")
		if name == "" {
			name = "shell"
		}
		kind := flagValue(args[1:], "--kind")
		if kind == "" {
			kind = "auto"
		}
		body, ok := pluginAPI(dir, "POST", "/api/terminals", map[string]any{
			"placeId": place, "name": name, "kind": kind,
		})
		if !ok {
			fmt.Fprintln(os.Stderr, "tandem serve is not running")
			return 1
		}
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	case "stop":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: tandem terminal stop <id>")
			return 2
		}
		if _, ok := pluginAPI(dir, "POST", "/api/terminals/"+args[1]+"/stop", map[string]any{}); !ok {
			fmt.Fprintln(os.Stderr, "tandem serve is not running")
			return 1
		}
		fmt.Println("stopped", args[1])
		return 0
	default:
		fmt.Fprintln(os.Stderr, "usage: tandem terminal [list|start|stop]")
		return 2
	}
}

func flagValue(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}
