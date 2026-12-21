package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mherzog4/tandem/internal/serve"
	"github.com/mherzog4/tandem/internal/store"
)

func serveCmd(relay string, args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "status":
			return serveStatus()
		case "stop":
			return serveStop()
		}
	}
	addr := "127.0.0.1:8787"
	data := ""
	base := ""
	desk := false
	strict := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--addr":
			if i+1 < len(args) {
				addr = args[i+1]
				i++
			}
		case "--data":
			if i+1 < len(args) {
				data = args[i+1]
				i++
			}
		case "--base-url":
			if i+1 < len(args) {
				base = args[i+1]
				i++
			}
		case "--no-relay":
			relay = ""
		case "--desktop-control":
			desk = true
		case "--strict-control":
			strict = true
		}
	}
	if v := os.Getenv("TANDEM_SERVE_ADDR"); v != "" && addr == "127.0.0.1:8787" {
		addr = v
	}
	srv, err := serve.New(serve.Options{Addr: addr, DataDir: data, Relay: relay, BaseURL: base, DesktopControl: desk, StrictControl: strict})
	if err != nil {
		fmt.Fprintln(os.Stderr, "tandem serve:", err)
		return 1
	}
	hint := srv.AddrHint()
	fmt.Fprintf(os.Stderr, "tandem serve listening on %s\n", hint)
	fmt.Fprintf(os.Stderr, "tandem: data dir %s\n", srv.DataDir())
	if tok := srv.OwnerToken(); tok != "" {
		fmt.Fprintf(os.Stderr, "tandem: owner link %s/#t=%s\n", hint, tok)
		fmt.Fprintln(os.Stderr, "tandem: keep the owner link private; it is Admin on this host")
	}
	if relay != "" {
		fmt.Fprintf(os.Stderr, "tandem: sessions also publish encrypted guest links via %s\n", relay)
	} else {
		fmt.Fprintln(os.Stderr, "tandem: local only (no relay); pass a relay to mint guest links")
	}
	if desk {
		fmt.Fprintln(os.Stderr, "tandem: desktop control ON: the person you pass control to drives this machine through the host screen share")
	}
	if strict {
		fmt.Fprintln(os.Stderr, "tandem: --strict-control: every guest submit waits for an Admin to approve")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "tandem serve:", err)
		return 1
	}
	return 0
}

func serveStatus() int {
	dir, err := store.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		dir = d
	}
	pid := store.ReadPID(dir)
	if pid == 0 {
		fmt.Println("tandem serve: not running")
		return 1
	}
	proc, err := os.FindProcess(pid)
	if err != nil || proc.Signal(syscall.Signal(0)) != nil {
		fmt.Printf("tandem serve: stale pid %d\n", pid)
		return 1
	}
	fmt.Printf("tandem serve: running (pid %d, data %s)\n", pid, dir)
	return 0
}

func serveStop() int {
	dir, err := store.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if d := os.Getenv("TANDEM_DATA_DIR"); d != "" {
		dir = d
	}
	pid := store.ReadPID(dir)
	if pid == 0 {
		fmt.Println("tandem serve: not running")
		return 1
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if store.ReadPID(dir) == 0 {
			fmt.Println("tandem serve: stopped")
			return 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println("tandem serve: stop signal sent")
	return 0
}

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
		fmt.Println("plugins live in", dir+"/plugins")
		fmt.Println("reload a running server with POST /api/plugins/reload")
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: tandem plugin [list]")
	return 2
}
