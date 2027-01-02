// This fixture accepts only the supervisor's Go workspace-proxy arguments.
package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}

func run(args []string) error {
	if len(args) != 8 || args[0] != "daemon" || args[1] != "workspace-proxy" ||
		args[2] != "--port" || args[4] != "--workspace" || args[6] != "--language" ||
		args[7] != "go" || !filepath.IsAbs(args[5]) {
		return fmt.Errorf("expected a Go workspace-proxy test descriptor")
	}
	port, err := strconv.Atoi(args[3])
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid test listener port")
	}
	workspace, err := os.Stat(args[5])
	if err != nil {
		return err
	}
	current, err := os.Stat(".")
	if err != nil {
		return err
	}
	if !workspace.IsDir() || !os.SameFile(workspace, current) {
		return fmt.Errorf("test listener has a different working directory")
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer listener.Close()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fixture" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		_, _ = io.WriteString(w, "project-demand-listener\n")
	})
	server := &http.Server{
		Handler:      handler,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
		IdleTimeout:  5 * time.Second,
	}
	watchdog := time.AfterFunc(2*time.Minute, func() { _ = server.Close() })
	defer watchdog.Stop()
	return server.Serve(listener)
}
